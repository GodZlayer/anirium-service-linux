package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPartyClientChecksCertificateBeforeSendingCredential(t *testing.T) {
	admission := newPartyAdmission()
	credential, err := admission.issue("guest", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	transport := newPartyTransport("leader", false, admission.authorize)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		transport.ServeHTTP(w, r)
	}))
	defer server.Close()
	endpoint := "wss" + strings.TrimPrefix(server.URL, "https")
	if _, err := connectPartyPeer(context.Background(), endpoint, credential, strings.Repeat("00", 32)); err == nil {
		t.Fatal("wrong certificate accepted")
	}
	if requests.Load() != 0 {
		t.Fatal("credential was sent before certificate validation")
	}
	sum := sha256.Sum256(server.Certificate().Raw)
	client, err := connectPartyPeer(context.Background(), endpoint, credential, hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	if requests.Load() != 1 {
		t.Fatal("valid peer did not receive handshake")
	}
}

func TestPartyClientExchangesDeltasWithAuthorizedRoom(t *testing.T) {
	admission := newPartyAdmission()
	credential, err := admission.issue("guest", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	transport := newPartyTransport("leader", false, admission.authorize)
	server := httptest.NewServer(transport)
	defer server.Close()
	client, err := connectPartyPeer(context.Background(), "ws"+strings.TrimPrefix(server.URL, "http"), credential)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	_ = client.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := client.send(partyWireDelta{Kind: "chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	event, err := client.receive()
	if err != nil || event.Kind != "chat" || event.MemberID != "guest" || event.Text != "hello" {
		t.Fatalf("event: %+v, %v", event, err)
	}
	transport.revokeMember("guest")
	if _, err := client.receive(); err == nil {
		t.Fatal("revoked connection remained open")
	}
}

func TestPartyClientRejectsUnencryptedRemoteEndpoints(t *testing.T) {
	if _, err := connectPartyPeer(context.Background(), "ws://192.0.2.1:8080/party", "secret"); err == nil {
		t.Fatal("unencrypted remote endpoint accepted")
	}
	if _, err := connectPartyPeer(context.Background(), "wss://user:pass@example.com/party", "secret"); err == nil {
		t.Fatal("endpoint credentials accepted")
	}
}

func TestPartyClientMergesDeltasAndRejectsStaleUpdates(t *testing.T) {
	state := partyClientState{}
	position := 42.0
	playing := true
	if !state.applySync(partyWireDelta{Kind: "sync", EpisodeID: "ep1", Position: &position, Playing: &playing, Revision: 1}) {
		t.Fatal("initial state rejected")
	}
	paused := false
	if !state.applySync(partyWireDelta{Kind: "sync", Playing: &paused, Revision: 2}) {
		t.Fatal("pause delta rejected")
	}
	if state.EpisodeID != "ep1" || state.Position != 42 || state.Playing {
		t.Fatalf("state: %+v", state)
	}
	if state.applySync(partyWireDelta{Kind: "sync", Playing: &playing, Revision: 1}) || state.Playing {
		t.Fatal("stale event changed playback")
	}
}
