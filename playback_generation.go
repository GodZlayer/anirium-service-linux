package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/anacrolix/torrent"
)

// Protected by swarmMu. Old workers may finish disk work but cannot publish
// tracks or variants into a newer playback's manifest.
var playbackGeneration uint64
var nextPlaybackGeneration uint64
var currentEpisodeKey string
var preparePlaybackMu sync.Mutex

// Protected by preparePlaybackMu. Once shutdown starts, queued preparations
// must not reopen workers against a closed torrent client.
var playbackShuttingDown bool
var playbackContext = context.Background()
var cancelPlayback context.CancelFunc
var continuousPlaybackContext context.Context // protected by swarmMu
var continuousPlaybackParent context.Context
var cancelContinuousPlayback context.CancelFunc
var playbackInputs *mediaInputCache
var playbackWorkers = &sync.WaitGroup{}
var playbackMagnets []string // original ownership, unaffected by source filtering

// Caller holds swarmMu. Track late discoveries for generation retirement too.
func addPlaybackMagnetsLocked(sources []string) {
	seen := make(map[string]bool, len(playbackMagnets))
	for _, source := range playbackMagnets {
		seen[magnetStorageKey(source)] = true
	}
	for _, source := range sources {
		key := magnetStorageKey(source)
		if key != "" && !seen[key] {
			playbackMagnets = append(playbackMagnets, source)
			seen[key] = true
		}
	}
}

type retiringPlayback struct {
	workers *sync.WaitGroup
	inputs  *mediaInputCache
	magnets []string
}

var retiringPlaybacks = map[uint64]*retiringPlayback{}

func (job *retiringPlayback) wait() {
	if job.workers != nil {
		job.workers.Wait()
	}
	if job.inputs != nil {
		if bundle := job.inputs.existingBundle(); bundle != nil {
			bundle.wait()
		}
	}
	if job.inputs != nil && job.inputs.waitRetired != nil {
		job.inputs.waitRetired()
	}
}

// Never wait while holding swarmMu: canceled workers may need it to exit.
func stopPlaybackWorkers() {
	swarmMu.Lock()
	cancel := cancelPlayback
	jobs := []*retiringPlayback{{workers: playbackWorkers, inputs: playbackInputs}}
	for _, job := range retiringPlaybacks {
		jobs = append(jobs, job)
	}
	var parkedCancels []context.CancelFunc
	for _, session := range parkedEpisodeSessions {
		if session == nil {
			continue
		}
		if session.cancelPlayback != nil {
			parkedCancels = append(parkedCancels, session.cancelPlayback)
			session.cancelPlayback = nil
		}
		jobs = append(jobs, &retiringPlayback{workers: session.playbackWorkers, inputs: session.playbackInputs})
	}
	parkedEpisodeSessions = nil
	swarmMu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, c := range parkedCancels {
		c()
	}
	for _, job := range jobs {
		job.wait()
	}
}

func playbackVariantID(generation uint64, quality string) string {
	return fmt.Sprintf("playback-%d-%s", generation, quality)
}

// Caller holds swarmMu exclusively; lock order is swarmMu then variantMu.
func resetPlaybackLocked() uint64 {
	stopAllSequentialDownloads()
	currentCatalogIdentity = catalogPlaybackIdentity{}
	currentEpisodeKey = ""
	currentSkipMALID = 0
	currentSkipEpisode = 0
	retireAllParkedTimelinesLocked()
	cancelPlaybackWindowLocked()
	if cancelPlayback != nil {
		cancelPlayback()
		id := playbackGeneration
		job := &retiringPlayback{workers: playbackWorkers, inputs: playbackInputs, magnets: append([]string(nil), playbackMagnets...)}
		retiringPlaybacks[id] = job
		go func() {
			job.wait()
			var storageRetained []string
			if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				storageRetained = globalEpisodeStorage.retainedMagnets()
			}
			var (
				cl     *torrent.Client
				toDrop []string
			)
			swarmMu.Lock()
			if retiringPlaybacks[id] == job {
				delete(retiringPlaybacks, id)
				retained := requiredCurrentPlaybackMagnetsLocked()
				retained = append(retained, parkedEpisodeMagnetsLocked()...)
				for _, other := range retiringPlaybacks {
					retained = append(retained, other.magnets...)
				}
				if len(storageRetained) > 0 {
					retained = append(retained, storageRetained...)
				}
				cl = torrentClient
				toDrop = unretainedMagnets(job.magnets, retained)
			}
			swarmMu.Unlock()
			if cl != nil && len(toDrop) > 0 {
				// Serialize dropping against guarded torrent opening without holding swarmMu.
				torrentOpMu.Lock()
				dropPlaybackTorrents(cl, toDrop)
				torrentOpMu.Unlock()
			}
		}()
	}
	playbackContext, cancelPlayback = context.WithCancel(context.Background())
	playbackContext = context.WithValue(playbackContext, episodeContextKey{}, requestedEpisode)
	continuousPlaybackContext, cancelContinuousPlayback = context.WithCancel(playbackContext)
	continuousPlaybackParent = playbackContext
	playbackInputs = newProgressiveMediaInputCache(playbackContext)
	playbackWorkers = &sync.WaitGroup{}
	if playbackGeneration > nextPlaybackGeneration {
		nextPlaybackGeneration = playbackGeneration
	}
	nextPlaybackGeneration++
	playbackGeneration = nextPlaybackGeneration
	resetTrackBufferCache(playbackGeneration)
	sessionPreparationStarted = false
	currentPlaybackSession = playbackSessionState{Generation: playbackGeneration, BufferSeconds: 30}
	requestedVariants = map[string]bool{}
	playbackDiscoveryComplete = false
	playbackInventoryScanning = false
	observedTransferCapacity = transferCapacity{}
	activeLinks = nil
	playbackMagnets = nil
	cachedActiveTorrentSwarms = 0
	probedStreams = map[string][]ffprobeStream{}
	probedFormats = map[string]ffprobeOutput{}
	probedSidecars = map[string][]string{}
	selectedAudioCandidates = nil
	selectedAudioPolicy = AudioPolicy{}
	audioSelectionFrozen = false
	// Preserva externalSubtitles para que múltiplas sessões no mesmo episódio compartilhem legendas descobertas.
	mediaSourceMu.Lock()
	mediaSources = map[string]mediaSource{}
	mediaSourceMu.Unlock()
	variantMu.Lock()
	variantRuntimes = map[string]*variantRuntime{}
	variantMu.Unlock()
	grantMu.Lock()
	clear(grants)
	grantMu.Unlock()
	return playbackGeneration
}

// Caller holds swarmMu. Continuous encoders are background work once explicit
// window demand exists. Cancellation releases their encoder slots, but does not
// revoke the session, shared torrent inputs or immutable prefixes already served.
func stopContinuousPlaybackLocked() {
	if cancelContinuousPlayback != nil && continuousPlaybackParent == playbackContext {
		cancelContinuousPlayback()
	}
}

func continuousContextLocked() context.Context {
	if continuousPlaybackContext != nil && continuousPlaybackParent == playbackContext {
		return continuousPlaybackContext
	}
	return playbackContext
}
