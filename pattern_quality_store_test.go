package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPatternQualityStoreLoadsEntriesWithoutLanguageMaps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pattern_quality.json")
	if err := os.WriteFile(path, []byte(`{"patterns":{"addon|":{"samples":2,"timeoutCount":2},"missing|":null}}`), 0600); err != nil {
		t.Fatal(err)
	}
	store := newPatternQualityStore(dir)
	// This test exercises loaded counts in memory; avoid an unrelated async disk write during TempDir cleanup.
	store.lastSave = time.Now()
	store.RecordProbe("addon", "", "work", time.Second, true, []string{"jpn"}, []string{"por"}, false)
	store.RecordProbe("missing", "", "work", time.Second, true, []string{"jpn"}, []string{"por"}, false)
	for _, key := range []string{"addon|", "missing|"} {
		entry := store.patterns[key]
		if entry == nil || entry.AudioCounts["jpn"] != 1 || entry.SubCounts["por"] != 1 {
			t.Fatalf("language counts not restored for %q: %+v", key, entry)
		}
	}
}

func TestPatternQualityStoreHashesGroupTagsAndRanksByAudioAndPeerQuality(t *testing.T) {
	dir := t.TempDir()
	store := newPatternQualityStore(dir)

	// Record a fast, reliable group that actually delivers PT-BR audio + positioned subs
	store.RecordProbe(
		"remote-aaa111",
		"[FastMultiGroup] Example Anime S01E01 1080p MULTI-AUDIO",
		"work-uuid-1",
		450*time.Millisecond,
		true,
		[]string{"jpn", "por", "eng"},
		[]string{"por", "eng"},
		true,
	)
	// Record a slow/failing group
	store.RecordProbe("remote-bbb222", "[DeadGroup] Example Anime S01E01 1080p MULTI", "work-uuid-1", 25*time.Second, false, nil, nil, false)
	store.RecordProbe("remote-bbb222", "[DeadGroup] Example Anime S01E02 1080p MULTI", "work-uuid-1", 25*time.Second, false, nil, nil, false)

	store.mu.Lock()
	store.saveLocked(true)
	store.mu.Unlock()
	time.Sleep(50 * time.Millisecond)

	// Verify Zero-Piracy / no plaintext group names on disk
	raw, err := os.ReadFile(filepath.Join(dir, "pattern_quality.json"))
	if err == nil {
		content := string(raw)
		if strings.Contains(content, "FastMultiGroup") || strings.Contains(content, "DeadGroup") || strings.Contains(content, "work-uuid-1") {
			t.Fatalf("plaintext group or work key leaked into pattern_quality.json: %s", content)
		}
	}

	mDead := "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&dn=%5BDeadGroup%5D+Example+Anime+S01E03"
	mFast := "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb&dn=%5BFastMultiGroup%5D+Example+Anime+S01E03"
	prov := map[string]magnetProvenance{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": {AddonIDs: []string{"remote-bbb222"}, Titles: []string{"[DeadGroup] Example Anime S01E03"}},
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb": {AddonIDs: []string{"remote-aaa111"}, Titles: []string{"[FastMultiGroup] Example Anime S01E03"}},
	}

	ranked := store.RankCandidateMagnets([]string{mDead, mFast}, prov, "por", "por", "work-uuid-1")
	if len(ranked) != 2 || ranked[0] != mFast {
		t.Fatalf("expected FastMultiGroup magnet ranked first, got %v", ranked)
	}

	// Cross-work winning delivery boost: winning addon on work-uuid-1 boosts a new release group on work-uuid-2
	store.RecordWinningDelivery(
		[]string{"remote-winner"},
		"[WinnerSubs] First Anime S01E01",
		"work-uuid-1",
		900,
		"por",
		"por",
		[]string{"por", "jpn"},
		[]string{"por"},
		true,
	)
	mOther := "magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc&dn=%5BUnknownGroup%5D+Second+Anime+S01E01"
	mFromWinningAddon := "magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd&dn=%5BNewGroup%5D+Second+Anime+S01E01"
	crossProv := map[string]magnetProvenance{
		"cccccccccccccccccccccccccccccccccccccccc": {AddonIDs: []string{"remote-unknown"}, Titles: []string{"[UnknownGroup] Second Anime S01E01"}},
		"dddddddddddddddddddddddddddddddddddddddd": {AddonIDs: []string{"remote-winner"}, Titles: []string{"[NewGroup] Second Anime S01E01"}},
	}
	crossRanked := store.RankCandidateMagnetsWithSecondary([]string{mOther, mFromWinningAddon}, crossProv, "por", "jpn", "por", "eng", "work-uuid-2")
	if len(crossRanked) != 2 || crossRanked[0] != mFromWinningAddon {
		t.Fatalf("expected winning addon to rank first on another work, got %v", crossRanked)
	}
}
