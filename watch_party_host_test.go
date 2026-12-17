package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPartyHostAdvertisesOnlyConnectionMetadata(t *testing.T) {
	room, err := newPrivatePartyRoom("ROOM", partyVerifiedMembership{MemberID: "leader", Role: "leader", Mode: "party"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host, err := startPartyHost(ctx, room, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if r.Method != http.MethodPost || r.URL.Path != "/api/watch-party/rooms/ROOM/service-discovery" || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("X-Anirium-Device") != "device" {
			t.Error("invalid advertisement request")
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 2 || payload["endpoint"] != "wss://peer.example/party" || payload["fingerprint"] != host.fingerprint {
			t.Errorf("invalid metadata: %v", payload)
		}
	}))
	defer core.Close()
	if err := host.advertise(context.Background(), core.Client(), core.URL, "room", "token", "device", "wss://peer.example/party"); err != nil {
		t.Fatal(err)
	}
}

func TestPartyHostServesPinnedConnectionAndStopsWithContext(t *testing.T) {
	room, err := newPrivatePartyRoom("ROOM", partyVerifiedMembership{MemberID: "leader", Role: "leader", Mode: "party"})
	if err != nil {
		t.Fatal(err)
	}
	credential, err := room.admission.issue("guest", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host, err := startPartyHost(ctx, room, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	client, err := connectPartyPeer(context.Background(), "wss://"+host.listener.Addr().String(), credential, host.fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	_ = client.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := client.send(partyWireDelta{Kind: "chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if event, err := client.receive(); err != nil || event.Text != "hello" {
		t.Fatalf("event: %+v, %v", event, err)
	}
	cancel()
	if _, err := client.receive(); err == nil {
		t.Fatal("connection remained open after room shutdown")
	}
}
