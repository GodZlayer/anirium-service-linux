package main

import (
	"context"
	"fmt"
	"github.com/anacrolix/torrent"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type mediaSource struct {
	Magnet, FilePath  string
	DirectURL         string
	AudioHint         string
	FileBytes         int64 // Actual selected episode file, never provider-reported torrent size.
	ExplicitSelection bool
	RetainedSeason    int
	RetainedEpisode   int
}

type episodeCacheContextKey struct{}

var mediaSourceMu sync.RWMutex
var mediaSources = map[string]mediaSource{}
var sourceAudioHints = map[string]string{}

func registerSourceAudioHints(hints map[string]string) {
	if len(hints) == 0 {
		return
	}
	mediaSourceMu.Lock()
	for k, v := range hints {
		if k != "" && v != "" {
			sourceAudioHints[k] = v
		}
	}
	mediaSourceMu.Unlock()
}

func lookupSourceAudioHint(key string) string {
	mediaSourceMu.RLock()
	hint := sourceAudioHints[key]
	mediaSourceMu.RUnlock()
	return hint
}

func resolveMediaSource(id string) mediaSource {
	mediaSourceMu.RLock()
	source, exists := mediaSources[id]
	mediaSourceMu.RUnlock()
	if !exists {
		if isDirectHTTPSMediaURL(id) {
			return mediaSource{Magnet: id, DirectURL: id, AudioHint: lookupSourceAudioHint(id), ExplicitSelection: true}
		}
		return mediaSource{Magnet: id, AudioHint: lookupSourceAudioHint(id)}
	}
	return source
}

func selectSourceVideo(ctx context.Context, files []*torrent.File, id string) (*torrent.File, error) {
	source := resolveMediaSource(id)
	if source.FilePath == "" {
		return selectTorrentVideo(ctx, files)
	}
	eligible := matchingTorrentVideos(ctx, files)
	if source.ExplicitSelection {
		wanted, _ := ctx.Value(episodeContextKey{}).(episodeContext)
		if source.RetainedSeason > 0 && source.RetainedEpisode == wanted.Episode && wanted.MappedSeason == 0 {
			wanted.MappedSeason = source.RetainedSeason
			wanted.MappedEpisode = source.RetainedEpisode
		}
		eligible = nil
		for _, file := range files {
			if !episodePathContradicts(file.DisplayPath(), wanted) {
				eligible = append(eligible, file)
			}
		}
	}
	for _, file := range eligible {
		if file.DisplayPath() == source.FilePath {
			return file, nil
		}
	}
	return nil, fmt.Errorf("selected source file not eligible for episode")
}

// Caller holds mediaSourceMu. Reuses the existing ID if the same torrent file
// was already registered in this generation (e.g., during fast discovery).
func registerMediaSourceLocked(generation uint64, source mediaSource) string {
	prefix := fmt.Sprintf("media-%d-", generation)
	count := 0
	for id, existing := range mediaSources {
		if strings.HasPrefix(id, prefix) {
			count++
			if existing.DirectURL == source.DirectURL && existing.Magnet == source.Magnet && existing.FilePath == source.FilePath {
				if source.RetainedSeason > 0 && source.RetainedEpisode > 0 {
					existing.ExplicitSelection = true
					existing.RetainedSeason = source.RetainedSeason
					existing.RetainedEpisode = source.RetainedEpisode
					mediaSources[id] = existing
				}
				return id
			}
		}
	}
	id := fmt.Sprintf("media-%d-%d", generation, count)
	mediaSources[id] = source
	return id
}

func expandMediaSources(ctx context.Context, magnets []string, generation uint64, onSource ...func(string)) []string {
	perTorrent := make([][]mediaSource, len(magnets))
	var mu sync.Mutex
	var torrentMagnets []string
	for index, raw := range magnets {
		if isDirectHTTPSMediaURL(raw) {
			src := mediaSource{
				Magnet:            raw,
				DirectURL:         raw,
				AudioHint:         lookupSourceAudioHint(raw),
				ExplicitSelection: true,
			}
			perTorrent[index] = []mediaSource{src}
			if len(onSource) > 0 && onSource[0] != nil && ctx.Err() == nil {
				var newID string
				prefix := fmt.Sprintf("media-%d-", generation)
				swarmMu.Lock()
				if generation == playbackGeneration && playbackContext.Err() == nil {
					mediaSourceMu.Lock()
					newID = registerMediaSourceLocked(generation, src)
					filtered := make([]string, 0, len(activeLinks)+1)
					for _, link := range activeLinks {
						if strings.HasPrefix(link, prefix) {
							filtered = append(filtered, link)
						}
					}
					if !containsString(filtered, newID) {
						filtered = append(filtered, newID)
					}
					activeLinks = filtered
					mediaSourceMu.Unlock()
				}
				swarmMu.Unlock()
				if newID != "" {
					onSource[0](newID)
				}
			}
			continue
		}
		torrentMagnets = append(torrentMagnets, raw)
	}
	var client *torrent.Client
	if len(torrentMagnets) > 0 && waitTorrentClientReady(ctx) {
		swarmMu.RLock()
		client = torrentClient
		swarmMu.RUnlock()
	}
	if client != nil {
		probeSources(ctx, torrentMagnets, func(magnet string) {
			t, err := addPlaybackTorrent(ctx, client, magnet)
			if err != nil {
				return
			}
			select {
			case <-t.GotInfo():
			case <-ctx.Done():
				return
			case <-time.After(25 * time.Second):
				return
			}
			matches := matchingTorrentVideos(ctx, t.Files())
			explicit := false
			if uri, parseErr := url.Parse(magnet); parseErr == nil && uri.Query().Has("so") {
				explicit = true
				matches = nil
				index, indexErr := strconv.Atoi(uri.Query().Get("so"))
				if indexErr == nil && index >= 0 && index < len(t.Files()) {
					file := t.Files()[index]
					lower := strings.ToLower(file.DisplayPath())
					wanted, _ := ctx.Value(episodeContextKey{}).(episodeContext)
					if (strings.HasSuffix(lower, ".mkv") || strings.HasSuffix(lower, ".mp4") || strings.HasSuffix(lower, ".webm") || strings.HasSuffix(lower, ".avi")) && !episodePathContradicts(file.DisplayPath(), wanted) {
						matches = []*torrent.File{file}
					}
				}
			}
			if !explicit && len(matches) == 1 && ctx.Err() == nil {
				if episodeKey, ok := ctx.Value(episodeCacheContextKey{}).(string); ok && episodeKey != "" {
					paths := make([]string, len(t.Files()))
					for index, file := range t.Files() {
						paths[index] = file.DisplayPath()
					}
					wanted, _ := ctx.Value(episodeContextKey{}).(episodeContext)
					globalEpisodeStorage.recordVerifiedBatch(episodeKey, magnet, paths, wanted)
				}
			}
			audioHint := lookupSourceAudioHint(magnet)
			mu.Lock()
			var matched []mediaSource
			for index, value := range magnets {
				if value == magnet {
					for _, file := range matches {
						src := mediaSource{Magnet: magnet, FilePath: file.DisplayPath(), FileBytes: file.Length(), AudioHint: audioHint, ExplicitSelection: explicit}
						perTorrent[index] = append(perTorrent[index], src)
						matched = append(matched, src)
					}
					break
				}
			}
			mu.Unlock()
			if len(onSource) > 0 && onSource[0] != nil && len(matched) > 0 {
				var newIDs []string
				prefix := fmt.Sprintf("media-%d-", generation)
				swarmMu.Lock()
				if generation == playbackGeneration && playbackContext.Err() == nil {
					mediaSourceMu.Lock()
					for _, src := range matched {
						id := registerMediaSourceLocked(generation, src)
						newIDs = append(newIDs, id)
						filtered := make([]string, 0, len(activeLinks)+1)
						for _, link := range activeLinks {
							if strings.HasPrefix(link, prefix) {
								filtered = append(filtered, link)
							}
						}
						if !containsString(filtered, id) {
							filtered = append(filtered, id)
						}
						activeLinks = filtered
					}
					mediaSourceMu.Unlock()
				}
				swarmMu.Unlock()
				for _, id := range newIDs {
					if ctx.Err() != nil {
						break
					}
					onSource[0](id)
				}
			}
		})
	}
	swarmMu.Lock()
	defer swarmMu.Unlock()
	if (ctx.Err() != nil && ctx.Err() != context.DeadlineExceeded) || generation != playbackGeneration || playbackContext.Err() != nil {
		return nil
	}
	mediaSourceMu.Lock()
	defer mediaSourceMu.Unlock()
	prefix := fmt.Sprintf("media-%d-", generation)
	ids := []string{}
	for _, sources := range perTorrent {
		for _, source := range sources {
			id := registerMediaSourceLocked(generation, source)
			if !containsString(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	for _, existing := range activeLinks {
		if strings.HasPrefix(existing, prefix) && !containsString(ids, existing) {
			ids = append(ids, existing)
		}
	}
	activeLinks = append([]string(nil), ids...)
	return ids
}
