package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// partyRoom binds the admission registry and WebSocket transport to one room.
// Service credentials must only be provided over a trusted, encrypted channel.
type partyRoom struct {
	mu        sync.Mutex
	code      string
	mode      string
	leaderID  string
	admission *partyAdmission
	transport *partyTransport
	revoked   map[string]bool
	closed    bool
	stopClock context.CancelFunc
}

func newPublicPartyRoom(code, episodeID string, launchAt time.Time, overtime time.Duration, creator partyVerifiedMembership) (*partyRoom, error) {
	if strings.TrimSpace(code) == "" || creator.Mode != "live_launch" || creator.Role == "leader" || creator.MemberID == "" {
		return nil, errors.New("invalid public party member")
	}
	admission := newPartyAdmission()
	transport, err := newPublicPartyTransport(episodeID, launchAt, overtime, admission.authorize)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	room := &partyRoom{code: strings.ToUpper(strings.TrimSpace(code)), mode: "live_launch", admission: admission, transport: transport, revoked: make(map[string]bool), stopClock: cancel}
	go func() {
		transport.runPublicClock(ctx, time.Second)
		room.close()
	}()
	return room, nil
}

func newPrivatePartyRoom(code string, leader partyVerifiedMembership) (*partyRoom, error) {
	if strings.TrimSpace(code) == "" || leader.Mode != "party" || leader.Role != "leader" || leader.MemberID == "" {
		return nil, errors.New("invalid party leader")
	}
	admission := newPartyAdmission()
	return &partyRoom{code: strings.ToUpper(strings.TrimSpace(code)), mode: "party", leaderID: leader.MemberID,
		admission: admission, transport: newPartyTransport(leader.MemberID, false, admission.authorize), revoked: make(map[string]bool)}, nil
}

func (r *partyRoom) admit(ctx context.Context, client *http.Client, coreURL, serviceToken, deviceID string, expires time.Time) (string, error) {
	membership, err := verifyPartyMembership(ctx, client, coreURL, r.code, serviceToken, deviceID)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.revoked[membership.MemberID] || membership.Mode != r.mode || (membership.Role == "leader") != (membership.MemberID == r.leaderID) {
		return "", errors.New("party membership mismatch")
	}
	return r.admission.issue(membership.MemberID, expires)
}

func (r *partyRoom) revoke(memberID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revoked[memberID] = true
	r.admission.revoke(memberID)
	r.transport.revokeMember(memberID)
}

func (r *partyRoom) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	if r.stopClock != nil {
		r.stopClock()
	}
	r.admission.mu.Lock()
	clear(r.admission.grants)
	r.admission.mu.Unlock()
	r.transport.closeRoom()
}
