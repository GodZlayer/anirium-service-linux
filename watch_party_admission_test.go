package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestVerifyPartyMembershipRejectsDeniedAndMalformedResponses(t *testing.T) {
	status, body := http.StatusOK, `{"memberId":"42","role":"leader","mode":"party"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/watch-party/rooms/ROOM1/service-membership" || r.Header.Get("Authorization") != "Bearer service-token" || r.Header.Get("X-Anirium-Device") != "device" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	verify := func() (partyVerifiedMembership, error) {
		return verifyPartyMembership(context.Background(), server.Client(), server.URL, "room1", "service-token", "device")
	}
	membership, err := verify()
	if err != nil || membership.MemberID != "42" || membership.Role != "leader" {
		t.Fatalf("membership: %+v, %v", membership, err)
	}
	admission := newPartyAdmission()
	credential, _, err := admission.issueVerified(context.Background(), server.Client(), server.URL, "room1", "service-token", "device", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if member, ok := admission.authorize(credential); !ok || member != "42" {
		t.Fatal("verified member was not admitted")
	}
	status = http.StatusNotFound
	if _, err := verify(); err == nil {
		t.Fatal("denied membership accepted")
	}
	if _, _, err := admission.issueVerified(context.Background(), server.Client(), server.URL, "room1", "service-token", "device", time.Now().Add(time.Minute)); err == nil {
		t.Fatal("credential issued for denied member")
	}
	status, body = http.StatusOK, `{"memberId":"42","role":"leader","mode":"live_launch"}`
	if _, err := verify(); err == nil {
		t.Fatal("public leader accepted")
	}
	status, body = http.StatusOK, `{"memberId":"42","role":"member","mode":"party"} {}`
	if _, err := verify(); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestPartyAdmissionCredentialsAreRoomScopedAndRevocable(t *testing.T) {
	room := newPartyAdmission()
	otherRoom := newPartyAdmission()
	token, err := room.issue("guest", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if member, ok := room.authorize(token); !ok || member != "guest" {
		t.Fatal("valid admission rejected")
	}
	if _, ok := otherRoom.authorize(token); ok {
		t.Fatal("credential accepted by another room")
	}
	room.revoke("guest")
	if _, ok := room.authorize(token); ok {
		t.Fatal("revoked credential accepted")
	}
	if _, err := room.issue("guest", time.Now().Add(-time.Second)); err == nil {
		t.Fatal("expired credential issued")
	}
}

func TestPartyDiscoveryRejectsUnadvertisedPeer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"services":[{"memberId":"42","endpoint":"wss://peer.example/party","fingerprint":"abc"}]}`))
	}))
	defer server.Close()
	verify := func(endpoint, fingerprint string) error {
		return verifyPartyServiceAdvertisement(context.Background(), server.Client(), server.URL, "ROOM", "token", "device", endpoint, fingerprint)
	}
	if err := verify("wss://peer.example/party", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := verify("wss://attacker.example/party", "abc"); err == nil {
		t.Fatal("unadvertised peer accepted")
	}
	if err := verify("wss://peer.example/party", "def"); err == nil {
		t.Fatal("unadvertised fingerprint accepted")
	}
}
