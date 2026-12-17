package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// workSessionAffinity captures the winning release signals (release group,
// quality/codec/audio/sub tags, addon, and user track choices) observed for a
// work during the current service session so subsequent episodes of the same
// work prioritize matching releases in search results.
type workSessionAffinity struct {
	WorkKey           string
	ReleaseGroup      string
	Quality           string
	AudioLang         string
	SubLang           string
	HasEmbeddedSub    bool
	AddonIDs          []string
	Tags              []string
	UpdatedAt         time.Time
}

type sessionAffinityStore struct {
	mu          sync.RWMutex
	entries     map[string]*workSessionAffinity
	maxSize     int
	ttl         time.Duration
	persistPath string
}

const (
	maxSessionAffinityWorks = 512
	sessionAffinityTTL      = 90 * 24 * time.Hour
)

func defaultTier0AffinityPath() string {
	if testing.Testing() || os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return ""
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		return filepath.Join(filepath.Dir(exe), "anirium-tier0.json")
	}
	return "anirium-tier0.json"
}

var globalSessionAffinity = func() *sessionAffinityStore {
	store := newSessionAffinityStore(maxSessionAffinityWorks, sessionAffinityTTL)
	store.persistPath = defaultTier0AffinityPath()
	store.loadFromDisk()
	return store
}()

func (s *sessionAffinityStore) loadFromDisk() {
	if s.persistPath == "" {
		return
	}
	data, err := os.ReadFile(s.persistPath)
	if err != nil {
		return
	}
	var persisted map[string]*workSessionAffinity
	if err := json.Unmarshal(data, &persisted); err != nil || len(persisted) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range persisted {
		if v != nil && k != "" {
			s.entries[k] = v
		}
	}
	s.pruneLocked()
}

func (s *sessionAffinityStore) saveToDiskLocked() {
	if s.persistPath == "" {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	writeAtomic := func(target string) error {
		tmp := target + ".tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	}
	_ = writeAtomic(s.persistPath)
}

func newSessionAffinityStore(maxSize int, ttl time.Duration) *sessionAffinityStore {
	if maxSize <= 0 {
		maxSize = maxSessionAffinityWorks
	}
	if ttl <= 0 {
		ttl = sessionAffinityTTL
	}
	return &sessionAffinityStore{
		entries: make(map[string]*workSessionAffinity),
		maxSize: maxSize,
		ttl:     ttl,
	}
}

var (
	affinityBracketGroupRe = regexp.MustCompile(`^\s*\[([^\[\]]{2,40})\]`)
	affinityDashGroupRe    = regexp.MustCompile(`-([A-Za-z0-9][A-Za-z0-9._]{1,24})(?:\.[A-Za-z0-9]{2,4})?$`)
)

var affinityKnownTags = []string{
	"2160p", "4k", "1080p", "720p", "480p",
	"hevc", "x265", "h265", "x264", "h264", "av1",
	"10bit", "10-bit",
	"dual-audio", "dual audio", "multi-audio", "multi audio", "multi-subs", "multisub",
	"pt-br", "ptbr", "dublado", "legendado",
	"web-dl", "webrip", "bluray", "bdrip",
}

func normalizeAffinityWorkKey(workKey, fallbackTitle string) string {
	key := strings.TrimSpace(strings.ToLower(workKey))
	if key != "" {
		return key
	}
	return strings.TrimSpace(strings.ToLower(fallbackTitle))
}

func extractReleaseGroup(title string) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return ""
	}
	if m := affinityBracketGroupRe.FindStringSubmatch(trimmed); len(m) == 2 {
		group := strings.TrimSpace(strings.ToLower(m[1]))
		if group != "" && !isGenericBracketToken(group) {
			return group
		}
	}
	if m := affinityDashGroupRe.FindStringSubmatch(trimmed); len(m) == 2 {
		group := strings.TrimSpace(strings.ToLower(m[1]))
		if group != "" && !isGenericBracketToken(group) {
			return group
		}
	}
	return ""
}

func isGenericBracketToken(token string) bool {
	switch token {
	case "1080p", "720p", "480p", "2160p", "4k", "hevc", "x265", "x264", "10bit", "multi", "dual", "web-dl", "bluray", "bdrip":
		return true
	}
	return false
}

func extractReleaseTags(title string) []string {
	lower := strings.ToLower(title)
	if lower == "" {
		return nil
	}
	seen := make(map[string]bool)
	var tags []string
	for _, tag := range affinityKnownTags {
		if strings.Contains(lower, tag) {
			norm := normalizeAffinityTag(tag)
			if !seen[norm] {
				seen[norm] = true
				tags = append(tags, norm)
			}
		}
	}
	return tags
}

func normalizeAffinityTag(tag string) string {
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "4k", "2160p":
		return "2160p"
	case "x265", "h265", "hevc":
		return "hevc"
	case "x264", "h264":
		return "h264"
	case "10-bit", "10bit":
		return "10bit"
	case "dual audio", "dual-audio":
		return "dual-audio"
	case "multi audio", "multi-audio":
		return "multi-audio"
	case "ptbr", "pt-br":
		return "pt-br"
	default:
		return strings.ToLower(strings.TrimSpace(tag))
	}
}

func (s *sessionAffinityStore) RecordWinningRelease(workKey, fallbackTitle, releaseTitle, quality, audioLang, subLang string, hasEmbeddedSub bool, addonIDs []string) {
	key := normalizeAffinityWorkKey(workKey, fallbackTitle)
	if key == "" {
		return
	}
	group := extractReleaseGroup(releaseTitle)
	tags := extractReleaseTags(releaseTitle)
	normQuality := normalizeAffinityTag(quality)
	normAudio := canonicalLanguage(audioLang)
	normSub := canonicalLanguage(subLang)

	s.mu.Lock()
	defer s.mu.Unlock()
	existing := s.entries[key]
	if existing == nil {
		existing = &workSessionAffinity{WorkKey: key}
		s.entries[key] = existing
	}
	if group != "" {
		existing.ReleaseGroup = group
	}
	if normQuality != "" {
		existing.Quality = normQuality
	}
	if normAudio != "" {
		existing.AudioLang = normAudio
	}
	if normSub != "" {
		existing.SubLang = normSub
	}
	existing.HasEmbeddedSub = hasEmbeddedSub
	if len(addonIDs) > 0 {
		existing.AddonIDs = append([]string(nil), addonIDs...)
	}
	if len(tags) > 0 {
		existing.Tags = tags
	}
	existing.UpdatedAt = time.Now()
	s.pruneLocked()
	s.saveToDiskLocked()
}

// permanentMagnetStore persists the exact winning magnet(s) per episode in
// anirium-magnets.json next to anirium-service.exe forever (zero eviction),
// so revisiting any episode after the 3-episode HLS cache is evicted starts fast.
type permanentMagnetStore struct {
	mu          sync.RWMutex
	entries     map[string][]string
	persistPath string
}

var globalPermanentMagnets = func() *permanentMagnetStore {
	s := &permanentMagnetStore{entries: map[string][]string{}}
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			s.persistPath = filepath.Join(filepath.Dir(exe), "anirium-magnets.json")
		} else {
			s.persistPath = "anirium-magnets.json"
		}
		s.load()
	}
	return s
}()

func (s *permanentMagnetStore) load() {
	if s.persistPath == "" {
		return
	}
	data, err := os.ReadFile(s.persistPath)
	if err != nil {
		return
	}
	var m map[string][]string
	if json.Unmarshal(data, &m) == nil && len(m) > 0 {
		s.mu.Lock()
		s.entries = m
		s.mu.Unlock()
	}
}

func (s *permanentMagnetStore) Record(epKey, magnet string) {
	epKey = strings.TrimSpace(epKey)
	magnet = strings.TrimSpace(magnet)
	if epKey == "" || magnet == "" || !strings.HasPrefix(strings.ToLower(magnet), "magnet:?") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.entries[epKey]
	next := make([]string, 0, 4)
	next = append(next, magnet)
	for _, existing := range list {
		if existing != magnet && len(next) < 4 {
			next = append(next, existing)
		}
	}
	s.entries[epKey] = next
	if s.persistPath == "" {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	writeAtomic := func(target string) error {
		tmp := target + ".tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, target)
	}
	_ = writeAtomic(s.persistPath)
}

func (s *permanentMagnetStore) Get(epKey string) []string {
	epKey = strings.TrimSpace(epKey)
	if epKey == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.entries[epKey]...)
}

func (s *sessionAffinityStore) Get(workKey, fallbackTitle string) (workSessionAffinity, bool) {
	key := normalizeAffinityWorkKey(workKey, fallbackTitle)
	if key == "" {
		return workSessionAffinity{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry := s.entries[key]
	if entry == nil || time.Since(entry.UpdatedAt) > s.ttl {
		return workSessionAffinity{}, false
	}
	cp := *entry
	cp.AddonIDs = append([]string(nil), entry.AddonIDs...)
	cp.Tags = append([]string(nil), entry.Tags...)
	return cp, true
}

func (s *sessionAffinityStore) pruneLocked() {
	now := time.Now()
	for k, v := range s.entries {
		if v == nil || now.Sub(v.UpdatedAt) > s.ttl {
			delete(s.entries, k)
		}
	}
	for len(s.entries) > s.maxSize {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range s.entries {
			if oldestKey == "" || v.UpdatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.UpdatedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.entries, oldestKey)
	}
}

// RankMagnetsForWork applies a stable priority boost to candidates matching the
// session's winning release group, quality, tags, and addon for the same work.
// Non-matching candidates are preserved as fallbacks in their original order.
func (s *sessionAffinityStore) RankMagnetsForWork(workKey, fallbackTitle string, magnets []string, provMap map[string]magnetProvenance) []string {
	if len(magnets) <= 1 {
		return append([]string(nil), magnets...)
	}
	affinity, ok := s.Get(workKey, fallbackTitle)
	if !ok {
		return append([]string(nil), magnets...)
	}
	type scoredMagnet struct {
		magnet string
		score  float64
		orig   int
	}
	items := make([]scoredMagnet, len(magnets))
	anyMatch := false
	for i, m := range magnets {
		hash, _ := normalizedMagnetHash(m)
		prov := provMap[hash]
		sc := scoreMagnetAgainstAffinity(m, prov, affinity)
		if sc > 0 {
			anyMatch = true
		}
		items[i] = scoredMagnet{magnet: m, score: sc, orig: i}
	}
	if !anyMatch {
		return append([]string(nil), magnets...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].orig < items[j].orig
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.magnet
	}
	return out
}

func scoreMagnetAgainstAffinity(magnet string, prov magnetProvenance, affinity workSessionAffinity) float64 {
	title := magnetTitleForPattern(magnet, prov)
	if title == "" {
		title = magnetDisplayLower(magnet)
	}
	lower := strings.ToLower(title)
	var score float64

	// Strongest signal: same release group / tag (e.g. [SubsPlease], [Erai-raws]).
	if affinity.ReleaseGroup != "" {
		candGroup := extractReleaseGroup(title)
		if candGroup != "" && candGroup == affinity.ReleaseGroup {
			score += 100
		} else if strings.Contains(lower, "["+affinity.ReleaseGroup+"]") || strings.Contains(lower, "-"+affinity.ReleaseGroup) {
			score += 80
		}
	}

	// Quality match (e.g. 1080p, 720p).
	if affinity.Quality != "" && strings.Contains(lower, affinity.Quality) {
		score += 25
	}

	// Audio language hints.
	if affinity.AudioLang == "por" && isMultiOrPorMagnet(magnet) {
		score += 25
	} else if affinity.AudioLang == "eng" && isDualAudioMagnet(magnet) {
		score += 15
	}

	// Shared release tags (hevc, 10bit, dual-audio, multi-subs, web-dl, etc.).
	if len(affinity.Tags) > 0 {
		candTags := extractReleaseTags(title)
		candSet := make(map[string]bool, len(candTags))
		for _, t := range candTags {
			candSet[t] = true
		}
		tagMatches := 0
		for _, t := range affinity.Tags {
			if candSet[t] {
				tagMatches++
			}
		}
		if tagMatches > 0 {
			bonus := float64(tagMatches) * 8
			if bonus > 32 {
				bonus = 32
			}
			score += bonus
		}
	}

	// Same winning addon provenance.
	if len(affinity.AddonIDs) > 0 && len(prov.AddonIDs) > 0 {
		for _, want := range affinity.AddonIDs {
			for _, got := range prov.AddonIDs {
				if want != "" && want == got {
					score += 12
					goto addonDone
				}
			}
		}
	addonDone:
	}

	return score
}
