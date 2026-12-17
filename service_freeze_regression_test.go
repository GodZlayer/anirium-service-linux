package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestServiceFreezeNoDeadlockBetweenSwarmMuAndSubtitleBundle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cache := newMediaInputCache(ctx, nil)
	b := cache.bundle()

	swarmMu.Lock()
	oldCtx, oldInputs := playbackContext, playbackInputs
	oldLinks, oldStreams := activeLinks, probedStreams
	oldGen := playbackGeneration
	playbackContext, playbackInputs = ctx, cache
	playbackGeneration++
	gen := playbackGeneration
	activeLinks = []string{"src-1"}
	probedStreams = map[string][]ffprobeStream{
		"src-1": {{Index: 2, CodecType: "subtitle", CodecName: "subrip"}},
	}
	swarmMu.Unlock()

	defer func() {
		cancel()
		b.wait()
		swarmMu.Lock()
		playbackContext, playbackInputs = oldCtx, oldInputs
		activeLinks, probedStreams = oldLinks, oldStreams
		playbackGeneration = oldGen
		swarmMu.Unlock()
	}()

	done := make(chan struct{})
	var wg sync.WaitGroup

	// Goroutine 1: continuously calls startExtras (acquires b.mu)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 150; i++ {
			b.startExtras([]SubtitleTrack{{
				ID:          fmt.Sprintf("external-%d-%d", gen, i),
				Language:    "por",
				Kind:        "external",
				StreamIndex: -1,
			}})
		}
	}()

	// Goroutine 2: continuously calls buildTelemetrySnapshotPayload & buildCurrentManifest (swarmMu.RLock -> b.mu)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 150; i++ {
			_ = buildTelemetrySnapshotPayload()
			_ = buildCurrentManifest()
		}
	}()

	// Goroutine 3: continuously takes swarmMu.Lock() (writer lock, like startStatsTracker)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 150; i++ {
			swarmMu.Lock()
			connectedPeers = i
			swarmMu.Unlock()
		}
	}()

	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock detected between swarmMu and subtitleBundle.mu")
	}
}

func TestServiceFreezeWSReadPumpNotBlockedByPreparePlaybackMu(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(handleWebSocket))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	headers := http.Header{}
	headers.Set("Origin", "http://localhost:8080")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close()

	readWSEventMatching(t, conn, 3*time.Second, func(ev string, _ map[string]interface{}) bool {
		return ev == "status"
	})

	// Hold preparePlaybackMu to simulate an active provider search in executePlaybackPrepare.
	preparePlaybackMu.Lock()
	unlocked := false
	defer func() {
		if !unlocked {
			preparePlaybackMu.Unlock()
		}
	}()

	// Send multiple rapid seeks while preparePlaybackMu is held.
	for i := 0; i < 3; i++ {
		if err := conn.WriteJSON(map[string]interface{}{
			"action":   "seek",
			"quality":  "1080p",
			"position": float64(i * 12),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Send a ping right after; readPump must remain responsive and answer pong immediately.
	if err := conn.WriteJSON(map[string]interface{}{"action": "ping"}); err != nil {
		t.Fatal(err)
	}
	readWSEventMatching(t, conn, 2*time.Second, func(ev string, _ map[string]interface{}) bool {
		return ev == "pong"
	})

	preparePlaybackMu.Unlock()
	unlocked = true

	// The latest seek should still complete and emit window_requested.
	readWSEventMatching(t, conn, 3*time.Second, func(ev string, _ map[string]interface{}) bool {
		return ev == "window_requested"
	})
}

func TestServiceFreezeSessionManagerTouchByTicketPreventsReap(t *testing.T) {
	mgr := newSessionManager(t.TempDir(), 4)
	slot := mgr.CreateOrReplace("sess-touch-1", "ticket-touch-1", 1)

	slot.mu.Lock()
	slot.LastActivity = time.Now().Add(-10 * time.Minute)
	slot.mu.Unlock()

	mgr.TouchByTicket("ticket-touch-1")

	reaped := mgr.ReapIdleSessions(5 * time.Minute)
	if reaped != 0 {
		t.Fatalf("expected 0 reaped sessions after TouchByTicket, got %d", reaped)
	}
	if _, ok := mgr.GetByTicket("ticket-touch-1"); !ok {
		t.Fatal("expected touched session to remain active")
	}
}

func TestServiceFreezeLANIPCache(t *testing.T) {
	lanIPMu.Lock()
	cachedLANIP = "192.168.55.77"
	cachedLANExpires = time.Now().Add(10 * time.Second)
	lanIPMu.Unlock()
	defer func() {
		lanIPMu.Lock()
		cachedLANIP = ""
		cachedLANExpires = time.Time{}
		lanIPMu.Unlock()
	}()

	if got := detectPrimaryLANIPv4(); got != "192.168.55.77" {
		t.Fatalf("expected cached LAN IP 192.168.55.77, got %q", got)
	}
}
