package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
)

const (
	maxParkedEpisodeSessions = 3
	parkedEpisodeSessionTTL  = 20 * time.Minute
)

// parkedEpisodeSession preserves a recently watched episode's resolved sources,
// manifest state, extracted subtitles, and already-encoded HLS timelines so
// switching back to it within the same session restores instantaneously without
// re-searching, re-probing, or re-encoding.
// Protected by swarmMu.
type parkedEpisodeSession struct {
	episodeKey                string
	parkedAt                  time.Time
	generation                uint64
	playbackContext           context.Context
	cancelPlayback            context.CancelFunc
	playbackInputs            *mediaInputCache
	playbackWorkers           *sync.WaitGroup
	playbackMagnets           []string
	activeLinks               []string
	activeMagnetProvenance    map[string]magnetProvenance
	catalogIdentity           catalogPlaybackIdentity
	requestedEpisode          episodeContext
	activeTitle               string
	skipMALID                 int
	skipEpisode               int
	mixQualities              []string
	mixAudios                 []string
	mixSubs                   []string
	externalSubtitles         []ProviderSubtitle
	probedStreams             map[string][]ffprobeStream
	probedFormats             map[string]ffprobeOutput
	probedSidecars            map[string][]string
	selectedAudioCandidates   []AudioCandidate
	selectedAudioPolicy       AudioPolicy
	audioSelectionFrozen      bool
	playbackDiscoveryComplete bool
	mediaSources              map[string]mediaSource
	variantRuntimes           map[string]*variantRuntime
	parkedTimelines           []*parkedPlaybackTimeline
	playbackSession           playbackSessionState
	sessionWorkID             string
	sessionEpisodeID          string
	sessionEpisodeNum         int
	accountPlaybackProfile    AccountPlaybackProfile
	workPlaybackProfile       WorkPlaybackProfile
	trackBuffers              *trackBufferSnapshot
}

var parkedEpisodeSessions []*parkedEpisodeSession

func parkedEpisodeAlive(session *parkedEpisodeSession, now time.Time) bool {
	if session == nil || session.episodeKey == "" || len(session.activeLinks) == 0 {
		return false
	}
	if session.playbackContext == nil || session.playbackContext.Err() != nil {
		return false
	}
	if !session.parkedAt.IsZero() && now.Sub(session.parkedAt) > parkedEpisodeSessionTTL {
		return false
	}
	return true
}

// Caller holds swarmMu.
func retireParkedEpisodeSessionLocked(session *parkedEpisodeSession) {
	if session == nil {
		return
	}
	for _, timeline := range session.parkedTimelines {
		retireParkedTimelineLocked(timeline)
	}
	session.parkedTimelines = nil
	retireTrackBufferCacheSnapshot(session.trackBuffers)
	session.trackBuffers = nil
	if session.cancelPlayback != nil {
		session.cancelPlayback()
		session.cancelPlayback = nil
	}
	id := session.generation
	job := &retiringPlayback{
		workers: session.playbackWorkers,
		inputs:  session.playbackInputs,
		magnets: append([]string(nil), session.playbackMagnets...),
	}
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
			torrentOpMu.Lock()
			dropPlaybackTorrents(cl, toDrop)
			torrentOpMu.Unlock()
		}
	}()
}

// Caller holds swarmMu.
func pruneParkedEpisodeSessionsLocked() {
	now := time.Now()
	kept := parkedEpisodeSessions[:0]
	for _, session := range parkedEpisodeSessions {
		if parkedEpisodeAlive(session, now) {
			kept = append(kept, session)
		} else {
			retireParkedEpisodeSessionLocked(session)
		}
	}
	parkedEpisodeSessions = kept
	for len(parkedEpisodeSessions) > maxParkedEpisodeSessions {
		retireParkedEpisodeSessionLocked(parkedEpisodeSessions[0])
		parkedEpisodeSessions = parkedEpisodeSessions[1:]
	}
}

// Caller holds swarmMu.
func parkedEpisodeMagnetsLocked() []string {
	var magnets []string
	for _, session := range parkedEpisodeSessions {
		if session != nil && len(session.playbackMagnets) > 0 {
			magnets = append(magnets, session.playbackMagnets...)
		}
	}
	return magnets
}

// Caller holds swarmMu.
func retireAllParkedEpisodeSessionsLocked() {
	for _, session := range parkedEpisodeSessions {
		retireParkedEpisodeSessionLocked(session)
	}
	parkedEpisodeSessions = nil
}

// Caller holds swarmMu. Moves the currently active episode into the LRU parked
// cache without cancelling its playbackContext or deleting its ready HLS
// timelines/track buffers. Active background downloading/encoding is paused.
func parkActiveEpisodeSessionLocked() bool {
	if currentEpisodeKey == "" || playbackContext == nil || playbackContext.Err() != nil || len(activeLinks) == 0 {
		return false
	}

	// Pause active background work so parked episodes consume no CPU/bandwidth.
	stopAllSequentialDownloads()
	stopContinuousPlaybackLocked()
	parkActivePlaybackTimelineLocked()

	mediaSourceMu.Lock()
	msCopy := mediaSources
	mediaSources = map[string]mediaSource{}
	mediaSourceMu.Unlock()

	variantMu.Lock()
	vrCopy := variantRuntimes
	variantRuntimes = map[string]*variantRuntime{}
	variantMu.Unlock()

	session := &parkedEpisodeSession{
		episodeKey:                currentEpisodeKey,
		parkedAt:                  time.Now(),
		generation:                playbackGeneration,
		playbackContext:           playbackContext,
		cancelPlayback:            cancelPlayback,
		playbackInputs:            playbackInputs,
		playbackWorkers:           playbackWorkers,
		playbackMagnets:           playbackMagnets,
		activeLinks:               activeLinks,
		activeMagnetProvenance:    activeMagnetProvenance,
		catalogIdentity:           currentCatalogIdentity,
		requestedEpisode:          requestedEpisode,
		activeTitle:               currentActiveTitle,
		skipMALID:                 currentSkipMALID,
		skipEpisode:               currentSkipEpisode,
		mixQualities:              currentMixQualities,
		mixAudios:                 currentMixAudios,
		mixSubs:                   currentMixSubs,
		externalSubtitles:         externalSubtitles,
		probedStreams:             probedStreams,
		probedFormats:             probedFormats,
		probedSidecars:            probedSidecars,
		selectedAudioCandidates:   selectedAudioCandidates,
		selectedAudioPolicy:       selectedAudioPolicy,
		audioSelectionFrozen:      audioSelectionFrozen,
		playbackDiscoveryComplete: playbackDiscoveryComplete,
		mediaSources:              msCopy,
		variantRuntimes:           vrCopy,
		parkedTimelines:           parkedPlaybackTimelines,
		playbackSession:           currentPlaybackSession,
		sessionWorkID:             currentSessionWorkID,
		sessionEpisodeID:          currentSessionEpisodeID,
		sessionEpisodeNum:         currentSessionEpisodeNum,
		accountPlaybackProfile:    currentAccountPlaybackProfile,
		workPlaybackProfile:       currentWorkPlaybackProfile,
		trackBuffers:              detachTrackBufferCacheSnapshot(),
	}

	// Detach ownership from active globals so a subsequent resetPlaybackLocked()
	// starts a fresh generation without tearing down the parked episode.
	currentEpisodeKey = ""
	cancelPlayback = nil
	playbackContext = context.Background()
	continuousPlaybackContext = nil
	continuousPlaybackParent = nil
	cancelContinuousPlayback = nil
	playbackInputs = nil
	playbackWorkers = &sync.WaitGroup{}
	playbackMagnets = nil
	activeLinks = nil
	activeMagnetProvenance = nil
	parkedPlaybackTimelines = nil
	externalSubtitles = nil
	probedStreams = map[string][]ffprobeStream{}
	probedFormats = map[string]ffprobeOutput{}
	probedSidecars = map[string][]string{}
	selectedAudioCandidates = nil
	selectedAudioPolicy = AudioPolicy{}
	audioSelectionFrozen = false
	currentMixQualities = nil
	currentMixAudios = nil
	currentMixSubs = nil

	// Replace any older parked entry for the same episodeKey.
	kept := parkedEpisodeSessions[:0]
	for _, existing := range parkedEpisodeSessions {
		if existing != nil && existing.episodeKey == session.episodeKey {
			retireParkedEpisodeSessionLocked(existing)
			continue
		}
		kept = append(kept, existing)
	}
	parkedEpisodeSessions = append(kept, session)
	pruneParkedEpisodeSessionsLocked()

	appendLog(fmt.Sprintf("[SessionMemory] Parked episode epKey=%s gen=%d timelines=%d parkedCount=%d", session.episodeKey, session.generation, len(session.parkedTimelines), len(parkedEpisodeSessions)))
	return true
}

// Caller holds swarmMu. Restores a parked episode session for epKey if present
// and alive, parking the currently active episode in its place.
func restoreParkedEpisodeSessionLocked(epKey string) bool {
	if epKey == "" {
		return false
	}
	pruneParkedEpisodeSessionsLocked()
	matchIdx := -1
	for i, session := range parkedEpisodeSessions {
		if session != nil && session.episodeKey == epKey {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		return false
	}
	session := parkedEpisodeSessions[matchIdx]
	parkedEpisodeSessions = append(parkedEpisodeSessions[:matchIdx:matchIdx], parkedEpisodeSessions[matchIdx+1:]...)

	// Park the currently active episode before swapping in the restored one.
	if currentEpisodeKey != "" && currentEpisodeKey != epKey {
		parkActiveEpisodeSessionLocked()
	}

	// Restore snapshotted state into active globals.
	currentEpisodeKey = session.episodeKey
	playbackGeneration = session.generation
	playbackContext = session.playbackContext
	cancelPlayback = session.cancelPlayback
	continuousPlaybackContext, cancelContinuousPlayback = context.WithCancel(playbackContext)
	continuousPlaybackParent = playbackContext
	playbackInputs = session.playbackInputs
	playbackWorkers = session.playbackWorkers
	playbackMagnets = session.playbackMagnets
	activeLinks = session.activeLinks
	activeMagnetProvenance = session.activeMagnetProvenance
	currentCatalogIdentity = session.catalogIdentity
	requestedEpisode = session.requestedEpisode
	currentActiveTitle = session.activeTitle
	currentSkipMALID = session.skipMALID
	currentSkipEpisode = session.skipEpisode
	currentMixQualities = session.mixQualities
	currentMixAudios = session.mixAudios
	currentMixSubs = session.mixSubs
	externalSubtitles = session.externalSubtitles
	probedStreams = session.probedStreams
	probedFormats = session.probedFormats
	probedSidecars = session.probedSidecars
	selectedAudioCandidates = session.selectedAudioCandidates
	selectedAudioPolicy = session.selectedAudioPolicy
	audioSelectionFrozen = session.audioSelectionFrozen
	playbackDiscoveryComplete = session.playbackDiscoveryComplete
	playbackInventoryScanning = false
	parkedPlaybackTimelines = session.parkedTimelines
	currentPlaybackSession = session.playbackSession
	currentSessionWorkID = session.sessionWorkID
	currentSessionEpisodeID = session.sessionEpisodeID
	currentSessionEpisodeNum = session.sessionEpisodeNum
	currentAccountPlaybackProfile = session.accountPlaybackProfile
	currentWorkPlaybackProfile = session.workPlaybackProfile
	sessionPreparationStarted = false

	mediaSourceMu.Lock()
	mediaSources = session.mediaSources
	mediaSourceMu.Unlock()

	variantMu.Lock()
	variantRuntimes = session.variantRuntimes
	variantMu.Unlock()

	restoreTrackBufferCacheSnapshot(session.trackBuffers)

	appendLog(fmt.Sprintf("[SessionMemory] Restored parked episode epKey=%s gen=%d timelines=%d parkedRemaining=%d", session.episodeKey, session.generation, len(parkedPlaybackTimelines), len(parkedEpisodeSessions)))
	return true
}
