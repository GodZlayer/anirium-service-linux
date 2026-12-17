package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type partyVerifiedMembership struct {
	MemberID string `json:"memberId"`
	Role     string `json:"role"`
	Mode     string `json:"mode"`
}

type partyServiceAdvertisement struct {
	MemberID    string `json:"memberId"`
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
}

func verifyPartyServiceAdvertisement(ctx context.Context, client *http.Client, coreURL, roomCode, serviceToken, deviceID, endpoint, fingerprint string) error {
	roomCode = strings.ToUpper(strings.TrimSpace(roomCode))
	if client == nil || roomCode == "" || len(roomCode) > 64 || serviceToken == "" || deviceID == "" || endpoint == "" {
		return errors.New("invalid party discovery request")
	}
	for _, c := range roomCode {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return errors.New("invalid room code")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(coreURL, "/")+"/api/watch-party/rooms/"+url.PathEscape(roomCode)+"/service-discovery", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+serviceToken)
	req.Header.Set("X-Anirium-Device", deviceID)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("party discovery denied")
	}
	var result struct {
		Services []partyServiceAdvertisement `json:"services"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 65537))
	if decoder.Decode(&result) != nil || len(result.Services) > 100 {
		return errors.New("invalid party discovery response")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("invalid party discovery response")
	}
	for _, candidate := range result.Services {
		if candidate.MemberID != "" && candidate.Endpoint == endpoint && strings.EqualFold(candidate.Fingerprint, fingerprint) {
			return nil
		}
	}
	return errors.New("party peer not advertised")
}

// verifyPartyMembership checks the participant's own service credential with
// Core. Room admission tokens and playback state are never sent to Core.
func verifyPartyMembership(ctx context.Context, client *http.Client, coreURL, roomCode, token, deviceID string) (partyVerifiedMembership, error) {
	var membership partyVerifiedMembership
	roomCode = strings.ToUpper(strings.TrimSpace(roomCode))
	if roomCode == "" || len(roomCode) > 64 || token == "" || deviceID == "" || client == nil {
		return membership, errors.New("invalid membership request")
	}
	for _, c := range roomCode {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return membership, errors.New("invalid room code")
		}
	}
	endpoint := strings.TrimRight(coreURL, "/") + "/api/watch-party/rooms/" + url.PathEscape(roomCode) + "/service-membership"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return membership, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Anirium-Device", deviceID)
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		return membership, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return membership, errors.New("party membership denied")
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 4097))
	if err := decoder.Decode(&membership); err != nil {
		return partyVerifiedMembership{}, errors.New("invalid membership response")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || strings.TrimSpace(membership.MemberID) == "" ||
		(membership.Role != "leader" && membership.Role != "moderator" && membership.Role != "member") ||
		(membership.Mode != "party" && membership.Mode != "live_launch") || (membership.Mode == "live_launch" && membership.Role == "leader") {
		return partyVerifiedMembership{}, errors.New("invalid membership response")
	}
	return membership, nil
}

type partyAdmissionGrant struct {
	memberID string
	expires  time.Time
}

// partyAdmission contains only room-scoped credentials, never account tokens.
// The caller must verify room membership before issuing a grant.
type partyAdmission struct {
	mu     sync.Mutex
	grants map[[32]byte]partyAdmissionGrant
}

func newPartyAdmission() *partyAdmission {
	return &partyAdmission{grants: make(map[[32]byte]partyAdmissionGrant)}
}

func (a *partyAdmission) issueVerified(ctx context.Context, client *http.Client, coreURL, roomCode, serviceToken, deviceID string, expires time.Time) (string, partyVerifiedMembership, error) {
	membership, err := verifyPartyMembership(ctx, client, coreURL, roomCode, serviceToken, deviceID)
	if err != nil {
		return "", partyVerifiedMembership{}, err
	}
	credential, err := a.issue(membership.MemberID, expires)
	if err != nil {
		return "", partyVerifiedMembership{}, err
	}
	return credential, membership, nil
}

func (a *partyAdmission) issue(memberID string, expires time.Time) (string, error) {
	if strings.TrimSpace(memberID) == "" || !expires.After(time.Now()) {
		return "", errors.New("invalid party admission")
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(token))
	a.mu.Lock()
	a.grants[digest] = partyAdmissionGrant{memberID: memberID, expires: expires}
	a.mu.Unlock()
	return token, nil
}

func (a *partyAdmission) authorize(token string) (string, bool) {
	digest := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	grant, ok := a.grants[digest]
	if !ok || !time.Now().Before(grant.expires) {
		delete(a.grants, digest)
		return "", false
	}
	return grant.memberID, true
}

func (a *partyAdmission) revoke(memberID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, grant := range a.grants {
		if grant.memberID == memberID {
			delete(a.grants, key)
		}
	}
}
