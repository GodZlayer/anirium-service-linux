package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Protected by swarmMu. Windows have their own immutable URLs; seeking never
// rewrites the full-episode prefix already consumed by another media request.
var currentPlaybackWindow *playbackWindow
var prefetchedPlaybackWindow *playbackWindow

// Preserve a small back buffer while the decoder finishes outstanding segment
// requests. A seek/revocation retires every retained window immediately.
var retainedPlaybackWindows []*playbackWindow
var playbackWindowSequence uint64

// Caller holds swarmMu. Retired windows must not keep routable runtime entries
// after their cancellation removes the corresponding private media directory.
func cancelPlaybackWindowLocked() {
	for _, window := range retainedPlaybackWindows {
		retirePlaybackWindowLocked(window)
	}
	retainedPlaybackWindows = nil
	retirePlaybackWindowLocked(currentPlaybackWindow)
	retirePlaybackWindowLocked(prefetchedPlaybackWindow)
	currentPlaybackWindow, prefetchedPlaybackWindow = nil, nil
}

func retirePlaybackWindowLocked(window *playbackWindow) {
	if window == nil {
		return
	}
	window.cancel()
	variantMu.Lock()
	for id := range variantRuntimes {
		if strings.HasPrefix(id, window.ID+"-") {
			delete(variantRuntimes, id)
		}
	}
	variantMu.Unlock()
}

type playbackWindow struct {
	preparationStarted    time.Time
	cacheBytes            int64
	timelineID            string
	playlistCursor        slidingPlaylistCursor
	videoSegmentCount     uint64
	audioPlaylistCursors  map[string]slidingPlaylistCursor
	audioSegmentCounts    map[string]uint64
	ID                    string       `json:"id"`
	Start                 float64      `json:"start"`
	Duration              float64      `json:"duration"`
	DeliveredDuration     float64      `json:"deliveredDuration"`
	EndOfEpisode          bool         `json:"endOfEpisode"`
	EpisodeDuration       float64      `json:"episodeDuration"`
	Quality               string       `json:"quality"`
	Audio                 string       `json:"audio,omitempty"`
	MuxedAudio            bool         `json:"muxedAudio"`
	Status                string       `json:"status"`
	PlaylistURL           string       `json:"playlistUrl,omitempty"`
	ContinuousPlaylistURL string       `json:"continuousPlaylistUrl,omitempty"`
	TimelineStart         float64      `json:"timelineStart"`
	AudioTracks           []AudioTrack `json:"audioTracks"`
	SubtitleSource        string       `json:"subtitleSource,omitempty"`
	isPrefetch            bool
	cancel                context.CancelFunc
	ctx                   context.Context
}

func decodeWindowRequest(values url.Values) (string, float64, error) {
	for key, entries := range values {
		if (key != "quality" && key != "position" && key != "playbackTicket" && key != "mode") || len(entries) != 1 {
			return "", 0, fmt.Errorf("invalid window request")
		}
	}
	quality := values.Get("quality")
	if mode := values.Get("mode"); mode != "" && mode != "prefetch" {
		return "", 0, fmt.Errorf("invalid window mode")
	}
	position, err := strconv.ParseFloat(values.Get("position"), 64)
	if err != nil || qualityPixels(quality) == 0 || math.IsNaN(position) || math.IsInf(position, 0) || position < 0 || position > 86400 {
		return "", 0, fmt.Errorf("invalid window position or quality")
	}
	return quality, math.Floor(position/4) * 4, nil
}

func playbackWindowSnapshot(prefetch ...bool) (playbackWindow, bool) {
	swarmMu.RLock()
	defer swarmMu.RUnlock()
	window := currentPlaybackWindow
	if len(prefetch) > 0 && prefetch[0] {
		window = prefetchedPlaybackWindow
	}
	if window == nil || window.ctx.Err() != nil {
		return playbackWindow{}, false
	}
	snapshot := *window
	snapshot.AudioTracks = append([]AudioTrack(nil), snapshot.AudioTracks...)
	return snapshot, true
}

func requestPlaybackWindow(quality string, start float64, prefetch ...bool) bool {
	swarmMu.Lock()
	defer swarmMu.Unlock()
	if !playbackDiscoveryComplete || playbackContext.Err() != nil || playbackInputs == nil || !containsString(currentMixQualities, quality) {
		return false
	}
	episodeDuration := playbackEpisodeDurationLocked()
	selectedAudio := ""
	if currentPlaybackSession.Generation == playbackGeneration && currentPlaybackSession.Revision > 0 {
		selectedAudio = currentPlaybackSession.Audio
	}
	if episodeDuration > 0 && start >= episodeDuration {
		return false
	}
	isPrefetch := len(prefetch) > 0 && prefetch[0]
	// Preserve unmuxed multi-audio topology across all prefetched windows on the
	// same timelineID so MSE never mixes demuxed and muxed TS segments.
	if isPrefetch && currentPlaybackWindow != nil && currentPlaybackWindow.Audio == "" {
		selectedAudio = ""
	}
	// HTTP positions use a four-second grid; internal windows retain exact
	// media boundaries, including fractional AAC padding. Resolve that grid
	// back to the known successor rather than inventing a timeline gap.
	if isPrefetch && currentPlaybackWindow != nil {
		successor := currentPlaybackWindow.Start + currentPlaybackWindow.DeliveredDuration
		if start == math.Floor(successor/4)*4 {
			start = successor
		}
	} else if !isPrefetch && prefetchedPlaybackWindow != nil && start == math.Floor(prefetchedPlaybackWindow.Start/4)*4 {
		start = prefetchedPlaybackWindow.Start
	}
	if isPrefetch {
		if currentPlaybackWindow == nil || currentPlaybackWindow.Status != "ready" || currentPlaybackWindow.EndOfEpisode || currentPlaybackWindow.Quality != quality || currentPlaybackWindow.Audio != selectedAudio || math.Abs(start-(currentPlaybackWindow.Start+currentPlaybackWindow.DeliveredDuration)) > 0.05 {
			return false
		}
		if prefetchedPlaybackWindow != nil && prefetchedPlaybackWindow.ctx.Err() == nil && prefetchedPlaybackWindow.Start == start && prefetchedPlaybackWindow.Quality == quality && prefetchedPlaybackWindow.Audio == selectedAudio && prefetchedPlaybackWindow.Status != "stalled" {
			return true
		}
	} else if prefetchedPlaybackWindow != nil && prefetchedPlaybackWindow.ctx.Err() == nil && prefetchedPlaybackWindow.Start == start && prefetchedPlaybackWindow.Quality == quality && prefetchedPlaybackWindow.Audio == selectedAudio && prefetchedPlaybackWindow.Status != "stalled" {
		retainPlaybackWindowLocked(currentPlaybackWindow)
		currentPlaybackWindow, prefetchedPlaybackWindow = prefetchedPlaybackWindow, nil
		return true
	}
	if currentPlaybackWindow != nil && currentPlaybackWindow.ctx.Err() == nil && currentPlaybackWindow.Start == start && currentPlaybackWindow.Quality == quality && currentPlaybackWindow.Audio == selectedAudio && currentPlaybackWindow.Status != "stalled" {
		return true
	}
	if isPrefetch {
		retirePlaybackWindowLocked(prefetchedPlaybackWindow)
		prefetchedPlaybackWindow = nil
	} else {
		cancelPlaybackWindowLocked()
		stopContinuousPlaybackLocked()
	}
	playbackWindowSequence++
	ctx, cancel := context.WithCancel(playbackContext)
	timelineOriginForWindow := start
	if isPrefetch && currentPlaybackWindow != nil {
		timelineOriginForWindow = currentPlaybackWindow.TimelineStart
	}
	playheadPos := timelineOriginForWindow
	if !isPrefetch {
		playheadPos = start
	}
	if currentPlaybackSession.Generation == playbackGeneration && currentPlaybackSession.Revision > 0 && isFiniteWindowPosition(currentPlaybackSession.Position) {
		if isPrefetch || currentPlaybackSession.Position > start {
			playheadPos = currentPlaybackSession.Position
		}
	}
	initDuration := progressiveWindowDurationForPlayhead(isPrefetch, start, timelineOriginForWindow, playheadPos, sessionContinuousPreparationLocked(), os.Getenv("ANIRIUM_E2E_CHILD") == "1")
	window := &playbackWindow{ID: fmt.Sprintf("window-%d-%d", playbackGeneration, playbackWindowSequence), Start: start, Duration: initDuration, Quality: quality, Status: "preparing", AudioTracks: []AudioTrack{}, isPrefetch: isPrefetch, cancel: cancel, ctx: ctx}
	window.EpisodeDuration = episodeDuration
	window.preparationStarted = time.Now()
	window.Audio = selectedAudio
	window.timelineID = window.ID
	window.TimelineStart = start
	if isPrefetch {
		window.timelineID = currentPlaybackWindow.timelineID
		window.TimelineStart = currentPlaybackWindow.TimelineStart
		window.playlistCursor = slidingPlaylistCursor{
			MediaSequence:         currentPlaybackWindow.playlistCursor.MediaSequence + currentPlaybackWindow.videoSegmentCount,
			DiscontinuitySequence: currentPlaybackWindow.playlistCursor.DiscontinuitySequence + 1,
		}
		window.audioPlaylistCursors = nextAudioPlaylistCursors(currentPlaybackWindow)
	}
	if isPrefetch {
		prefetchedPlaybackWindow = window
	} else {
		currentPlaybackWindow = window
	}
	sources := orderedSustainableVideoSources(activeLinks, probedStreams, probedFormats, quality, observedTransferCapacity)
	inputs := playbackInputs
	if inputs != nil {
		sources = inputs.preferredVideoSources(quality, sources)
	}
	candidates := append([]AudioCandidate(nil), selectedAudioCandidates...)
	if selectedAudio != "" {
		candidates = nil
		for _, candidate := range selectedAudioCandidates {
			if candidate.Language == selectedAudio {
				candidates = append(candidates, candidate)
				break
			}
		}
		if len(candidates) == 0 {
			// Allow instant disk-cache playback even before any magnet is probed.
			if currentEpisodeKey != "" && containsString(currentMixAudios, selectedAudio) {
				candidates = []AudioCandidate{{Language: selectedAudio}}
			} else {
				window.Status = "stalled"
				return false
			}
		}
	} else if len(candidates) == 0 && currentEpisodeKey != "" && len(currentMixAudios) > 0 {
		selectedAudio = currentMixAudios[0]
		window.Audio = selectedAudio
		candidates = []AudioCandidate{{Language: selectedAudio}}
	}
	alternatives := audioCandidates(activeLinks, probedStreams)
	if selectedAudio != "" && len(sources) > 0 && len(candidates) == 1 {
		// If the primary video source does not embed the selected audio (e.g. "por"
		// only exists in a compatible 1080p MULTi torrent), co-locate video onto that
		// single unified torrent so bandwidth is not split across two separate swarms.
		primaryHasAudio := false
		for _, alt := range alternatives {
			if alt.Source == sources[0] && alt.Language == selectedAudio {
				primaryHasAudio = true
				break
			}
		}
		if !primaryHasAudio && (inputs == nil || inputs.downgradeVideoSource(quality, sources) == "") {
			audioPool := connectionAudioPool(candidates[0], alternatives)
			for _, audioCand := range audioPool {
				if idx := indexOfString(sources, audioCand.Source); idx > 0 {
					copy(sources[1:idx+1], sources[:idx])
					sources[0] = audioCand.Source
					if inputs != nil {
						inputs.rememberVideoProducer(quality, audioCand.Source)
					}
					break
				}
			}
		}
		candidates = preferVideoSourceAudio(candidates, alternatives, sources[0])
	}
	policy := sharedAudioPolicy(connectionAudioPolicy(observedTransferCapacity), len(candidates))
	workers := playbackWorkers
	workers.Add(1)
	go func() {
		defer workers.Done()
		buildPlaybackWindow(window, inputs, sources, candidates, policy, alternatives)
	}()
	return true
}

func progressiveWindowDuration(isPrefetch bool, start, timelineStart float64, continuous, e2e bool) float64 {
	playhead := timelineStart
	if !isPrefetch {
		playhead = start
	}
	return progressiveWindowDurationForPlayhead(isPrefetch, start, timelineStart, playhead, continuous, e2e)
}

func progressiveWindowDurationForPlayhead(isPrefetch bool, start, timelineStart, playhead float64, continuous, e2e bool) float64 {
	if e2e || !continuous {
		return 24.0
	}
	if !isPrefetch {
		if playhead-start >= 2.0 {
			return 8.0
		}
		return 4.0
	}
	anchor := timelineStart
	if isFiniteWindowPosition(playhead) && playhead > anchor {
		anchor = playhead
	}
	ahead := start - anchor
	if ahead < 4.0 {
		return 4.0
	}
	if ahead < 12.0 {
		return 8.0
	}
	if ahead < 24.0 {
		return 12.0
	}
	return 24.0
}

// Caller holds swarmMu. Keep at most two completed preceding windows, never
// unlimited episode media. Their contexts still belong to playbackContext.
func retainPlaybackWindowLocked(window *playbackWindow) {
	if window == nil {
		return
	}
	retainedPlaybackWindows = append(retainedPlaybackWindows, window)
	if !sessionContinuousPreparationLocked() && len(retainedPlaybackWindows) > 2 {
		retirePlaybackWindowLocked(retainedPlaybackWindows[0])
		retainedPlaybackWindows = retainedPlaybackWindows[1:]
	}
}

func indexOfString(slice []string, target string) int {
	for i, s := range slice {
		if s == target {
			return i
		}
	}
	return -1
}

func buildPlaybackWindow(window *playbackWindow, inputs *mediaInputCache, sources []string, candidates []AudioCandidate, policy AudioPolicy, alternatives ...[]AudioCandidate) {
	dir, err := os.MkdirTemp("", "anirium-"+window.ID+"-")
	if err != nil {
		finishPlaybackWindow(window, nil, nil, err)
		return
	}
	defer retireMediaDirectory(window.ctx, dir)()
	videoID := window.ID + "-video"
	swarmMu.RLock()
	generation := playbackGeneration
	swarmMu.RUnlock()
	epKey := ""
	usePersistentHLS := !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1"
	if usePersistentHLS {
		epKey = currentEpisodeRetentionKey()
	}
	workContext, cancelWork := context.WithCancel(window.ctx)
	defer cancelWork()
	prefSources := inputs.preferredVideoSources(window.Quality, sources)
	cacheDuration := window.Duration
	if window.EpisodeDuration > window.Start && window.EpisodeDuration-window.Start < cacheDuration {
		cacheDuration = window.EpisodeDuration - window.Start
	}

	// Fast path: if a previously muxed HLS window for this exact episode/quality/audio
	// exists on disk, materialize it via hardlinks in <5ms without invoking FFmpeg or
	// requiring any magnet to be probed first.
	if usePersistentHLS && epKey != "" && len(candidates) <= 1 {
		sourceKeys := make([]string, 0, len(prefSources))
		keyToSource := make(map[string]string, len(prefSources))
		for _, s := range prefSources {
			if k := sourceStorageKey(s); k != "" {
				sourceKeys = append(sourceKeys, k)
				if _, exists := keyToSource[k]; !exists {
					keyToSource[k] = s
				}
			}
		}
		audioKey := window.Audio
		if audioKey == "" {
			audioKey = "multi"
		}
		muxedVariant := window.Quality + "_" + audioKey
		combinedDir := filepath.Join(dir, "combined")
		if cachedMux, matchedKey, ok := globalEpisodeStorage.lookupHLSTrackWindow(epKey, "muxed", muxedVariant, sourceKeys, window.Start, cacheDuration, combinedDir); ok {
			matchedSource := keyToSource[matchedKey]
			if matchedSource == "" && len(prefSources) > 0 {
				matchedSource = prefSources[0]
			}
			if matchedSource != "" && inputs != nil {
				inputs.rememberVideoProducer(window.Quality, matchedSource)
			}
			audioID := fmt.Sprintf("%s-audio-0", window.ID)
			videoRuntime := &variantRuntime{
				MixVariant:  MixVariant{ID: videoID, Quality: window.Quality, Status: "ready", ProcessingComplete: true, BufferedSeconds: cachedMux.DeliveredDuration, Bandwidth: cachedMux.Bandwidth},
				Dir:         cachedMux.Dir,
				videoSource: matchedSource,
				muxedAudio:  true,
			}
			audioRuntime := &variantRuntime{
				MixVariant: MixVariant{ID: audioID, Status: "ready", ProcessingComplete: true, BufferedSeconds: cachedMux.DeliveredDuration},
				Dir:        cachedMux.Dir,
			}
			audioLang := window.Audio
			if len(candidates) > 0 && candidates[0].Language != "" {
				audioLang = candidates[0].Language
			}
			if audioLang == "" {
				audioLang = "jpn"
			}
			tracks := []AudioTrack{{
				ID:                 audioID,
				Language:           audioLang,
				Status:             "ready",
				ProcessingFailed:   false,
				ProcessingComplete: true,
				PlaylistURL:        "/hls/" + audioID + "/index.m3u8",
			}}
			runtimes := map[string]*variantRuntime{
				videoID: videoRuntime,
				audioID: audioRuntime,
			}
			appendLog(fmt.Sprintf("[EpisodeCache] HLS muxed HIT ep=%s q=%s a=%s start=%.0fs dur=%.1fs magnets=%d", epKey, window.Quality, window.Audio, window.Start, cachedMux.DeliveredDuration, len(prefSources)))
			if matchedSource != "" && inputs != nil {
				subInputs, subSource, subStart, subDuration, subCtx, subSpeculative := inputs, matchedSource, window.Start, window.Duration, window.ctx, window.isPrefetch
				go func() {
					_ = prepareWindowSubtitlesWithMode(subCtx, subInputs, subSource, subStart, subDuration, subSpeculative)
				}()
				swarmMu.Lock()
				window.SubtitleSource = publicSubtitleSource(matchedSource)
				swarmMu.Unlock()
			}
			finishPlaybackWindow(window, runtimes, tracks, nil)
			return
		}
	}
	var fastSubDone chan struct{}
	if os.Getenv("ANIRIUM_E2E_CHILD") != "1" && len(prefSources) > 0 && math.Abs(window.Start-window.TimelineStart) < 0.05 {
		fastSubDone = make(chan struct{})
		prefSource := prefSources[0]
		subStart := window.Start
		go func() {
			defer close(fastSubDone)
			prewarmPrioritySubtitles(inputs.ctx, inputs, prefSource, subStart)
		}()
	}
	type videoResult struct {
		runtime *variantRuntime
		err     error
	}
	videoDone := make(chan videoResult, 1)
	go func() {
		if cached, ok := lookupTrackBuffer(generation, "video", window.Quality, window.Start, dir); ok && trackBufferCoversRequest(cached, window.Start, cacheDuration) {
			videoDone <- videoResult{
				runtime: &variantRuntime{
					MixVariant:  MixVariant{ID: videoID, Quality: window.Quality, Status: "ready", ProcessingComplete: true, BufferedSeconds: cached.DeliveredDuration, Bandwidth: cached.Bandwidth},
					Dir:         cached.Dir,
					videoSource: cached.VideoSource,
				},
			}
			return
		}
		if usePersistentHLS && epKey != "" && len(prefSources) > 0 {
			sourceKeys := make([]string, 0, len(prefSources))
			keyToSource := make(map[string]string, len(prefSources))
			for _, s := range prefSources {
				if k := sourceStorageKey(s); k != "" {
					sourceKeys = append(sourceKeys, k)
					if _, exists := keyToSource[k]; !exists {
						keyToSource[k] = s
					}
				}
			}
			if diskWorkDir, mkErr := os.MkdirTemp("", "anirium-trackbuf-v-"); mkErr == nil {
				if cachedDisk, matchedKey, ok := globalEpisodeStorage.lookupHLSTrackWindow(epKey, "video", window.Quality, sourceKeys, window.Start, cacheDuration, diskWorkDir); ok {
					matchedSource := keyToSource[matchedKey]
					if matchedSource == "" {
						matchedSource = prefSources[0]
					}
					cachedDisk.Generation = generation
					cachedDisk.VideoSource = matchedSource
					if !storeTrackBuffer(*cachedDisk) {
						retireMediaDirectory(window.ctx, diskWorkDir)
					}
					inputs.rememberVideoProducer(window.Quality, matchedSource)
					appendLog(fmt.Sprintf("[EpisodeCache] HLS video HIT ep=%s q=%s start=%.0fs dur=%.1fs", epKey, window.Quality, window.Start, cachedDisk.DeliveredDuration))
					videoDone <- videoResult{
						runtime: &variantRuntime{
							MixVariant:  MixVariant{ID: videoID, Quality: window.Quality, Status: "ready", ProcessingComplete: true, BufferedSeconds: cachedDisk.DeliveredDuration, Bandwidth: cachedDisk.Bandwidth},
							Dir:         cachedDisk.Dir,
							videoSource: matchedSource,
						},
					}
					return
				}
				_ = os.RemoveAll(diskWorkDir)
			}
		}
		videoWorkDir, mkErr := os.MkdirTemp("", "anirium-trackbuf-v-")
		if mkErr != nil {
			videoDone <- videoResult{err: mkErr}
			return
		}
		runtime, err := buildPlaybackWindowVideo(workContext, window, inputs, sources, videoWorkDir)
		if err != nil {
			_ = os.RemoveAll(videoWorkDir)
			videoDone <- videoResult{err: err}
			return
		}
		if usePersistentHLS && epKey != "" && runtime.videoSource != "" {
			if srcKey := sourceStorageKey(runtime.videoSource); srcKey != "" {
				globalEpisodeStorage.saveHLSTrackWindow(epKey, "video", window.Quality, srcKey, window.Start, window.Duration, runtime.BufferedSeconds, runtime.Bandwidth, runtime.Dir)
			}
			resolved := resolveMediaSource(runtime.videoSource)
			go globalEpisodeStorage.recordPreferredMagnet(epKey, resolved.Magnet, resolved.FilePath)
		}
		if !storeTrackBuffer(trackBufferEntry{
			Generation:        generation,
			Kind:              "video",
			Variant:           window.Quality,
			Start:             window.Start,
			Duration:          window.Duration,
			DeliveredDuration: runtime.BufferedSeconds,
			Dir:               runtime.Dir,
			Bandwidth:         runtime.Bandwidth,
			VideoSource:       runtime.videoSource,
		}) {
			retireMediaDirectory(window.ctx, videoWorkDir)
		}
		videoDone <- videoResult{runtime: runtime, err: nil}
	}()
	runtimes := map[string]*variantRuntime{}
	tracks := make([]AudioTrack, len(candidates))
	audioSources := make([]string, len(candidates))
	var jobs sync.WaitGroup
	var resultsMu sync.Mutex
	for index, candidate := range candidates {
		jobs.Add(1)
		go func(index int, candidate AudioCandidate) {
			defer jobs.Done()
			id := fmt.Sprintf("%s-audio-%d", window.ID, index)
			track := AudioTrack{ID: id, Language: candidate.Language, Status: "stalled", ProcessingFailed: true}
			if cached, ok := lookupTrackBuffer(generation, "audio", candidate.Language, window.Start, dir); ok && trackBufferCoversRequest(cached, window.Start, cacheDuration) && (candidate.Source == "" || cached.AudioSource == "" || cached.AudioSource == candidate.Source) {
				track.Status, track.ProcessingFailed, track.ProcessingComplete = "ready", false, true
				track.PlaylistURL = "/hls/" + id + "/index.m3u8"
				resultsMu.Lock()
				runtimes[id] = &variantRuntime{MixVariant: MixVariant{ID: id, Status: "ready", ProcessingComplete: true, BufferedSeconds: cached.DeliveredDuration}, Dir: cached.Dir}
				audioSources[index] = cached.AudioSource
				resultsMu.Unlock()
				tracks[index] = track
				return
			}
			if usePersistentHLS && epKey != "" {
				candKeys := []string{}
				if k := sourceStorageKey(candidate.Source); k != "" {
					candKeys = append(candKeys, k)
				}
				if diskAudioDir, mkErr := os.MkdirTemp("", "anirium-trackbuf-a-"); mkErr == nil {
					if cachedDisk, _, ok := globalEpisodeStorage.lookupHLSTrackWindow(epKey, "audio", candidate.Language, candKeys, window.Start, cacheDuration, diskAudioDir); ok {
						cachedDisk.Generation = generation
						cachedDisk.AudioSource = candidate.Source
						if !storeTrackBuffer(*cachedDisk) {
							retireMediaDirectory(window.ctx, diskAudioDir)
						}
						track.Status, track.ProcessingFailed, track.ProcessingComplete = "ready", false, true
						track.PlaylistURL = "/hls/" + id + "/index.m3u8"
						resultsMu.Lock()
						runtimes[id] = &variantRuntime{MixVariant: MixVariant{ID: id, Status: "ready", ProcessingComplete: true, BufferedSeconds: cachedDisk.DeliveredDuration}, Dir: cachedDisk.Dir}
						audioSources[index] = candidate.Source
						resultsMu.Unlock()
						tracks[index] = track
						return
					}
					_ = os.RemoveAll(diskAudioDir)
				}
			}
			releaseSlot, err := acquireMediaSlot(workContext, audioTranscodeSlots)
			if err != nil {
				tracks[index] = track
				return
			}
			defer releaseSlot()
			pool := []AudioCandidate{candidate}
			if len(alternatives) > 0 {
				pool = connectionAudioPool(candidate, alternatives[0])
			}
			config := audioOutputFor(candidate, policy)
			for rank, alternative := range pool {
				if workContext.Err() != nil {
					break
				}
				activateAudioSequentialSource(workContext, alternative.Source)
				input, release, err := inputs.acquire(workContext, alternative.Source, index)
				if err != nil {
					continue
				}
				audioParent, mkErr := os.MkdirTemp("", "anirium-trackbuf-a-")
				if mkErr != nil {
					release()
					continue
				}
				audioDir := filepath.Join(audioParent, fmt.Sprintf("audio-%d-%d", index, rank))
				if mkErr = os.MkdirAll(audioDir, 0o755); mkErr != nil {
					_ = os.RemoveAll(audioParent)
					release()
					continue
				}
				audioOffset := 0.0
				if len(prefSources) > 0 && alternative.Source != prefSources[0] && len(alternatives) > 0 {
					if refStream := referenceAudioStreamForSource(prefSources[0], alternative.Language, alternatives[0]); refStream >= 0 {
						if measured, ok := resolveCrossSourceAudioOffset(workContext, inputs, prefSources[0], refStream, alternative.Source, alternative.StreamIndex, window.Start); ok {
							audioOffset = measured
						}
					}
				}
				err = transcodeAudioWindowWithOffset(workContext, input, audioDir, alternative.StreamIndex, config, window.Start, window.Duration, audioOffset)
				release()
				if err == nil {
					segments, complete, readErr := readGeneratedHLS(filepath.Join(audioDir, "index.m3u8"))
					if readErr == nil && complete && len(segments) > 0 {
						delivered, durationErr := windowSegmentDuration(segments)
						if durationErr != nil {
							_ = os.RemoveAll(audioParent)
							continue
						}
						if usePersistentHLS && epKey != "" {
							if srcKey := sourceStorageKey(alternative.Source); srcKey != "" {
								globalEpisodeStorage.saveHLSTrackWindow(epKey, "audio", candidate.Language, srcKey, window.Start, window.Duration, delivered, 0, audioDir)
							}
							resolvedAlt := resolveMediaSource(alternative.Source)
							go globalEpisodeStorage.recordPreferredMagnet(epKey, resolvedAlt.Magnet, resolvedAlt.FilePath)
						}
						if !storeTrackBuffer(trackBufferEntry{
							Generation:        generation,
							Kind:              "audio",
							Variant:           candidate.Language,
							Start:             window.Start,
							Duration:          window.Duration,
							DeliveredDuration: delivered,
							Dir:               audioDir,
							AudioSource:       alternative.Source,
						}) {
							retireMediaDirectory(window.ctx, audioParent)
						}
						track.Status, track.ProcessingFailed, track.ProcessingComplete = "ready", false, true
						track.PlaylistURL = "/hls/" + id + "/index.m3u8"
						resultsMu.Lock()
						runtimes[id] = &variantRuntime{MixVariant: MixVariant{ID: id, Status: "ready", ProcessingComplete: true, BufferedSeconds: delivered}, Dir: audioDir}
						audioSources[index] = alternative.Source
						resultsMu.Unlock()
						break
					}
				}
				_ = os.RemoveAll(audioParent)
			}
			tracks[index] = track
		}(index, candidate)
	}
	video := <-videoDone
	if video.err != nil {
		cancelWork()
	}
	jobs.Wait()
	if video.err != nil {
		finishPlaybackWindow(window, nil, tracks, video.err)
		return
	}
	runtimes[videoID] = video.runtime
	if !audioPlaybackReady(tracks) {
		finishPlaybackWindow(window, nil, tracks, fmt.Errorf("window audio unavailable"))
		return
	}
	if window.Audio != "" {
		if len(tracks) != 1 || tracks[0].Status != "ready" || runtimes[tracks[0].ID] == nil {
			finishPlaybackWindow(window, nil, tracks, fmt.Errorf("selected audio unavailable"))
			return
		}
		audio := runtimes[tracks[0].ID]
		chosenAudioSource := audioSources[0]
		if video.runtime.videoSource != "" && chosenAudioSource != "" && chosenAudioSource != video.runtime.videoSource && len(alternatives) > 0 && len(candidates) == 1 {
			aligned := preferVideoSourceAudio(candidates, alternatives[0], video.runtime.videoSource)
			if len(aligned) == 1 && aligned[0].Source == video.runtime.videoSource {
				if releaseSlot, slotErr := acquireMediaSlot(workContext, audioTranscodeSlots); slotErr == nil {
					activateAudioSequentialSource(workContext, aligned[0].Source)
					if input, release, inErr := inputs.acquire(workContext, aligned[0].Source, 0); inErr == nil {
						if audioParent, mkErr := os.MkdirTemp("", "anirium-trackbuf-a-"); mkErr == nil {
							alignedDir := filepath.Join(audioParent, "audio-aligned")
							if mkErr = os.MkdirAll(alignedDir, 0o755); mkErr == nil {
								config := audioOutputFor(aligned[0], policy)
								if tErr := transcodeAudioWindowWithOwnedSlot(workContext, input, alignedDir, aligned[0].StreamIndex, config, window.Start, window.Duration); tErr == nil {
									if segs, complete, rErr := readGeneratedHLS(filepath.Join(alignedDir, "index.m3u8")); rErr == nil && complete && len(segs) > 0 {
										if delivered, dErr := windowSegmentDuration(segs); dErr == nil {
											if usePersistentHLS && epKey != "" {
												if srcKey := sourceStorageKey(aligned[0].Source); srcKey != "" {
													globalEpisodeStorage.saveHLSTrackWindow(epKey, "audio", aligned[0].Language, srcKey, window.Start, window.Duration, delivered, 0, alignedDir)
												}
											}
											if !storeTrackBuffer(trackBufferEntry{
												Generation:        generation,
												Kind:              "audio",
												Variant:           aligned[0].Language,
												Start:             window.Start,
												Duration:          window.Duration,
												DeliveredDuration: delivered,
												Dir:               alignedDir,
												AudioSource:       aligned[0].Source,
											}) {
												retireMediaDirectory(window.ctx, audioParent)
											}
											audio.Dir = alignedDir
											audio.BufferedSeconds = delivered
											chosenAudioSource = aligned[0].Source
										} else {
											_ = os.RemoveAll(audioParent)
										}
									} else {
										_ = os.RemoveAll(audioParent)
									}
								} else {
									_ = os.RemoveAll(audioParent)
								}
							} else {
								_ = os.RemoveAll(audioParent)
							}
						}
						release()
					}
					releaseSlot()
				}
			}
		}
		combinedDir := filepath.Join(dir, "combined")
		if err := muxPlaybackWindow(workContext, video.runtime.Dir, audio.Dir, combinedDir, window.Start); err != nil {
			finishPlaybackWindow(window, nil, tracks, err)
			return
		}
		segments, _, _ := readGeneratedHLS(filepath.Join(combinedDir, "index.m3u8"))
		delivered, err := windowSegmentDuration(segments)
		if err != nil {
			finishPlaybackWindow(window, nil, tracks, err)
			return
		}
		if usePersistentHLS && epKey != "" && video.runtime.videoSource != "" {
			if srcKey := sourceStorageKey(video.runtime.videoSource); srcKey != "" {
				globalEpisodeStorage.saveHLSTrackWindow(epKey, "muxed", window.Quality+"_"+window.Audio, srcKey, window.Start, window.Duration, delivered, video.runtime.Bandwidth, combinedDir)
			}
		}
		video.runtime.Dir, video.runtime.BufferedSeconds, video.runtime.muxedAudio = combinedDir, delivered, true
		audio.Dir, audio.BufferedSeconds = combinedDir, delivered
	}
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		_ = prepareWindowSubtitles(window.ctx, inputs, video.runtime.videoSource, window.Start, window.Duration)
	} else {
		if fastSubDone != nil && math.Abs(window.Start-window.TimelineStart) < 0.05 && len(prefSources) > 0 && video.runtime.videoSource == prefSources[0] {
			select {
			case <-fastSubDone:
			case <-time.After(700 * time.Millisecond):
			case <-window.ctx.Done():
			}
		}
		// Continua preparação completa de 60s e lookahead em segundo plano.
		subInputs, subSource, subStart, subDuration, subCtx, subSpeculative := inputs, video.runtime.videoSource, window.Start, window.Duration, window.ctx, window.isPrefetch
		go func() {
			_ = prepareWindowSubtitlesWithMode(subCtx, subInputs, subSource, subStart, subDuration, subSpeculative)
		}()
	}
	swarmMu.Lock()
	window.SubtitleSource = publicSubtitleSource(video.runtime.videoSource)
	swarmMu.Unlock()
	finishPlaybackWindow(window, runtimes, tracks, nil)
}

// Audio and video retain their separate bounded worker pools. Their outputs
// join before publication; neither incomplete media nor retired work is served.
func buildPlaybackWindowVideo(ctx context.Context, window *playbackWindow, inputs *mediaInputCache, sources []string, dir string) (*variantRuntime, error) {
	downgradeSource := inputs.downgradeVideoSource(window.Quality, sources)
	if downgradeSource != "" {
		// Keep the downloaded video producer even if audio or subtitles come from another source.
		sources = inputs.preferredVideoSources(window.Quality, sources)
		if index := indexOfString(sources, downgradeSource); index > 0 {
			copy(sources[1:index+1], sources[:index])
			sources[0] = downgradeSource
		}
	} else if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		if subSrc := activeSubtitleTrackSource(""); subSrc != "" && containsString(sources, subSrc) {
			inputs.rememberVideoProducer(window.Quality, subSrc)
		}
	}
	if downgradeSource == "" && window.isPrefetch && len(sources) > 1 && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && inputs.preferredVideoSource(window.Quality) == "" {
		sources = inputs.balancedPrefetchVideoSources(window.Quality, sources, window.Start)
	} else if downgradeSource == "" {
		sources = inputs.preferredVideoSources(window.Quality, sources)
	}
	videoDir := filepath.Join(dir, "video")
	var videoErr error = fmt.Errorf("no compatible video source")
	chosenSource := ""
	// Keep a stable source, with compatible-source fallback only on failure.
	for index, source := range sources {
		videoDir = filepath.Join(dir, fmt.Sprintf("video-%d", index))
		videoErr = runQueuedVideoInput(ctx, window.Quality, func() error {
			activateSequentialSource(ctx, source)
			input, release, err := inputs.acquire(ctx, source, index)
			if err != nil {
				return err
			}
			defer release()
			swarmMu.RLock()
			sourceHeight := 0
			for _, stream := range probedStreams[source] {
				if stream.CodecType == "video" && stream.Disposition.AttachedPic == 0 {
					sourceHeight = stream.Height
					break
				}
			}
			swarmMu.RUnlock()
			if err := transcodeVideoWindowWithOwnedSlot(ctx, input, videoDir, window.Quality, window.Start, window.Duration, sourceHeight == qualityPixels(window.Quality)); err != nil {
				return err
			}
			segments, complete, err := readGeneratedHLS(filepath.Join(videoDir, "index.m3u8"))
			if err != nil || !complete || len(segments) == 0 {
				return fmt.Errorf("source produced no complete window segments")
			}
			_, err = windowSegmentDuration(segments)
			return err
		})
		if videoErr == nil || ctx.Err() != nil {
			if videoErr == nil {
				chosenSource = source
			}
			break
		}
	}
	if videoErr != nil {
		return nil, videoErr
	}
	segments, complete, err := readGeneratedHLS(filepath.Join(videoDir, "index.m3u8"))
	if err != nil || !complete || len(segments) == 0 {
		return nil, fmt.Errorf("video window has no complete segments")
	}
	delivered, err := windowSegmentDuration(segments)
	if err != nil {
		return nil, err
	}
	if !window.isPrefetch || inputs.primaryVideoSource() == "" {
		inputs.rememberVideoProducer(window.Quality, chosenSource)
	}
	return &variantRuntime{MixVariant: MixVariant{ID: window.ID + "-video", Quality: window.Quality, Status: "ready", ProcessingComplete: true, BufferedSeconds: delivered}, Dir: videoDir, videoSource: chosenSource}, nil
}

func finishPlaybackWindow(window *playbackWindow, runtimes map[string]*variantRuntime, tracks []AudioTrack, err error) {
	swarmMu.Lock()
	defer swarmMu.Unlock()
	if (currentPlaybackWindow != window && prefetchedPlaybackWindow != window) || window.ctx.Err() != nil {
		return
	}
	window.AudioTracks = tracks
	if err != nil {
		window.Status = "stalled"
		return
	}
	variantMu.Lock()
	for id, runtime := range runtimes {
		variantRuntimes[id] = runtime
	}
	variantMu.Unlock()
	window.Status = "ready"
	// Include intermediate outputs as well as the published muxed media.
	if video := runtimes[window.ID+"-video"]; video != nil {
		cacheErr := filepath.WalkDir(filepath.Dir(video.Dir), func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type().IsRegular() {
				info, statErr := entry.Info()
				if statErr != nil {
					return statErr
				}
				window.cacheBytes += info.Size()
			}
			return nil
		})
		if cacheErr != nil {
			window.Status = "stalled"
			return
		}
	}
	if video := runtimes[window.ID+"-video"]; video != nil {
		window.MuxedAudio = video.muxedAudio
		if segments, complete, readErr := readGeneratedHLS(filepath.Join(video.Dir, "index.m3u8")); readErr == nil && complete {
			window.videoSegmentCount = uint64(len(segments))
		}
		window.DeliveredDuration = video.BufferedSeconds
		window.EndOfEpisode = window.DeliveredDuration < window.Duration-0.05
		if window.EpisodeDuration > 0 {
			// A shorter completed final window is authoritative even when
			// container metadata slightly overestimates the episode duration.
			requestedFinal := window.Start+window.Duration >= window.EpisodeDuration-0.05
			window.EndOfEpisode = (window.EndOfEpisode && requestedFinal) || window.Start+window.DeliveredDuration >= window.EpisodeDuration-0.05
		}
	}
	window.PlaylistURL = "/hls/" + window.ID + "-video/master.m3u8"
	if sessionContinuousPreparationLocked() && !window.preparationStarted.IsZero() && !window.EndOfEpisode && window.DeliveredDuration >= 20 && time.Since(window.preparationStarted).Seconds() >= window.DeliveredDuration/2 {
		currentPlaybackSession.adaptiveReserve = true
		currentPlaybackSession.BufferSeconds = 60
	}
	window.ContinuousPlaylistURL = "/hls/" + window.timelineID + "-video/continuous-master.m3u8"
	window.audioSegmentCounts = map[string]uint64{}
	for id, runtime := range runtimes {
		identity := continuousWindowMediaID.FindStringSubmatch(id)
		if len(identity) != 2 || identity[1] == "video" {
			continue
		}
		if segments, complete, readErr := readGeneratedHLS(filepath.Join(runtime.Dir, "index.m3u8")); readErr == nil && complete {
			window.audioSegmentCounts[identity[1]] = uint64(len(segments))
		}
	}
	timelineStart, minRetainedStart, cachedEnd, _ := activeContinuousWindowRangeLocked()
	wakeSessionPreparation()
	// Notifica via WebSocket imediatamente que a janela ficou pronta!
	go func(id, playlistURL, continuousPlaylistURL, quality, status string, start, tlStart, minStart, cEnd float64) {
		broadcastWSEvent("window_ready", map[string]interface{}{
			"windowId":              id,
			"playlistUrl":           playlistURL,
			"continuousPlaylistUrl": continuousPlaylistURL,
			"quality":               quality,
			"start":                 start,
			"timelineStart":         tlStart,
			"minRetainedStart":      minStart,
			"cachedEnd":             cEnd,
			"status":                status,
		})
		broadcastWSEvent("manifest", buildCurrentManifest())
	}(window.ID, window.PlaylistURL, window.ContinuousPlaylistURL, window.Quality, window.Status, window.Start, timelineStart, minRetainedStart, cachedEnd)
}

func nextAudioPlaylistCursors(window *playbackWindow) map[string]slidingPlaylistCursor {
	result := map[string]slidingPlaylistCursor{}
	for suffix, count := range window.audioSegmentCounts {
		previous := window.audioPlaylistCursors[suffix]
		result[suffix] = slidingPlaylistCursor{MediaSequence: previous.MediaSequence + count, DiscontinuitySequence: previous.DiscontinuitySequence + 1}
	}
	return result
}

// Caller holds swarmMu. The reference file, not a release-title estimate,
// supplies the episode timeline. Prefer activeLinks[0], falling back to any
// other probed active link or probed format so duration is available as soon
// as any source finishes probing. Zero explicitly means probing was inconclusive.
func playbackEpisodeDurationLocked() float64 {
	for _, link := range activeLinks {
		if _, duration, valid := sourceTiming(probedFormats[link]); valid && duration > 0 {
			if currentEpisodeKey != "" {
				go globalEpisodeStorage.recordEpisodeDuration(currentEpisodeKey, duration)
			}
			return duration
		}
	}
	var fallbackKey string
	var fallbackDuration float64
	for key, format := range probedFormats {
		if _, duration, valid := sourceTiming(format); valid && duration > 0 {
			if fallbackKey == "" || key < fallbackKey {
				fallbackKey = key
				fallbackDuration = duration
			}
		}
	}
	if fallbackDuration > 0 {
		if currentEpisodeKey != "" {
			go globalEpisodeStorage.recordEpisodeDuration(currentEpisodeKey, fallbackDuration)
		}
		return fallbackDuration
	}
	if currentEpisodeKey != "" {
		return globalEpisodeStorage.cachedEpisodeDuration(currentEpisodeKey)
	}
	return 0
}

func windowSegmentDuration(segments []hlsSegment) (float64, error) {
	var total float64
	for _, segment := range segments {
		seconds, err := strconv.ParseFloat(segment.duration, 64)
		if err != nil || seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
			return 0, fmt.Errorf("invalid window segment duration")
		}
		total += seconds
	}
	if total <= 0 || math.IsInf(total, 0) {
		return 0, fmt.Errorf("empty or invalid window")
	}
	return total, nil
}

func handlePlaybackWindow(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		quality, start, err := decodeWindowRequest(r.URL.Query())
		if err != nil {
			http.Error(w, "Invalid window request", http.StatusBadRequest)
			return
		}
		preparePlaybackMu.Lock()
		accepted := !playbackShuttingDown && requestPlaybackWindow(quality, start, r.URL.Query().Get("mode") == "prefetch")
		preparePlaybackMu.Unlock()
		if !accepted {
			http.Error(w, "Window not available", http.StatusConflict)
			return
		}
	} else if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	snapshot, exists := playbackWindowSnapshot(r.URL.Query().Get("mode") == "prefetch")
	if !exists {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		w.WriteHeader(http.StatusAccepted)
	}
	_ = json.NewEncoder(w).Encode(snapshot)
}
