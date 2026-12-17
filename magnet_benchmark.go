package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const magnetBenchmarkTTL = 7 * 24 * time.Hour

type magnetBenchmarkEntry struct {
	TTFMms        int64 `json:"ttfmMs,omitempty"`
	TTFBms        int64 `json:"ttfbMs,omitempty"`
	ReadyReads    int   `json:"readyReads,omitempty"`
	CanceledReads int   `json:"canceledReads,omitempty"`
	AudioTracks   int   `json:"audioTracks,omitempty"`
	SubTracks     int   `json:"subTracks,omitempty"`
	LastSeenUnix  int64 `json:"lastSeenUnix"`
}

type magnetBenchmarkStore struct {
	mu       sync.RWMutex
	path     string
	entries  map[string]*magnetBenchmarkEntry
	now      func() time.Time
	dirty    bool
	lastSave time.Time
}

func newMagnetBenchmarkStore(path string) *magnetBenchmarkStore {
	s := &magnetBenchmarkStore{
		path:    path,
		entries: map[string]*magnetBenchmarkEntry{},
		now:     time.Now,
	}
	s.load()
	return s
}

var globalMagnetBenchmarks = func() *magnetBenchmarkStore {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return newMagnetBenchmarkStore("")
	}
	return newMagnetBenchmarkStore(filepath.Join(dir, "Anirium", "cache", "magnet_benchmarks.json"))
}()

func (s *magnetBenchmarkStore) load() {
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var loaded map[string]*magnetBenchmarkEntry
	if err := json.Unmarshal(data, &loaded); err != nil {
		return
	}
	cutoff := s.now().Add(-magnetBenchmarkTTL).Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	for hash, entry := range loaded {
		if entry != nil && entry.LastSeenUnix >= cutoff {
			s.entries[hash] = entry
		}
	}
}

func (s *magnetBenchmarkStore) saveLocked(force bool) {
	if s.path == "" || (!force && (!s.dirty || s.now().Sub(s.lastSave) < 5*time.Second)) {
		return
	}
	cutoff := s.now().Add(-magnetBenchmarkTTL).Unix()
	snapshot := make(map[string]magnetBenchmarkEntry, len(s.entries))
	for hash, entry := range s.entries {
		if entry != nil && entry.LastSeenUnix >= cutoff {
			snapshot[hash] = *entry
		}
	}
	s.dirty = false
	s.lastSave = s.now()
	data, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	go func(target string, payload []byte) {
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return
		}
		tmp := target + ".tmp"
		if err := os.WriteFile(tmp, payload, 0o600); err != nil {
			return
		}
		_ = os.Rename(tmp, target)
	}(s.path, data)
}

func (s *magnetBenchmarkStore) entryLocked(hash string) *magnetBenchmarkEntry {
	entry, ok := s.entries[hash]
	if !ok {
		entry = &magnetBenchmarkEntry{}
		s.entries[hash] = entry
	}
	entry.LastSeenUnix = s.now().Unix()
	s.dirty = true
	return entry
}

func (s *magnetBenchmarkStore) RecordTTFM(magnetOrHash string, elapsed time.Duration) {
	hash := normalizeBenchmarkKey(magnetOrHash)
	if hash == "" || elapsed < 0 {
		return
	}
	ms := elapsed.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(hash)
	if e.TTFMms == 0 {
		e.TTFMms = ms
	} else {
		e.TTFMms = (e.TTFMms*2 + ms) / 3
	}
	s.saveLocked(false)
}

func (s *magnetBenchmarkStore) RecordRead(magnetOrHash string, elapsed time.Duration, canceled bool) {
	hash := normalizeBenchmarkKey(magnetOrHash)
	if hash == "" || elapsed < 0 {
		return
	}
	ms := elapsed.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(hash)
	if canceled {
		e.CanceledReads++
	} else {
		e.ReadyReads++
		if e.TTFBms == 0 {
			e.TTFBms = ms
		} else {
			e.TTFBms = (e.TTFBms*3 + ms) / 4
		}
	}
	s.saveLocked(false)
}

func (s *magnetBenchmarkStore) RecordTrackRichness(magnetOrHash string, audioTracks, subTracks int) {
	hash := normalizeBenchmarkKey(magnetOrHash)
	if hash == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(hash)
	if audioTracks > e.AudioTracks {
		e.AudioTracks = audioTracks
	}
	if subTracks > e.SubTracks {
		e.SubTracks = subTracks
	}
	s.saveLocked(false)
}

func (s *magnetBenchmarkStore) Score(magnetOrHash string) (float64, bool) {
	hash := normalizeBenchmarkKey(magnetOrHash)
	if hash == "" {
		return 0, false
	}
	s.mu.RLock()
	entry, ok := s.entries[hash]
	if !ok || entry == nil {
		s.mu.RUnlock()
		return 0, false
	}
	copyEntry := *entry
	s.mu.RUnlock()

	if copyEntry.LastSeenUnix < s.now().Add(-magnetBenchmarkTTL).Unix() {
		return 0, false
	}
	if copyEntry.TTFMms == 0 && copyEntry.TTFBms == 0 && copyEntry.ReadyReads == 0 && copyEntry.CanceledReads == 0 {
		return 0, false
	}

	var score float64
	// 1. TTFM (max 30 pts)
	switch {
	case copyEntry.TTFMms == 0:
		score += 15
	case copyEntry.TTFMms <= 500:
		score += 30
	case copyEntry.TTFMms <= 1500:
		score += 22
	case copyEntry.TTFMms <= 3000:
		score += 12
	default:
		score += 4
	}

	// 2. TTFB (max 35 pts)
	switch {
	case copyEntry.TTFBms == 0:
		score += 17.5
	case copyEntry.TTFBms <= 300:
		score += 35
	case copyEntry.TTFBms <= 1000:
		score += 26
	case copyEntry.TTFBms <= 2500:
		score += 14
	default:
		score += 4
	}

	// 3. Stability (max 20 pts)
	totalReads := copyEntry.ReadyReads + copyEntry.CanceledReads
	if totalReads > 0 {
		score += 20.0 * float64(copyEntry.ReadyReads) / float64(totalReads)
	} else {
		score += 10.0
	}

	// 4. Track richness bonus (max 21 pts; multi-audio releases with 5+ tracks score highest)
	if copyEntry.AudioTracks >= 5 {
		score += 14
	} else if copyEntry.AudioTracks >= 2 {
		score += 8
	}
	if copyEntry.SubTracks >= 2 {
		score += 7
	} else if copyEntry.SubTracks == 1 {
		score += 3
	}

	return score, true
}

// RankMagnets reorders magnets using observed benchmark scores without ever
// discarding any magnet: fast proven magnets first, unmeasured in original
// priority order, and slow/failing magnets last.
func (s *magnetBenchmarkStore) RankMagnets(magnets []string) []string {
	if len(magnets) <= 1 {
		return append([]string(nil), magnets...)
	}
	type rankedItem struct {
		magnet string
		tier   int
		score  float64
		orig   int
	}
	items := make([]rankedItem, len(magnets))
	for i, m := range magnets {
		score, measured := s.Score(m)
		tier := 1
		if measured {
			if score >= 55 {
				tier = 0
			} else {
				tier = 2
			}
		}
		items[i] = rankedItem{magnet: m, tier: tier, score: score, orig: i}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].tier != items[j].tier {
			return items[i].tier < items[j].tier
		}
		if items[i].tier != 1 && items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].orig < items[j].orig
	})
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.magnet
	}
	return out
}

func normalizeBenchmarkKey(magnetOrHash string) string {
	if hash, ok := normalizedMagnetHash(magnetOrHash); ok {
		return hash
	}
	if len(magnetOrHash) == 40 {
		out := make([]byte, 40)
		for i := 0; i < 40; i++ {
			c := magnetOrHash[i]
			switch {
			case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
				out[i] = c
			case c >= 'A' && c <= 'F':
				out[i] = c + ('a' - 'A')
			default:
				return ""
			}
		}
		return string(out)
	}
	return ""
}
