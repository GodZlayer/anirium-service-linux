package main

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestMagnetBenchmarkScoringAndRankingPreservesAllMagnets(t *testing.T) {
	store := newMagnetBenchmarkStore("")
	fast := "magnet:?xt=urn:btih:1111111111111111111111111111111111111111&dn=FastDual"
	unmeasured := "magnet:?xt=urn:btih:2222222222222222222222222222222222222222&dn=Unknown"
	slow := "magnet:?xt=urn:btih:3333333333333333333333333333333333333333&dn=SlowCanceled"

	store.RecordTTFM(fast, 300*time.Millisecond)
	store.RecordRead(fast, 200*time.Millisecond, false)
	store.RecordTrackRichness(fast, 2, 4)

	store.RecordTTFM(slow, 5000*time.Millisecond)
	store.RecordRead(slow, 6000*time.Millisecond, true)
	store.RecordRead(slow, 7000*time.Millisecond, true)

	fastScore, okFast := store.Score(fast)
	slowScore, okSlow := store.Score(slow)
	if !okFast || !okSlow || fastScore <= slowScore {
		t.Fatalf("expected fast score > slow score, got fast=%.1f slow=%.1f", fastScore, slowScore)
	}

	got := store.RankMagnets([]string{slow, unmeasured, fast})
	want := []string{fast, unmeasured, slow}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected ranking:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestMagnetBenchmarkPersistenceAndTTL(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "benchmarks.json")
	now := time.Now()
	store := newMagnetBenchmarkStore(tmp)
	store.now = func() time.Time { return now }

	m := "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&dn=Persisted"
	store.RecordTTFM(m, 400*time.Millisecond)
	store.mu.Lock()
	store.saveLocked(true)
	store.mu.Unlock()

	// Wait briefly for async atomic write
	time.Sleep(100 * time.Millisecond)

	reloaded := newMagnetBenchmarkStore(tmp)
	reloaded.now = func() time.Time { return now }
	if _, ok := reloaded.Score(m); !ok {
		t.Fatal("expected persisted benchmark entry to reload")
	}

	reloaded.now = func() time.Time { return now.Add(magnetBenchmarkTTL + time.Hour) }
	if _, ok := reloaded.Score(m); ok {
		t.Fatal("expected expired benchmark entry to be ignored")
	}
}
