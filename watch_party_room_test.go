package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestPrivatePartyRoomAdmitsVerifiedMemberAndRevokesConnection(t *testing.T) {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer guest-service-token" {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"memberId":"guest","role":"member","mode":"party"}`))
	}))
	defer core.Close()
	room, err := newPrivatePartyRoom("ROOM", partyVerifiedMembership{MemberID: "leader", Role: "leader", Mode: "party"})
	if err != nil {
		t.Fatal(err)
	}
	defer room.close()
	if _, err := room.admit(context.Background(), core.Client(), core.URL, "invalid", "device", time.Now().Add(time.Minute)); err == nil {
		t.Fatal("invalid account admitted")
	}
	credential, err := room.admit(context.Background(), core.Client(), core.URL, "guest-service-token", "device", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(room.transport)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer " + credential}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.WriteJSON(partyWireDelta{Kind: "chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	var event partyWireDelta
	if err := conn.ReadJSON(&event); err != nil || event.MemberID != "guest" {
		t.Fatalf("event: %+v, %v", event, err)
	}
	room.revoke("guest")
	if err := conn.ReadJSON(&event); err == nil {
		t.Fatal("revoked connection remains open")
	}
	if _, err := room.admit(context.Background(), core.Client(), core.URL, "guest-service-token", "device", time.Now().Add(time.Minute)); err == nil {
		t.Fatal("revoked member readmitted")
	}
}

func TestPublicPartyRoomAdmitsMemberAndClosesWithItsClock(t *testing.T) {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"memberId":"guest","role":"member","mode":"live_launch"}`))
	}))
	defer core.Close()
	room, err := newPublicPartyRoom("LIVE1", "ep1", time.Now().Add(time.Hour), 5*time.Minute, partyVerifiedMembership{MemberID: "guest", Role: "member", Mode: "live_launch"})
	if err != nil {
		t.Fatal(err)
	}
	credential, err := room.admit(context.Background(), core.Client(), core.URL, "service-token", "device", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(room.transport)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer " + credential}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.WriteJSON(partyWireDelta{Kind: "chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	var event partyWireDelta
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatal(err)
	}
	room.close()
	if err := conn.ReadJSON(&event); err == nil {
		t.Fatal("closed public room left connection open")
	}
	if _, err := room.admit(context.Background(), core.Client(), core.URL, "service-token", "device", time.Now().Add(time.Minute)); err == nil {
		t.Fatal("closed public room admitted member")
	}
}
