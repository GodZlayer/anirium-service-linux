package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type trackBufferKey struct {
	Kind      string
	Variant   string
	StartSlot int
}

type trackBufferEntry struct {
	Generation        uint64
	Kind              string
	Variant           string
	Start             float64
	Duration          float64
	DeliveredDuration float64
	Dir               string
	Bandwidth         int64
	VideoSource       string
	AudioSource       string
	CacheBytes        int64
	LastUsed          time.Time
}

// Only the media actually delivered can satisfy a requested interval.
func trackBufferCoversRequest(entry *trackBufferEntry, start, duration float64) bool {
	if entry == nil || duration <= 0 {
		return false
	}
	requestedEnd := start + duration
	return entry.Start <= start+0.05 && entry.Start+entry.DeliveredDuration >= requestedEnd-0.5
}

// Independent encoded track buffers for video (per quality) and audio (per
// language). Subtitles already have their own independent buffer in
// playbackInputs. Switching quality, audio, or subtitle only prepares the
// missing track instead of resetting all three buffers.
type trackBufferStore struct {
	mu         sync.Mutex
	generation uint64
	entries    map[trackBufferKey]*trackBufferEntry
	totalBytes int64
}

var playbackTrackBuffers = &trackBufferStore{
	entries: map[trackBufferKey]*trackBufferEntry{},
}

func trackBufferSlot(start float64) int {
	if !isFiniteWindowPosition(start) {
		return -1
	}
	return int(math.Floor(start / 4))
}

type trackBufferSnapshot struct {
	generation uint64
	entries    map[trackBufferKey]*trackBufferEntry
	totalBytes int64
}

func detachTrackBufferCacheSnapshot() *trackBufferSnapshot {
	playbackTrackBuffers.mu.Lock()
	snap := &trackBufferSnapshot{
		generation: playbackTrackBuffers.generation,
		entries:    playbackTrackBuffers.entries,
		totalBytes: playbackTrackBuffers.totalBytes,
	}
	playbackTrackBuffers.entries = map[trackBufferKey]*trackBufferEntry{}
	playbackTrackBuffers.totalBytes = 0
	playbackTrackBuffers.mu.Unlock()
	return snap
}

func restoreTrackBufferCacheSnapshot(snap *trackBufferSnapshot) {
	playbackTrackBuffers.mu.Lock()
	old := playbackTrackBuffers.entries
	if snap != nil {
		playbackTrackBuffers.generation = snap.generation
		playbackTrackBuffers.entries = snap.entries
		playbackTrackBuffers.totalBytes = snap.totalBytes
	} else {
		playbackTrackBuffers.entries = map[trackBufferKey]*trackBufferEntry{}
		playbackTrackBuffers.totalBytes = 0
	}
	playbackTrackBuffers.mu.Unlock()
	for _, entry := range old {
		if entry != nil && entry.Dir != "" {
			_ = os.RemoveAll(entry.Dir)
		}
	}
}

func retireTrackBufferCacheSnapshot(snap *trackBufferSnapshot) {
	if snap == nil {
		return
	}
	for _, entry := range snap.entries {
		if entry != nil && entry.Dir != "" {
			_ = os.RemoveAll(entry.Dir)
		}
	}
}

func resetTrackBufferCache(generation uint64) {
	playbackTrackBuffers.mu.Lock()
	old := playbackTrackBuffers.entries
	playbackTrackBuffers.generation = generation
	playbackTrackBuffers.entries = map[trackBufferKey]*trackBufferEntry{}
	playbackTrackBuffers.totalBytes = 0
	playbackTrackBuffers.mu.Unlock()
	for _, entry := range old {
		if entry != nil && entry.Dir != "" {
			_ = os.RemoveAll(entry.Dir)
		}
	}
}

func lookupTrackBuffer(generation uint64, kind, variant string, start float64, sliceRoot ...string) (*trackBufferEntry, bool) {
	slot := trackBufferSlot(start)
	if slot < 0 || variant == "" {
		return nil, false
	}
	key := trackBufferKey{Kind: kind, Variant: variant, StartSlot: slot}
	playbackTrackBuffers.mu.Lock()
	if playbackTrackBuffers.generation != generation {
		playbackTrackBuffers.mu.Unlock()
		return nil, false
	}
	if entry, ok := playbackTrackBuffers.entries[key]; ok && entry != nil && entry.Dir != "" && math.Abs(entry.Start-start) <= 0.05 {
		if _, err := os.Stat(filepath.Join(entry.Dir, "index.m3u8")); err == nil {
			entry.LastUsed = time.Now()
			copyEntry := *entry
			playbackTrackBuffers.mu.Unlock()
			return &copyEntry, true
		}
		delete(playbackTrackBuffers.entries, key)
		playbackTrackBuffers.totalBytes -= entry.CacheBytes
		if playbackTrackBuffers.totalBytes < 0 {
			playbackTrackBuffers.totalBytes = 0
		}
	}
	// If the requested start falls inside an already-buffered larger window for
	// this exact track (e.g. switching audio/quality mid-window and switching
	// back), reuse its remaining segments without re-transcoding.
	var covering *trackBufferEntry
	for _, entry := range playbackTrackBuffers.entries {
		if entry == nil || entry.Kind != kind || entry.Variant != variant || entry.Dir == "" {
			continue
		}
		if entry.Start <= start+0.05 && entry.Start+entry.DeliveredDuration > start+0.5 {
			if covering == nil || entry.Start > covering.Start {
				entry.LastUsed = time.Now()
				copyEntry := *entry
				covering = &copyEntry
			}
		}
	}
	playbackTrackBuffers.mu.Unlock()
	if covering == nil || len(sliceRoot) == 0 || sliceRoot[0] == "" {
		return nil, false
	}
	return sliceTrackBufferEntry(covering, start, sliceRoot[0])
}

func sliceTrackBufferEntry(entry *trackBufferEntry, start float64, sliceRoot string) (*trackBufferEntry, bool) {
	segments, complete, err := readGeneratedHLS(filepath.Join(entry.Dir, "index.m3u8"))
	if err != nil || !complete || len(segments) == 0 {
		return nil, false
	}
	cursor := entry.Start
	var kept []hlsSegment
	sliceStart := start
	for _, seg := range segments {
		dur, parseErr := strconv.ParseFloat(seg.duration, 64)
		if parseErr != nil || dur <= 0 {
			return nil, false
		}
		if cursor >= start-0.05 {
			if len(kept) == 0 {
				sliceStart = cursor
			}
			kept = append(kept, seg)
		}
		cursor += dur
	}
	if len(kept) == 0 {
		return nil, false
	}
	outDir := filepath.Join(sliceRoot, fmt.Sprintf("slice-%s-%d", entry.Kind, trackBufferSlot(start)))
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return nil, false
	}
	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	var delivered float64
	for _, seg := range kept {
		name := filepath.Base(seg.path)
		dst := filepath.Join(outDir, name)
		if err := linkOrCopyFile(seg.path, dst); err != nil {
			_ = os.RemoveAll(outDir)
			return nil, false
		}
		dur, _ := strconv.ParseFloat(seg.duration, 64)
		delivered += dur
		playlist.WriteString("#EXTINF:")
		playlist.WriteString(seg.duration)
		playlist.WriteString(",\n")
		playlist.WriteString(name)
		playlist.WriteString("\n")
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")
	if err := os.WriteFile(filepath.Join(outDir, "index.m3u8"), []byte(playlist.String()), 0600); err != nil {
		_ = os.RemoveAll(outDir)
		return nil, false
	}
	sliced := *entry
	sliced.Start = sliceStart
	sliced.Duration = math.Max(0, entry.Start+entry.Duration-sliceStart)
	sliced.DeliveredDuration = delivered
	sliced.Dir = outDir
	return &sliced, true
}

func linkOrCopyFile(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func storeTrackBuffer(entry trackBufferEntry) bool {
	slot := trackBufferSlot(entry.Start)
	if slot < 0 || entry.Variant == "" || entry.Dir == "" || entry.DeliveredDuration <= 0 {
		return false
	}
	entry.LastUsed = time.Now()
	if entry.CacheBytes <= 0 {
		entry.CacheBytes = directorySizeBytes(entry.Dir)
	}
	key := trackBufferKey{Kind: entry.Kind, Variant: entry.Variant, StartSlot: slot}
	var toRemove []string

	playbackTrackBuffers.mu.Lock()
	if playbackTrackBuffers.generation != entry.Generation {
		playbackTrackBuffers.mu.Unlock()
		return false
	}
	if existing, ok := playbackTrackBuffers.entries[key]; ok && existing != nil {
		playbackTrackBuffers.totalBytes -= existing.CacheBytes
		if existing.Dir != "" && existing.Dir != entry.Dir {
			toRemove = append(toRemove, existing.Dir)
		}
	}
	stored := entry
	playbackTrackBuffers.entries[key] = &stored
	playbackTrackBuffers.totalBytes += stored.CacheBytes
	if playbackTrackBuffers.totalBytes > playbackEncodedCacheBudget {
		toRemove = append(toRemove, evictTrackBuffersLocked(key)...)
	}
	playbackTrackBuffers.mu.Unlock()

	for _, dir := range toRemove {
		_ = os.RemoveAll(dir)
	}
	return true
}

func evictTrackBuffersLocked(keep trackBufferKey) []string {
	type candidate struct {
		key   trackBufferKey
		entry *trackBufferEntry
	}
	var list []candidate
	for k, e := range playbackTrackBuffers.entries {
		if k == keep || e == nil {
			continue
		}
		list = append(list, candidate{key: k, entry: e})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].entry.LastUsed.Before(list[j].entry.LastUsed)
	})
	var removed []string
	for _, item := range list {
		if playbackTrackBuffers.totalBytes <= playbackEncodedCacheBudget {
			break
		}
		delete(playbackTrackBuffers.entries, item.key)
		playbackTrackBuffers.totalBytes -= item.entry.CacheBytes
		if playbackTrackBuffers.totalBytes < 0 {
			playbackTrackBuffers.totalBytes = 0
		}
		if item.entry.Dir != "" {
			removed = append(removed, item.entry.Dir)
		}
	}
	return removed
}

func trackBufferIntervals(generation uint64, kind, variant string) []preparedPlaybackInterval {
	if variant == "" {
		return nil
	}
	playbackTrackBuffers.mu.Lock()
	if playbackTrackBuffers.generation != generation {
		playbackTrackBuffers.mu.Unlock()
		return nil
	}
	var intervals []preparedPlaybackInterval
	for _, entry := range playbackTrackBuffers.entries {
		if entry == nil || entry.Kind != kind || entry.Variant != variant || entry.DeliveredDuration <= 0 {
			continue
		}
		intervals = append(intervals, preparedPlaybackInterval{
			Start: entry.Start,
			End:   entry.Start + entry.DeliveredDuration,
		})
	}
	playbackTrackBuffers.mu.Unlock()
	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].Start == intervals[j].Start {
			return intervals[i].End < intervals[j].End
		}
		return intervals[i].Start < intervals[j].Start
	})
	return intervals
}

func directorySizeBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
