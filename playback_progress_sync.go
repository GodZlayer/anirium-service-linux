package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	playbackProgressMinIntervalSeconds = 10.0
	playbackProgressStartSeconds       = 3.0
	playbackProgressJumpSeconds        = 15.0
)

type playbackProgressSyncState struct {
	mu           sync.Mutex
	episodeKey   string
	lastSentAt   time.Time
	lastSentPos  float64
	sentWatching bool
	sentComplete bool
}

var globalPlaybackProgressSync = &playbackProgressSyncState{}

func isPlaybackProgressCompleted(position, duration float64, explicit bool) bool {
	if explicit {
		return true
	}
	if duration <= 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
		return false
	}
	threshold := math.Min(duration*0.85, math.Max(0, duration-90))
	return position >= threshold
}

// maybeSyncPlaybackProgressToServer forwards exact player timing directly from the
// local anirium-service to the Anirium server (Player -> Service -> Server -> Reverb WS -> Site).
func maybeSyncPlaybackProgressToServer(position, duration float64, explicitCompleted bool) {
	if math.IsNaN(position) || math.IsInf(position, 0) || position < 0 {
		return
	}
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
		duration = 0
	}

	swarmMu.RLock()
	token := strings.TrimSpace(currentSessionToken)
	deviceID := strings.TrimSpace(currentSessionDeviceID)
	workID := strings.TrimSpace(currentSessionWorkID)
	episodeID := strings.TrimSpace(currentSessionEpisodeID)
	episodeNum := currentSessionEpisodeNum
	if duration <= 0 {
		duration = playbackEpisodeDurationLocked()
	}
	swarmMu.RUnlock()

	if token == "" || deviceID == "" || (episodeID == "" && workID == "") {
		return
	}

	completed := isPlaybackProgressCompleted(position, duration, explicitCompleted)
	if !completed && position < playbackProgressStartSeconds {
		return
	}

	episodeKey := episodeID
	if episodeKey == "" {
		episodeKey = workID
	}

	now := time.Now()
	shouldSend := false

	globalPlaybackProgressSync.mu.Lock()
	if globalPlaybackProgressSync.episodeKey != episodeKey {
		globalPlaybackProgressSync.episodeKey = episodeKey
		globalPlaybackProgressSync.lastSentAt = time.Time{}
		globalPlaybackProgressSync.lastSentPos = -1
		globalPlaybackProgressSync.sentWatching = false
		globalPlaybackProgressSync.sentComplete = false
	}

	if completed && !globalPlaybackProgressSync.sentComplete {
		shouldSend = true
		globalPlaybackProgressSync.sentComplete = true
		globalPlaybackProgressSync.sentWatching = true
	} else if !globalPlaybackProgressSync.sentWatching && position >= playbackProgressStartSeconds {
		shouldSend = true
		globalPlaybackProgressSync.sentWatching = true
	} else if !globalPlaybackProgressSync.lastSentAt.IsZero() {
		elapsed := now.Sub(globalPlaybackProgressSync.lastSentAt).Seconds()
		posDelta := math.Abs(position - globalPlaybackProgressSync.lastSentPos)
		if elapsed >= playbackProgressMinIntervalSeconds || posDelta >= playbackProgressJumpSeconds {
			shouldSend = true
		}
	}

	if shouldSend {
		globalPlaybackProgressSync.lastSentAt = now
		globalPlaybackProgressSync.lastSentPos = position
	}
	globalPlaybackProgressSync.mu.Unlock()

	if !shouldSend {
		return
	}

	go postPlaybackProgressToCore(token, deviceID, workID, episodeID, episodeNum, position, duration, completed)
}

// flushPlaybackProgressToServer immediately persists the current session position on close_session.
func flushPlaybackProgressToServer() {
	swarmMu.RLock()
	token := strings.TrimSpace(currentSessionToken)
	deviceID := strings.TrimSpace(currentSessionDeviceID)
	workID := strings.TrimSpace(currentSessionWorkID)
	episodeID := strings.TrimSpace(currentSessionEpisodeID)
	episodeNum := currentSessionEpisodeNum
	position := currentPlaybackSession.Position
	duration := playbackEpisodeDurationLocked()
	swarmMu.RUnlock()

	if token == "" || deviceID == "" || (episodeID == "" && workID == "") || position < playbackProgressStartSeconds {
		return
	}

	completed := isPlaybackProgressCompleted(position, duration, false)
	go postPlaybackProgressToCore(token, deviceID, workID, episodeID, episodeNum, position, duration, completed)
}

func postPlaybackProgressToCore(
	token, deviceID, workID, episodeID string,
	episodeNum int,
	position, duration float64,
	completed bool,
) {
	payload := map[string]any{
		"positionSeconds": math.Floor(position),
		"durationSeconds": math.Floor(duration),
		"completed":       completed,
	}
	if workID != "" {
		payload["workId"] = workID
	}
	if episodeID != "" {
		payload["episodeId"] = episodeID
	}
	if episodeNum > 0 {
		payload["episodeNumber"] = episodeNum
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, configuredCoreURL()+"/api/service/playback/progress", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Anirium-Device", deviceID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")

	resp, err := coreAuthorizationClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
}
