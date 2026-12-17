package main

import (
	"context"
	"testing"
	"time"
)

func TestSessionAffinityRanksNextEpisodeByWinningReleaseGroupAndTags(t *testing.T) {
	store := newSessionAffinityStore(16, time.Hour)

	mOther := "magnet:?xt=urn:btih:1111111111111111111111111111111111111111&dn=%5BErai-raws%5D+Frieren+-+02+%5B720p%5D.mkv"
	mFallback := "magnet:?xt=urn:btih:2222222222222222222222222222222222222222&dn=%5BJudas%5D+Frieren+-+02+%5B1080p%5D%5BHEVC%5D.mkv"
	mWinner := "magnet:?xt=urn:btih:3333333333333333333333333333333333333333&dn=%5BSubsPlease%5D+Frieren+-+02+%281080p%29+%5BHEVC%5D.mkv"

	hOther, _ := normalizedMagnetHash(mOther)
	hFallback, _ := normalizedMagnetHash(mFallback)
	hWinner, _ := normalizedMagnetHash(mWinner)

	prov := map[string]magnetProvenance{
		hOther:    {AddonIDs: []string{"addon-a"}},
		hFallback: {AddonIDs: []string{"addon-b"}},
		hWinner:   {AddonIDs: []string{"addon-a"}},
	}

	// Episode 1 succeeded with [SubsPlease] 1080p HEVC on addon-a.
	store.RecordWinningRelease(
		"work-frieren",
		"Frieren",
		"[SubsPlease] Frieren - 01 (1080p) [HEVC].mkv",
		"1080p",
		"jpn",
		"por",
		true,
		[]string{"addon-a"},
	)

	ranked := store.RankMagnetsForWork("work-frieren", "Frieren", []string{mOther, mFallback, mWinner}, prov)
	if len(ranked) != 3 {
		t.Fatalf("expected 3 ranked magnets, got %d", len(ranked))
	}
	if ranked[0] != mWinner {
		t.Fatalf("expected [SubsPlease] release to be ranked first, got %s", ranked[0])
	}
	// Fallback [Judas] shares 1080p + HEVC so it should outrank [Erai-raws] 720p.
	if ranked[1] != mFallback {
		t.Fatalf("expected [Judas] 1080p HEVC fallback second, got %s", ranked[1])
	}
}

func TestSessionAffinityIsolatesWorksAndPreservesOrderOnMiss(t *testing.T) {
	store := newSessionAffinityStore(16, time.Hour)
	store.RecordWinningRelease("work-a", "Anime A", "[SubsPlease] Anime A - 01 (1080p).mkv", "1080p", "jpn", "por", true, []string{"addon-1"})

	m1 := "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&dn=%5BErai-raws%5D+Anime+B+-+01+%5B720p%5D.mkv"
	m2 := "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb&dn=%5BSubsPlease%5D+Anime+B+-+01+%281080p%29.mkv"

	// Different work must not inherit work-a's affinity.
	ranked := store.RankMagnetsForWork("work-b", "Anime B", []string{m1, m2}, nil)
	if ranked[0] != m1 || ranked[1] != m2 {
		t.Fatalf("expected original order preserved for unrelated work, got %v", ranked)
	}
}

func TestEpisodeSessionMemoryParkAndRestoreInstantSwitch(t *testing.T) {
	swarmMu.Lock()
	retireAllParkedEpisodeSessionsLocked()
	resetPlaybackLocked()
	defer func() {
		retireAllParkedEpisodeSessionsLocked()
		resetPlaybackLocked()
		swarmMu.Unlock()
	}()

	// Populate Episode 1 active state.
	gen1 := playbackGeneration
	ctx1 := playbackContext
	currentEpisodeKey = "scope:acc:work-1:s1e1"
	activeLinks = []string{"magnet:?xt=urn:btih:1111111111111111111111111111111111111111&dn=Ep1"}
	playbackMagnets = append([]string(nil), activeLinks...)
	currentMixQualities = []string{"1080p", "720p"}
	externalSubtitles = []ProviderSubtitle{{URL: "https://example.test/ep1.vtt", Language: "por"}}
	winCtx, winCancel := context.WithCancel(ctx1)
	currentPlaybackWindow = &playbackWindow{
		ID:                "win-ep1",
		Quality:           "1080p",
		Audio:             "jpn",
		Start:             0,
		Duration:          60,
		DeliveredDuration: 60,
		Status:            "ready",
		ctx:               winCtx,
		cancel:            winCancel,
	}

	if !parkActiveEpisodeSessionLocked() {
		t.Fatalf("expected Episode 1 to park successfully")
	}
	if ctx1.Err() != nil {
		t.Fatalf("expected parked Episode 1 context to remain alive, got %v", ctx1.Err())
	}
	if len(parkedEpisodeMagnetsLocked()) != 1 {
		t.Fatalf("expected 1 parked magnet retained, got %d", len(parkedEpisodeMagnetsLocked()))
	}

	// Start Episode 2.
	gen2 := resetPlaybackLocked()
	if gen2 <= gen1 {
		t.Fatalf("expected unique generation for Episode 2, got gen2=%d <= gen1=%d", gen2, gen1)
	}
	currentEpisodeKey = "scope:acc:work-1:s1e2"
	activeLinks = []string{"magnet:?xt=urn:btih:2222222222222222222222222222222222222222&dn=Ep2"}
	playbackMagnets = append([]string(nil), activeLinks...)
	currentMixQualities = []string{"720p"}

	// Switch back to Episode 1 — should restore instantaneously and park Episode 2.
	if !restoreParkedEpisodeSessionLocked("scope:acc:work-1:s1e1") {
		t.Fatalf("expected Episode 1 to restore from parked session memory")
	}
	if currentEpisodeKey != "scope:acc:work-1:s1e1" || playbackGeneration != gen1 {
		t.Fatalf("expected Episode 1 restored (epKey=%s gen=%d), want gen=%d", currentEpisodeKey, playbackGeneration, gen1)
	}
	if len(currentMixQualities) != 2 || len(externalSubtitles) != 1 {
		t.Fatalf("expected Episode 1 qualities and subtitles restored")
	}
	if !restoreParkedPlaybackTimelineLocked("1080p", "jpn", 12) {
		t.Fatalf("expected Episode 1 ready timeline to be immediately restorable")
	}

	// Switch back to Episode 2 — should also be parked and restorable.
	if !restoreParkedEpisodeSessionLocked("scope:acc:work-1:s1e2") {
		t.Fatalf("expected Episode 2 to restore from parked session memory")
	}
	if currentEpisodeKey != "scope:acc:work-1:s1e2" || playbackGeneration != gen2 {
		t.Fatalf("expected Episode 2 restored (epKey=%s gen=%d), want gen=%d", currentEpisodeKey, playbackGeneration, gen2)
	}

	// Starting a brand-new Episode 3 must not collide with gen1 or gen2.
	gen3 := resetPlaybackLocked()
	if gen3 <= gen2 {
		t.Fatalf("expected Episode 3 generation %d > %d", gen3, gen2)
	}
}

func TestEpisodeSessionMemoryEvictsOldestBeyondLimit(t *testing.T) {
	swarmMu.Lock()
	retireAllParkedEpisodeSessionsLocked()
	resetPlaybackLocked()
	defer func() {
		retireAllParkedEpisodeSessionsLocked()
		resetPlaybackLocked()
		swarmMu.Unlock()
	}()

	var contexts []context.Context
	for i := 1; i <= maxParkedEpisodeSessions+1; i++ {
		resetPlaybackLocked()
		contexts = append(contexts, playbackContext)
		currentEpisodeKey = "ep-" + string(rune('0'+i))
		activeLinks = []string{"magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + string(rune('0'+i))}
		playbackMagnets = append([]string(nil), activeLinks...)
		if !parkActiveEpisodeSessionLocked() {
			t.Fatalf("failed to park episode %d", i)
		}
	}

	if len(parkedEpisodeSessions) != maxParkedEpisodeSessions {
		t.Fatalf("expected %d parked sessions, got %d", maxParkedEpisodeSessions, len(parkedEpisodeSessions))
	}
	if contexts[0].Err() == nil {
		t.Fatalf("expected oldest parked episode context to be cancelled on eviction")
	}
	for i := 1; i < len(contexts); i++ {
		if contexts[i].Err() != nil {
			t.Fatalf("expected newer parked episode %d to remain alive, got %v", i+1, contexts[i].Err())
		}
	}
}
