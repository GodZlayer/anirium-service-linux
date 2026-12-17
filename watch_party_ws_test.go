package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestPartySessionConnectsAfterMembershipVerification(t *testing.T) {
	var advertisedEndpoint string
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/service-discovery") {
			_ = json.NewEncoder(w).Encode(map[string]any{"services": []map[string]string{{"memberId": "leader", "endpoint": advertisedEndpoint, "fingerprint": ""}}})
			return
		}
		_, _ = w.Write([]byte(`{"memberId":"guest","role":"member","mode":"party"}`))
	}))
	defer core.Close()
	t.Setenv("ANIRIUM_CORE_URL", core.URL)
	admission := newPartyAdmission()
	credential, err := admission.issue("guest", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	leaderCredential, err := admission.issue("leader", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	transport := newPartyTransport("leader", false, admission.authorize)
	server := httptest.NewServer(transport)
	defer server.Close()
	advertisedEndpoint = "ws" + strings.TrimPrefix(server.URL, "http")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local := &wsClient{ctx: ctx, send: make(chan []byte, 8)}
	cmd := map[string]interface{}{"roomId": "ROOM", "serviceToken": "token", "deviceId": "device", "endpoint": advertisedEndpoint, "credential": credential}
	go local.connectPartySession(cmd, local.partySeq.Add(1))
	select {
	case raw := <-local.send:
		var event struct {
			Event   string `json:"event"`
			Payload struct {
				Connected bool   `json:"connected"`
				RoomID    string `json:"roomId"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &event) != nil || event.Event != "party_connection" || !event.Payload.Connected || event.Payload.RoomID != "ROOM" {
			t.Fatalf("event: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connection event timed out")
	}
	leader, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer " + leaderCredential}})
	if err != nil {
		t.Fatal(err)
	}
	defer leader.Close()
	playing, position := true, 42.0
	if err := leader.WriteJSON(partyWireDelta{Kind: "sync", EpisodeID: "ep1", Playing: &playing, Position: &position}); err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-local.send:
		var event struct {
			Event   string           `json:"event"`
			Payload partyClientState `json:"payload"`
		}
		if json.Unmarshal(raw, &event) != nil || event.Event != "party_delta" || event.Payload.RoomID != "ROOM" || event.Payload.EpisodeID != "ep1" || event.Payload.Position != 42 {
			t.Fatalf("delta: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("party delta timed out")
	}
	local.handleCommand(map[string]interface{}{"action": "party_peer_delta", "kind": "chat", "text": "oi"})
	select {
	case raw := <-local.send:
		var event struct {
			Event   string         `json:"event"`
			Payload partyWireDelta `json:"payload"`
		}
		if json.Unmarshal(raw, &event) != nil || event.Event != "party_chat" || event.Payload.MemberID != "guest" || event.Payload.Text != "oi" {
			t.Fatalf("chat: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("chat event timed out")
	}
	local.stopPartySession()
}
