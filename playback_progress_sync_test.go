package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestIsPlaybackProgressCompleted(t *testing.T) {
	if isPlaybackProgressCompleted(10, 1440, false) {
		t.Fatal("10s of 24m should not be completed")
	}
	if !isPlaybackProgressCompleted(1360, 1440, false) {
		t.Fatal("1360s of 1440s (within last 90s) should be completed")
	}
	if !isPlaybackProgressCompleted(1230, 1440, false) {
		t.Fatal("1230s of 1440s (>85%) should be completed")
	}
	if !isPlaybackProgressCompleted(5, 0, true) {
		t.Fatal("explicit completed should always be true")
	}
}

func TestMaybeSyncPlaybackProgressToServerSendsWatchingAndCompleted(t *testing.T) {
	var mu sync.Mutex
	var received []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/service/playback/progress" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("X-Anirium-Device") != "dev-1" {
			t.Errorf("missing auth headers")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		received = append(received, payload)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"saved"}`))
	}))
	defer srv.Close()

	t.Setenv("ANIRIUM_CORE_URL", srv.URL)
	oldClient := coreAuthorizationClient
	coreAuthorizationClient = srv.Client()
	defer func() { coreAuthorizationClient = oldClient }()

	swarmMu.Lock()
	oldToken, oldDev, oldWork, oldEp, oldNum := currentSessionToken, currentSessionDeviceID, currentSessionWorkID, currentSessionEpisodeID, currentSessionEpisodeNum
	currentSessionToken = "test-token"
	currentSessionDeviceID = "dev-1"
	currentSessionWorkID = "01950000-0000-7000-8000-000000000001"
	currentSessionEpisodeID = "01950000-0000-7000-8000-000000000002"
	currentSessionEpisodeNum = 5
	swarmMu.Unlock()
	defer func() {
		swarmMu.Lock()
		currentSessionToken, currentSessionDeviceID, currentSessionWorkID, currentSessionEpisodeID, currentSessionEpisodeNum = oldToken, oldDev, oldWork, oldEp, oldNum
		swarmMu.Unlock()
	}()

	globalPlaybackProgressSync.mu.Lock()
	globalPlaybackProgressSync.episodeKey = ""
	globalPlaybackProgressSync.mu.Unlock()

	// 1) Initial watching event (>= 3s) should send immediately
	maybeSyncPlaybackProgressToServer(5, 1440, false)
	// 2) Immediate duplicate within throttle window should NOT send
	maybeSyncPlaybackProgressToServer(6, 1440, false)
	// 3) Crossing completion threshold should send immediately
	maybeSyncPlaybackProgressToServer(1360, 1440, false)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatalf("expected 2 progress sync calls (watching + completed), got %d", len(received))
	}
	var sawWatching, sawCompleted bool
	for _, call := range received {
		if call["completed"] == false {
			sawWatching = true
		}
		if call["completed"] == true {
			sawCompleted = true
		}
	}
	if !sawWatching || !sawCompleted {
		t.Fatalf("expected both watching and completed calls, got %#v", received)
	}
}
