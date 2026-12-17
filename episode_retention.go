package main

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const retentionSubsequentThreshold = 3

type persistedSubtitleBlock struct {
	TrackID        string  `json:"trackId"`
	Language       string  `json:"language"`
	Title          string  `json:"title,omitempty"`
	Kind           string  `json:"kind,omitempty"`
	SourceHash     string  `json:"sourceHash,omitempty"`
	StreamIndex    int     `json:"streamIndex,omitempty"`
	HasStreamIndex bool    `json:"hasStreamIndex,omitempty"`
	FilePath       string  `json:"filePath,omitempty"`
	ExternalURL    string  `json:"externalUrl,omitempty"`
	Start          float64 `json:"start"`
	End            float64 `json:"end"`
	Complete       bool    `json:"complete,omitempty"`
	VTT            string  `json:"vtt"`
}

type episodeRetentionEntry struct {
	EpisodeKey        string    `json:"episodeKey"`
	InfoHashes        []string  `json:"infoHashes,omitempty"`
	Completed         bool      `json:"completed"`
	CompletedAt       time.Time `json:"completedAt,omitempty"`
	SubsequentWatches []string  `json:"subsequentWatches,omitempty"`
	LastAccessedAt    time.Time `json:"lastAccessedAt"`
}

type episodeRetentionStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]*episodeRetentionEntry
}

var globalEpisodeRetention = newEpisodeRetentionStore("")

func newEpisodeRetentionStore(cacheDir string) *episodeRetentionStore {
	s := &episodeRetentionStore{
		entries: map[string]*episodeRetentionEntry{},
	}
	if strings.TrimSpace(cacheDir) != "" {
		s.path = filepath.Join(cacheDir, "episodes-retention.json")
		s.loadLocked()
	}
	return s
}

func (s *episodeRetentionStore) initDir(cacheDir string) {
	if strings.TrimSpace(cacheDir) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = filepath.Join(cacheDir, "episodes-retention.json")
	s.entries = map[string]*episodeRetentionEntry{}
	s.loadLocked()
}

func (s *episodeRetentionStore) loadLocked() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var list []*episodeRetentionEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for _, entry := range list {
		if entry != nil && entry.EpisodeKey != "" {
			s.entries[entry.EpisodeKey] = entry
		}
	}
}

func (s *episodeRetentionStore) saveLocked() {
	if s.path == "" {
		return
	}
	list := make([]*episodeRetentionEntry, 0, len(s.entries))
	for _, entry := range s.entries {
		list = append(list, entry)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.path, data, 0o600)
}

func appendUniqueString(slice []string, value string) []string {
	if value == "" {
		return slice
	}
	for _, item := range slice {
		if item == value {
			return slice
		}
	}
	return append(slice, value)
}

// recordAccess registers an active episode + torrent infoHash and returns any
// infoHashes that belong exclusively to completed episodes now eligible for
// eviction (watched completely + at least 2 different subsequent episodes).
func (s *episodeRetentionStore) recordAccess(episodeKey, infoHash string) []string {
	episodeKey = strings.TrimSpace(episodeKey)
	infoHash = strings.ToLower(strings.TrimSpace(infoHash))
	if episodeKey == "" {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	entry, ok := s.entries[episodeKey]
	if !ok {
		entry = &episodeRetentionEntry{EpisodeKey: episodeKey}
		s.entries[episodeKey] = entry
	}
	entry.LastAccessedAt = now
	if infoHash != "" {
		entry.InfoHashes = appendUniqueString(entry.InfoHashes, infoHash)
	}

	// Increment subsequent watch counter for every OTHER completed episode.
	evictKeys := []string{}
	for key, other := range s.entries {
		if key == episodeKey || !other.Completed {
			continue
		}
		other.SubsequentWatches = appendUniqueString(other.SubsequentWatches, episodeKey)
		if len(other.SubsequentWatches) >= retentionSubsequentThreshold {
			evictKeys = append(evictKeys, key)
		}
	}

	// Enforce strict 3-episode LRU: when a 4th episode is accessed, evict the oldest.
	for len(s.entries)-len(evictKeys) > retentionSubsequentThreshold {
		var oldestKey string
		var oldestTime time.Time
		evictSet := map[string]bool{}
		for _, k := range evictKeys {
			evictSet[k] = true
		}
		for key, other := range s.entries {
			if key == episodeKey || evictSet[key] {
				continue
			}
			if oldestKey == "" || other.LastAccessedAt.Before(oldestTime) {
				oldestKey = key
				oldestTime = other.LastAccessedAt
			}
		}
		if oldestKey == "" {
			break
		}
		evictKeys = append(evictKeys, oldestKey)
	}

	if len(evictKeys) == 0 {
		s.saveLocked()
		return nil
	}

	evictedHashes := []string{}
	for _, key := range evictKeys {
		evictedHashes = append(evictedHashes, s.entries[key].InfoHashes...)
		delete(s.entries, key)
		s.removeEpisodeCacheDirLocked(key)
	}

	// Keep any hash still referenced by a retained episode.
	retained := map[string]bool{}
	for _, other := range s.entries {
		for _, h := range other.InfoHashes {
			retained[h] = true
		}
	}

	dropHashes := []string{}
	seen := map[string]bool{}
	for _, h := range evictedHashes {
		if h == "" || retained[h] || seen[h] {
			continue
		}
		seen[h] = true
		dropHashes = append(dropHashes, h)
	}

	s.saveLocked()
	return dropHashes
}

func (s *episodeRetentionStore) markCompleted(episodeKey string) {
	episodeKey = strings.TrimSpace(episodeKey)
	if episodeKey == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	entry, ok := s.entries[episodeKey]
	if !ok {
		entry = &episodeRetentionEntry{EpisodeKey: episodeKey}
		s.entries[episodeKey] = entry
	}
	if !entry.Completed {
		entry.Completed = true
		entry.CompletedAt = now
	}
	entry.LastAccessedAt = now
	s.saveLocked()
}

func dropRetainedHashes(hashes []string) {
	if len(hashes) == 0 {
		return
	}
	swarmMu.RLock()
	client := torrentClient
	swarmMu.RUnlock()
	if client == nil {
		return
	}
	want := map[string]bool{}
	for _, h := range hashes {
		want[strings.ToLower(strings.TrimSpace(h))] = true
	}
	for _, tor := range client.Torrents() {
		if want[strings.ToLower(tor.InfoHash().HexString())] {
			tor.Drop()
		}
	}
}

func episodeRetentionKeyFor(identity catalogPlaybackIdentity, season, episode int) string {
	if id := strings.TrimSpace(identity.EpisodeID); id != "" {
		return "ep:" + strings.ToLower(id)
	}
	if wid := strings.TrimSpace(identity.WorkID); wid != "" {
		if season <= 0 {
			season = 1
		}
		if episode <= 0 {
			episode = 1
		}
		return fmt.Sprintf("work:%s:s%de%d", strings.ToLower(wid), season, episode)
	}
	return ""
}

func resolveEpisodeCacheKey(input PlaybackPrepareRequest) string {
	season := input.Season
	if season <= 0 {
		season = 1
	}
	episode := input.Episode
	if episode <= 0 {
		episode = 1
	}
	if key := episodeRetentionKeyFor(input.CatalogIdentity, season, episode); key != "" {
		return key
	}
	if id := strings.TrimSpace(input.EpisodeID); id != "" {
		return "ep:" + strings.ToLower(id)
	}
	if wid := strings.TrimSpace(input.WorkID); wid != "" {
		return fmt.Sprintf("work:%s:s%de%d", strings.ToLower(wid), season, episode)
	}
	if input.MALID > 0 {
		return fmt.Sprintf("mal:%d:s%de%d", input.MALID, season, episode)
	}
	for _, candidate := range []string{input.Title, input.TitleRomaji, input.TitleEnglish} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return fmt.Sprintf("title:%s:s%de%d", slugifyFolderSegment(trimmed, 40), season, episode)
		}
	}
	return ""
}

// Cache entries are valid only for the account and authorized provider
// configuration that produced them. Legacy entries lack that binding.
func scopedEpisodeCacheKey(episodeKey, accountID string, authorizedIDs []string, servers []ProviderServer) string {
	if episodeKey == "" || strings.HasPrefix(episodeKey, "title:") || strings.TrimSpace(accountID) == "" {
		return ""
	}
	allowed := append([]string(nil), authorizedIDs...)
	sort.Strings(allowed)
	configured := make([]string, 0, len(servers))
	for _, server := range servers {
		if !server.Enabled || !containsString(allowed, server.ID) {
			continue
		}
		encoded, err := json.Marshal(server)
		if err == nil {
			configured = append(configured, string(encoded))
		}
	}
	sort.Strings(configured)
	scope, _ := json.Marshal(struct {
		Account string
		IDs     []string
		Servers []string
	}{accountID, allowed, configured})
	digest := sha256.Sum256(scope)
	return fmt.Sprintf("scope:%x:%s", digest[:16], episodeKey)
}

func currentEpisodeRetentionKey() string {
	swarmMu.RLock()
	epKey := currentEpisodeKey
	swarmMu.RUnlock()
	// An empty scoped key deliberately disables history, for example when
	// episode numbering conflicts. Never fall back to a legacy unscoped key.
	return epKey
}

func (s *episodeRetentionStore) episodeCacheDirLocked(episodeKey string) string {
	if s.path == "" || strings.TrimSpace(episodeKey) == "" {
		return ""
	}
	sum := sha1.Sum([]byte(strings.TrimSpace(episodeKey)))
	return filepath.Join(filepath.Dir(s.path), "episode-cache", hex.EncodeToString(sum[:12]))
}

func (s *episodeRetentionStore) removeEpisodeCacheDirLocked(episodeKey string) {
	dir := s.episodeCacheDirLocked(episodeKey)
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

type persistedEpisodeMeta struct {
	EpisodeKey string   `json:"episodeKey"`
	Magnets    []string `json:"magnets"`
}

func (s *episodeRetentionStore) saveEpisodeMagnets(episodeKey string, magnets []string) {
	episodeKey = strings.TrimSpace(episodeKey)
	if episodeKey == "" || len(magnets) == 0 {
		return
	}
	s.mu.Lock()
	dir := s.episodeCacheDirLocked(episodeKey)
	s.mu.Unlock()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	if raw, err := json.Marshal(persistedEpisodeMeta{EpisodeKey: episodeKey, Magnets: magnets}); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "meta.json"), raw, 0o600)
	}
}

func (s *episodeRetentionStore) loadEpisodeMagnets(episodeKey string) []string {
	episodeKey = strings.TrimSpace(episodeKey)
	if episodeKey == "" {
		return nil
	}
	s.mu.Lock()
	dir := s.episodeCacheDirLocked(episodeKey)
	s.mu.Unlock()
	if dir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil
	}
	var meta persistedEpisodeMeta
	if json.Unmarshal(raw, &meta) != nil || len(meta.Magnets) == 0 {
		return nil
	}
	return meta.Magnets
}

func (s *episodeRetentionStore) saveEpisodeSubtitle(episodeKey string, block persistedSubtitleBlock) {
	episodeKey = strings.TrimSpace(episodeKey)
	if episodeKey == "" || strings.TrimSpace(block.VTT) == "" || strings.TrimSpace(block.TrackID) == "" {
		return
	}
	s.mu.Lock()
	dir := s.episodeCacheDirLocked(episodeKey)
	s.mu.Unlock()
	if dir == "" {
		return
	}
	subsDir := filepath.Join(dir, "subs")
	if err := os.MkdirAll(subsDir, 0o700); err != nil {
		return
	}
	keySum := sha1.Sum([]byte(fmt.Sprintf("%s|%.0f|%.0f|%t", stableSubtitleIdentityKey(block), block.Start, block.End, block.Complete)))
	filePath := filepath.Join(subsDir, hex.EncodeToString(keySum[:12])+".json")
	if raw, err := json.Marshal(block); err == nil {
		_ = os.WriteFile(filePath, raw, 0o600)
	}
}

