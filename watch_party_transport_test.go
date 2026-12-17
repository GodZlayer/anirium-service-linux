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

func TestPublicPartyClockStartsReadyRoomAndStopsOnCancellation(t *testing.T) {
	transport, err := newPublicPartyTransport("ep1", time.Now().Add(-5*time.Minute), 5*time.Minute, func(token string) (string, bool) { return "guest", token == "valid" })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(transport)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer valid"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buffer := 15.0
	if err := conn.WriteJSON(partyWireDelta{Kind: "ready", BufferedSeconds: &buffer}); err != nil {
		t.Fatal(err)
	}
	var delta partyWireDelta
	if err := conn.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); transport.runPublicClock(ctx, 10*time.Millisecond) }()
	if err := conn.ReadJSON(&delta); err != nil {
		cancel()
		t.Fatal(err)
	}
	if delta.Phase != "playing" || delta.Playing == nil || !*delta.Playing {
		cancel()
		t.Fatalf("unexpected state: %+v", delta)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("room clock did not stop")
	}
	if err := conn.ReadJSON(&delta); err == nil {
		t.Fatal("room cancellation left peer connected")
	}
}

func TestPartyTransportAuthenticatesAndRestrictsLeaderControls(t *testing.T) {
	transport := newPartyTransport("leader", false, func(token string) (string, bool) {
		switch token {
		case "leader-token":
			return "leader", true
		case "guest-token":
			return "guest", true
		default:
			return "", false
		}
	})
	server := httptest.NewServer(transport)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	_, response, err := websocket.DefaultDialer.Dial(url, nil)
	if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatal("unauthorized connection accepted")
	}
	connect := func(token string) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Authorization": {"Bearer " + token}})
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	guest := connect("guest-token")
	defer guest.Close()
	_ = guest.SetReadDeadline(time.Now().Add(3 * time.Second))
	playing := true
	if err := guest.WriteJSON(partyWireDelta{Kind: "sync", EpisodeID: "ep1", Playing: &playing}); err != nil {
		t.Fatal(err)
	}
	if err := guest.WriteJSON(partyWireDelta{Kind: "chat", Text: "hello", MemberID: "leader"}); err != nil {
		t.Fatal(err)
	}
	var got partyWireDelta
	if err := guest.ReadJSON(&got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "chat" || got.MemberID != "guest" || got.Text != "hello" {
		t.Fatalf("unexpected delta: %+v", got)
	}
	leader := connect("leader-token")
	defer leader.Close()
	invalid := -1.0
	if err := leader.WriteJSON(partyWireDelta{Kind: "sync", EpisodeID: "ep1", Position: &invalid, Playing: &playing}); err != nil {
		t.Fatal(err)
	}
	if err := leader.WriteJSON(partyWireDelta{Kind: "sync", EpisodeID: "ep1", Playing: &playing}); err != nil {
		t.Fatal(err)
	}
	if err := guest.ReadJSON(&got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "sync" || got.MemberID != "leader" || got.EpisodeID != "ep1" || got.Playing == nil || !*got.Playing || got.Revision != 1 {
		t.Fatalf("unexpected leader delta: %+v", got)
	}
	position := 45.0
	if err := leader.WriteJSON(partyWireDelta{Kind: "sync", Position: &position}); err != nil {
		t.Fatal(err)
	}
	got = partyWireDelta{}
	if err := guest.ReadJSON(&got); err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || got.Position == nil || *got.Position != 45 || got.EpisodeID != "" {
		t.Fatalf("unexpected partial delta: %+v", got)
	}
	lateGuest := connect("guest-token")
	defer lateGuest.Close()
	_ = lateGuest.SetReadDeadline(time.Now().Add(3 * time.Second))
	var snapshot partyWireDelta
	if err := lateGuest.ReadJSON(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Revision != 2 || snapshot.EpisodeID != "ep1" || snapshot.Position == nil || *snapshot.Position < 45 || snapshot.Playing == nil || !*snapshot.Playing {
		t.Fatalf("unexpected late join state: %+v", snapshot)
	}
}

func TestPartyTransportRevokesMembersAndClosesRoom(t *testing.T) {
	transport := newPartyTransport("leader", false, func(token string) (string, bool) {
		return token, token == "leader" || token == "guest"
	})
	server := httptest.NewServer(transport)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	dial := func(member string) (*websocket.Conn, *http.Response, error) {
		return websocket.DefaultDialer.Dial(url, http.Header{"Authorization": {"Bearer " + member}})
	}
	guest, _, err := dial("guest")
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	// An echo confirms that the connection has joined before moderation.
	if err := guest.WriteJSON(partyWireDelta{Kind: "chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	var delta partyWireDelta
	if err := guest.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	transport.revokeMember("guest")
	_ = guest.SetReadDeadline(time.Now().Add(time.Second))
	if err := guest.ReadJSON(&delta); err == nil {
		t.Fatal("revoked member remained connected")
	}
	if _, response, err := dial("guest"); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatal("revoked member reconnected")
	}
	leader, _, err := dial("leader")
	if err != nil {
		t.Fatal(err)
	}
	defer leader.Close()
	if err := leader.WriteJSON(partyWireDelta{Kind: "chat", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := leader.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	transport.closeRoom()
	_ = leader.SetReadDeadline(time.Now().Add(time.Second))
	if err := leader.ReadJSON(&delta); err == nil {
		t.Fatal("room close left a member connected")
	}
	if _, response, err := dial("leader"); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatal("closed room accepted a connection")
	}
}

func TestPublicPartyTransportPublishesSyncPhasesAndClosesOnTimeout(t *testing.T) {
	launch := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	transport, err := newPublicPartyTransport("ep1", launch, 5*time.Minute, func(token string) (string, bool) { return "guest", token == "valid" })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(transport)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer valid"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.WriteJSON(partyWireDelta{Kind: "chat", Text: "ready"}); err != nil {
		t.Fatal(err)
	}
	var got partyWireDelta
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		at    time.Time
		phase string
	}{
		{launch, "stabilizing"},
		{launch.Add(5 * time.Minute), "overtime"},
		{launch.Add(10 * time.Minute), "ended"},
	} {
		if phase := transport.advancePublicRoom(step.at); phase != step.phase {
			t.Fatalf("phase = %s", phase)
		}
		got = partyWireDelta{}
		if err := conn.ReadJSON(&got); err != nil {
			t.Fatal(err)
		}
		if got.Kind != "sync" || got.Phase != step.phase || got.EpisodeID != "ep1" || got.Playing == nil || *got.Playing {
			t.Fatalf("unexpected public delta: %+v", got)
		}
	}
	if err := conn.ReadJSON(&got); err == nil {
		t.Fatal("timed-out room left connection open")
	}
}

func TestPublicPartyStartsOnlyAfterAllConnectedPeersAreReady(t *testing.T) {
	launch := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	transport, err := newPublicPartyTransport("ep1", launch, 5*time.Minute, func(token string) (string, bool) { return token, token != "" })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(transport)
	defer server.Close()
	connect := func(token string) *websocket.Conn {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Authorization": {"Bearer " + token}})
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		return conn
	}
	first := connect("first")
	defer first.Close()
	second := connect("second")
	defer second.Close()
	buffer := 15.0
	if err := first.WriteJSON(partyWireDelta{Kind: "ready", BufferedSeconds: &buffer}); err != nil {
		t.Fatal(err)
	}
	var delta partyWireDelta
	if err := first.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if err := second.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if phase := transport.advancePublicRoom(launch.Add(5 * time.Minute)); phase != "overtime" {
		t.Fatalf("phase = %s", phase)
	}
	if err := first.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if err := second.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if err := second.WriteJSON(partyWireDelta{Kind: "ready", BufferedSeconds: &buffer}); err != nil {
		t.Fatal(err)
	}
	if err := first.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if err := second.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if phase := transport.advancePublicRoom(launch.Add(6 * time.Minute)); phase != "playing" {
		t.Fatalf("phase = %s", phase)
	}
	if err := first.ReadJSON(&delta); err != nil {
		t.Fatal(err)
	}
	if delta.Phase != "playing" || delta.Playing == nil || !*delta.Playing {
		t.Fatalf("unexpected delta: %+v", delta)
	}
}
