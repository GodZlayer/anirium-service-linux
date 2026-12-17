package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
)

type wsAutoStartOptions struct {
	Enabled          bool
	PreferredQuality string
	PreferredAudio   string
	ResumePosition   float64
}

type playbackPrepareOutcome struct {
	StatusCode int
	Body       map[string]interface{}
	Rejection  *serviceAuthRejection
	Ticket     string
	PlainError string
}

var (
	playbackInventoryScanning     bool // protected by swarmMu
	activeMagnetProvenance        map[string]magnetProvenance
	currentAccountPlaybackProfile AccountPlaybackProfile
	currentWorkPlaybackProfile    WorkPlaybackProfile
	currentSessionToken           string
	currentSessionDeviceID        string
	currentSessionWorkID          string
	currentSessionEpisodeID       string
	currentSessionEpisodeNum      int
	currentSessionStartedAt       time.Time
	winningPathReportedKey        string
	winningPathTrackStartAt       time.Time
	winningPathTrackKey           string
)

type wsSubtitlePayload struct {
	RequestID   string  `json:"requestId,omitempty"`
	TrackID     string  `json:"trackId"`
	BlockStart  float64 `json:"blockStart"`
	Offset      float64 `json:"offset"`
	CoverageEnd float64 `json:"coverageEnd,omitempty"`
	Partial     bool    `json:"partial"`
	Complete    bool    `json:"complete"`
	Prefetch    bool    `json:"prefetch,omitempty"`
	Alignment   string  `json:"alignment"`
	VTT         string  `json:"vtt"`
}

func executePlaybackPrepare(ctx context.Context, input PlaybackPrepareRequest, autoStart *wsAutoStartOptions) playbackPrepareOutcome {
	authorization, rejection := validateServiceTokenDetailed(input.Token, input.DeviceID)
	if rejection == nil && strings.TrimSpace(authorization.PlayerSessionID) == "" {
		rejection = &serviceAuthRejection{status: http.StatusUnauthorized, reason: "player_instance_required"}
	}
	if rejection != nil {
		return playbackPrepareOutcome{StatusCode: rejection.status, Rejection: rejection}
	}
	if input.WorkID == "" {
		return playbackPrepareOutcome{StatusCode: http.StatusUnprocessableEntity,
			Body: map[string]interface{}{"status": "context_unavailable", "reason": "catalog_identity_required"}}
	}
	input, identityRejection := resolveCatalogPlaybackContext(ctx, input, authorization)
	if identityRejection != nil {
		return playbackPrepareOutcome{
			StatusCode: identityRejection.status,
			Body:       map[string]interface{}{"status": "context_unavailable", "reason": identityRejection.reason},
		}
	}
	effectiveResumePosition := input.ResumePositionSeconds
	if autoStart != nil {
		if autoStart.ResumePosition <= 0 && input.ResumePositionSeconds > 0 {
			autoStart.ResumePosition = input.ResumePositionSeconds
		}
		if autoStart.ResumePosition > 0 {
			effectiveResumePosition = autoStart.ResumePosition
		}
	}
	if input.VirtualEpisode {
		input = enrichAbsoluteEpisode(ctx, input)
		if !input.VirtualEpisodeVerified {
			return playbackPrepareOutcome{StatusCode: http.StatusServiceUnavailable,
				Body: map[string]interface{}{"status": "context_unavailable", "reason": "episode_identity_unverified"}}
		}
	}
	input.AuthorizedAddonIDs = authorization.AuthorizedAddonIDs
	input.AccountProviderServers = accountProviderServers(authorization)
	if input.AccountPlaybackProfile.PrimaryAudioLang == "" && input.AccountPlaybackProfile.PrimarySubLang == "" && len(input.AccountPlaybackProfile.Tier0Addons) == 0 {
		input.AccountPlaybackProfile = authorization.AccountPlaybackProfile
	}
	input.ManifestSnapshots = newProviderSnapshotStore()
	var playbackLanguages []SiteLanguageSpec
	if len(authorization.SiteLanguages) > 0 {
		if sanitized, err := sanitizeSiteLanguages(authorization.SiteLanguages); err == nil && len(sanitized) > 0 {
			playbackLanguages = sanitized
		}
	} else if len(input.SiteLanguages) > 0 {
		playbackLanguages = append([]SiteLanguageSpec(nil), input.SiteLanguages...)
	}
	preparePlaybackMu.Lock()
	defer preparePlaybackMu.Unlock()
	if playbackShuttingDown {
		return playbackPrepareOutcome{
			StatusCode: http.StatusServiceUnavailable,
			Body:       map[string]interface{}{"status": "service_shutting_down"},
		}
	}
	if !mediaToolsAvailable() {
		return playbackPrepareOutcome{
			StatusCode: http.StatusServiceUnavailable,
			Body:       map[string]interface{}{"status": "media_tools_missing", "reason": "ffmpeg_and_ffprobe_required"},
		}
	}
	if ctx.Err() != nil {
		return playbackPrepareOutcome{}
	}
	providerMu.RLock()
	localProviders := append([]ProviderServer(nil), providerServers...)
	providerMu.RUnlock()
	initialProviders := mergeAccountProviderServers(localProviders, input.AccountProviderServers)
	epKey := scopedEpisodeCacheKey(resolveEpisodeCacheKey(input), authorization.AccountID, input.AuthorizedAddonIDs, initialProviders)
	if input.NumberingConflict {
		epKey = ""
	}
	providerScope := scopedEpisodeCacheKey("provider-scope", authorization.AccountID, input.AuthorizedAddonIDs, initialProviders)
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		swarmMu.Lock()
		if epKey != "" && epKey != currentEpisodeKey {
			restoreParkedEpisodeSessionLocked(epKey)
		}
		canReuse := playbackContext != nil && playbackContext.Err() == nil && len(activeLinks) > 0 && epKey != "" && epKey == currentEpisodeKey
		existingGen := playbackGeneration
		existingSources := len(activeLinks)
		existingIdentity := currentCatalogIdentity
		existingReady := len(currentMixQualities) > 0
		qualitiesCopy := append([]string(nil), currentMixQualities...)
		audioCandidatesCopy := append([]AudioCandidate(nil), selectedAudioCandidates...)
		episodeDuration := playbackEpisodeDurationLocked()
		swarmMu.Unlock()
		if canReuse {
			ticket, ticketErr := issuePlaybackGrant(input.Token, input.DeviceID, authorization.AccountID, authorization.PlayerSessionID)
			if ticketErr == nil {
				slot := globalSessionManager.CreateOrReplace(authorization.PlayerSessionID, ticket, existingGen)
				slot.mu.Lock()
				slot.CatalogIdentity = existingIdentity
				slot.mu.Unlock()
				appendLog(fmt.Sprintf("Playback prepare reused active session gen=%d epKey=%s sources=%d ready=%t", existingGen, epKey, existingSources, existingReady))
				var reusedWindowPayload map[string]interface{}
				if autoStart != nil && autoStart.Enabled && existingReady {
					targetPos := 0.0
					if isFiniteWindowPosition(autoStart.ResumePosition) && autoStart.ResumePosition > 2 {
						pos := math.Floor(autoStart.ResumePosition/4) * 4
						if episodeDuration > 8 && pos >= episodeDuration-4 {
							pos = math.Floor(math.Max(0, episodeDuration-8)/4) * 4
						}
						if pos >= 0 {
							targetPos = pos
						}
					}
					ordered := selectVariantQualities(qualitiesCopy)
					if len(ordered) > 0 {
						chosenQuality := selectStartupQuality(ordered)
						if chosenQuality == "" {
							chosenQuality = ordered[0]
						}
						if autoStart.PreferredQuality != "" && containsString(ordered, autoStart.PreferredQuality) {
							chosenQuality = autoStart.PreferredQuality
						}
						chosenAudio := ""
						if len(audioCandidatesCopy) > 0 {
							chosenAudio = audioCandidatesCopy[0].Language
							for _, candidate := range audioCandidatesCopy {
								if candidate.Language == "jpn" {
									chosenAudio = "jpn"
								}
							}
							if autoStart.PreferredAudio != "" {
								for _, candidate := range audioCandidatesCopy {
									if candidate.Language == autoStart.PreferredAudio {
										chosenAudio = candidate.Language
										break
									}
								}
							}
						}
						swarmMu.Lock()
						tlStart, minRetained, cachedEnd, hasReadyTL := activeContinuousWindowRangeLocked()
						sameMedia := currentPlaybackWindow != nil && currentPlaybackWindow.ctx.Err() == nil &&
							currentPlaybackWindow.Quality == chosenQuality &&
							(currentPlaybackWindow.Audio == "" || chosenAudio == "" || currentPlaybackWindow.Audio == chosenAudio)
						coversTarget := sameMedia && hasReadyTL && targetPos >= minRetained-0.05 && targetPos < cachedEnd-0.5
						if !coversTarget && sameMedia && currentPlaybackWindow.Status == "preparing" && math.Abs(currentPlaybackWindow.Start-targetPos) < 0.05 {
							coversTarget = true
						}
						if !coversTarget {
							if restoreParkedPlaybackTimelineLocked(chosenQuality, chosenAudio, targetPos) {
								coversTarget = true
								tlStart, minRetained, cachedEnd, hasReadyTL = activeContinuousWindowRangeLocked()
							}
						}
						if coversTarget && currentPlaybackWindow != nil && currentPlaybackWindow.Status == "ready" {
							reusedWindowPayload = map[string]interface{}{
								"windowId":              currentPlaybackWindow.ID,
								"playlistUrl":           currentPlaybackWindow.PlaylistURL,
								"continuousPlaylistUrl": currentPlaybackWindow.ContinuousPlaylistURL,
								"quality":               currentPlaybackWindow.Quality,
								"start":                 targetPos,
								"timelineStart":         tlStart,
								"minRetainedStart":      minRetained,
								"cachedEnd":             cachedEnd,
								"status":                currentPlaybackWindow.Status,
								"reusedTimeline":        true,
							}
							startSessionPreparationLocked()
							wakeSessionPreparation()
						}
						swarmMu.Unlock()
						if reusedWindowPayload != nil {
							go func(payload map[string]interface{}) {
								broadcastWSEvent("window_ready", payload)
							}(reusedWindowPayload)
						}
						if !coversTarget {
							go func(gen uint64, q, a string, startPos float64) {
								preparePlaybackMu.Lock()
								defer preparePlaybackMu.Unlock()
								swarmMu.Lock()
								if playbackShuttingDown || gen != playbackGeneration || playbackContext.Err() != nil || !containsString(selectVariantQualities(currentMixQualities), q) {
									swarmMu.Unlock()
									return
								}
								applied := applyPlaybackSessionCommandLocked(playbackSessionCommand{
									Action:        "seek",
									Quality:       q,
									Audio:         a,
									Position:      startPos,
									Playing:       true,
									BufferSeconds: 30,
								})
								swarmMu.Unlock()
								if applied && requestPlaybackWindow(q, startPos) {
									swarmMu.Lock()
									startSessionPreparationLocked()
									swarmMu.Unlock()
									wakeSessionPreparation()
								}
							}(existingGen, chosenQuality, chosenAudio, targetPos)
						}
					}
				}
				broadcastStartupTelemetry()
				if existingReady {
					broadcastWSEvent("manifest", buildCurrentManifest())
				}
				status := "preparing"
				if existingReady {
					status = "ready"
				}
				body := map[string]interface{}{
					"success":               true,
					"status":                status,
					"reusedSession":         true,
					"sessionId":             slot.ID,
					"sources":               existingSources,
					"playbackTicket":        ticket,
					"providerStatus":        input.ManifestSnapshots.statusByID(),
					"catalogIdentity":       existingIdentity,
					"resumePositionSeconds": effectiveResumePosition,
				}
				if reusedWindowPayload != nil {
					body["window"] = reusedWindowPayload
				}
				return playbackPrepareOutcome{
					StatusCode: http.StatusOK,
					Ticket:     ticket,
					Body:       body,
				}
			}
		}
	}
	var cachedMagnets []string
	var unverifiedCachedMagnets []string
	var cachedExtSubs []ProviderSubtitle
	hasPreferredMagnets := false
	var preferredCachedMagnets []string
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && epKey != "" {
		if ordered, cachedHints, extSubs, ok := globalEpisodeStorage.orderedMagnetsForEpisode(epKey); ok && len(ordered) > 0 {
			cachedMagnets = ordered
			cachedExtSubs = extSubs
			registerSourceAudioHints(cachedHints)
			preferredCachedMagnets = globalEpisodeStorage.preferredMagnetsForEpisode(epKey)
			hasPreferredMagnets = len(preferredCachedMagnets) > 0
			_, entry, _ := globalEpisodeStorage.lookup(epKey)
			relDir := ""
			subCount := 0
			if entry != nil {
				relDir = entry.RelDir
				subCount = entry.SubtitleCount
			}
			appendLog(fmt.Sprintf("[EpisodeCache] HIT dir=%s magnets=%d preferred=%t hints=%d extSubs=%d subs=%d", relDir, len(cachedMagnets), hasPreferredMagnets, len(cachedHints), len(cachedExtSubs), subCount))
		} else {
			cachedMagnets = globalEpisodeStorage.filterEpisodeConflicts(epKey, globalEpisodeRetention.loadEpisodeMagnets(epKey))
			if len(cachedMagnets) == 0 && input.CatalogIdentity.WorkID != "" {
				workMags := globalEpisodeStorage.filterEpisodeConflicts(epKey, globalEpisodeStorage.workWinningMagnets(input.CatalogIdentity.WorkID, input.Season))
				if len(workMags) > 0 {
					cachedMagnets = workMags
					preferredCachedMagnets = append([]string(nil), workMags...)
					appendLog(fmt.Sprintf("[EpisodeCache] WORK-HISTORY HIT work=%s s=%d e=%d magnets=%d", input.CatalogIdentity.WorkID, input.Season, input.Episode, len(workMags)))
				}
			}
			if len(cachedMagnets) > 0 && len(preferredCachedMagnets) == 0 {
				appendLog(fmt.Sprintf("[EpisodeCache] HIT legacy magnets=%d for %s", len(cachedMagnets), epKey))
			} else if len(cachedMagnets) == 0 {
				appendLog(fmt.Sprintf("[EpisodeCache] MISS key=%s title=%q s=%d e=%d (searching providers)", epKey, input.Title, input.Season, input.Episode))
			}
		}
	}
	cachedMagnets, unverifiedCachedMagnets = splitCachedPlaybackSources(cachedMagnets, preferredCachedMagnets)
	hasPreferredMagnets = len(cachedMagnets) > 0
	unverifiedCachedMagnets = inspectUnverifiedCachedMagnets(unverifiedCachedMagnets)
	if len(unverifiedCachedMagnets) > 0 {
		appendLog(fmt.Sprintf("[EpisodeCache] %d unverified cached magnets retained as alternatives; refreshing providers", len(unverifiedCachedMagnets)))
	}
	var results []ProviderSearchResult
	var providerSubtitles []ProviderSubtitle
	if len(cachedExtSubs) > 0 {
		providerSubtitles = append(providerSubtitles, cachedExtSubs...)
	}
	asyncSubtitles := !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1"
	hasLocalDiskCache := false
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && epKey != "" {
		if _, _, ok := globalEpisodeStorage.cachedMuxedInventory(epKey); ok {
			hasLocalDiskCache = true
		}
	}
	if !hasLocalDiskCache {
		titlesInput, numberingInput := input, input
		var enrichment sync.WaitGroup
		enrichment.Add(2)
		go func() { defer enrichment.Done(); titlesInput = enrichPlaybackTitlesFromMAL(ctx, titlesInput) }()
		go func() { defer enrichment.Done(); numberingInput = enrichAbsoluteEpisode(ctx, numberingInput) }()
		enrichment.Wait()
		input = titlesInput
		input.AbsoluteEpisode = numberingInput.AbsoluteEpisode
		input.MappedSeason, input.MappedEpisode = numberingInput.MappedSeason, numberingInput.MappedEpisode
	}
	var searchWg sync.WaitGroup
	if len(cachedMagnets) == 0 {
		searchWg.Add(1)
		go func() {
			defer searchWg.Done()
			results = searchProviderServers(input, ctx)
		}()
	}
	if !asyncSubtitles {
		searchWg.Add(1)
		go func() {
			defer searchWg.Done()
			providerSubtitles = searchSubtitleProviders(input, ctx)
			if len(providerSubtitles) > 0 {
				globalMeshHub.PublishSubtitleLinks(input.MALID, input.Episode, providerSubtitles)
			}
		}()
	}
	searchWg.Wait()
	for _, magnet := range unverifiedCachedMagnets {
		results = append(results, ProviderSearchResult{Magnet: magnet})
	}
	if len(cachedMagnets) == 0 {
		appendLog(fmt.Sprintf("Playback provider search sources=%d subs=%d async_subs=%t status=%v", len(results), len(providerSubtitles), asyncSubtitles, input.ManifestSnapshots.statusByID()))
	} else {
		appendLog(fmt.Sprintf("Playback subtitle search (cached magnets) subs=%d async_subs=%t", len(providerSubtitles), asyncSubtitles))
	}
	if ctx.Err() != nil {
		return playbackPrepareOutcome{}
	}
	rechecked, recheckRejection := validateServiceTokenDetailed(input.Token, input.DeviceID)
	if recheckRejection != nil {
		return playbackPrepareOutcome{StatusCode: recheckRejection.status, Rejection: recheckRejection}
	}
	if mismatch := recheckPrepareAuthorization(authorization, rechecked); mismatch != nil {
		return playbackPrepareOutcome{StatusCode: mismatch.status, Rejection: mismatch}
	}
	recheckedScope := scopedEpisodeCacheKey("provider-scope", rechecked.AccountID, rechecked.AuthorizedAddonIDs, mergeAccountProviderServers(localProviders, accountProviderServers(rechecked)))
	if providerScope == "" || providerScope != recheckedScope {
		return playbackPrepareOutcome{StatusCode: http.StatusForbidden, Rejection: &serviceAuthRejection{status: http.StatusForbidden, reason: "provider_authorization_changed"}}
	}
	if ctx.Err() != nil {
		return playbackPrepareOutcome{}
	}
	magnets := cachedMagnets
	if len(magnets) > 0 {
		magnets = append(magnets, unverifiedCachedMagnets...)
	}
	var provenance map[string]magnetProvenance
	if len(magnets) == 0 {
		var audioHints map[string]string
		var prov map[string]magnetProvenance
		var conflicts []string
		magnets, audioHints, prov, conflicts = initialPlaybackSearch(results)
		if len(conflicts) > 0 && epKey != "" && !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
			globalEpisodeStorage.ensureEpisodeDir(epKey, input.Title, input.CatalogIdentity.WorkID, input.Season, input.Episode, input.CatalogIdentity.EpisodeID)
			globalEpisodeStorage.quarantineEpisodeHashes(epKey, conflicts)
		}
		targetAudio := input.WorkPlaybackProfile.AudioLang
		if targetAudio == "" {
			targetAudio = input.AccountPlaybackProfile.PrimaryAudioLang
		}
		secondaryAudio := input.WorkPlaybackProfile.FallbackAudioLang
		if secondaryAudio == "" {
			secondaryAudio = input.AccountPlaybackProfile.SecondaryAudioLang
		}
		targetSub := input.WorkPlaybackProfile.SubLang
		if targetSub == "" {
			targetSub = input.AccountPlaybackProfile.PrimarySubLang
		}
		secondarySub := input.WorkPlaybackProfile.SecondarySubLang
		if secondarySub == "" {
			secondarySub = input.AccountPlaybackProfile.SecondarySubLang
		}
		workKey := input.CatalogIdentity.WorkID
		if workKey == "" {
			workKey = input.WorkID
		}
		provenance = prov
		if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && len(magnets) > 1 {
			magnets = globalPatternQuality.RankCandidateMagnetsWithSecondary(magnets, prov, targetAudio, secondaryAudio, targetSub, secondarySub, workKey)
			magnets = globalSessionAffinity.RankMagnetsForWork(workKey, input.Title, magnets, prov)
		}
		registerSourceAudioHints(audioHints)
		if persistable := onlyTorrentMagnets(magnets); len(persistable) > 0 && epKey != "" && !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
			go globalEpisodeRetention.saveEpisodeMagnets(epKey, persistable)
			globalEpisodeStorage.recordMagnets(epKey, input.Title, input.CatalogIdentity.WorkID, input.Season, input.Episode, input.CatalogIdentity.EpisodeID, persistable)
			if len(audioHints) > 0 {
				globalEpisodeStorage.recordAudioHints(epKey, audioHints)
			}
		}
	} else if epKey != "" && !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		globalEpisodeStorage.ensureEpisodeDir(epKey, input.Title, input.CatalogIdentity.WorkID, input.Season, input.Episode, input.CatalogIdentity.EpisodeID)
	}
	if len(magnets) == 0 {
		swarmMu.Lock()
		retiredPrevious := playbackGeneration > 0 && (epKey == "" || epKey != currentEpisodeKey)
		if retiredPrevious {
			requestedEpisode = episodeContextForPrepare(input)
			resetPlaybackLocked()
			externalSubtitles = nil
			currentSessionToken, currentSessionDeviceID = "", ""
			currentSessionWorkID, currentSessionEpisodeID = "", ""
			currentSessionEpisodeNum = 0
		}
		swarmMu.Unlock()
		if retiredPrevious {
			broadcastStartupTelemetry()
		}
		return playbackPrepareOutcome{
			StatusCode: http.StatusOK,
			Body: map[string]interface{}{
				"success":         true,
				"status":          "no-sources",
				"sources":         0,
				"providerStatus":  input.ManifestSnapshots.statusByID(),
				"catalogIdentity": input.CatalogIdentity,
			},
		}
	}
	swarmMu.Lock()
	sameActiveEpisode := playbackGeneration > 0 && len(activeLinks) > 0 && epKey != "" && epKey == currentEpisodeKey
	if sameActiveEpisode {
		seenSub := make(map[string]bool, len(externalSubtitles))
		for _, s := range externalSubtitles {
			seenSub[s.URL] = true
		}
		for _, s := range providerSubtitles {
			if !seenSub[s.URL] {
				seenSub[s.URL] = true
				externalSubtitles = append(externalSubtitles, s)
			}
		}
		generation := playbackGeneration
		probeContext := playbackContext
		workers := playbackWorkers
		activeMagnetsCopy := append([]string(nil), playbackMagnets...)
		swarmMu.Unlock()
		ticket, ticketErr := issuePlaybackGrant(input.Token, input.DeviceID, authorization.AccountID, authorization.PlayerSessionID)
		if ticketErr != nil {
			return playbackPrepareOutcome{
				StatusCode: http.StatusInternalServerError,
				PlainError: "Playback credential unavailable",
			}
		}
		slot := globalSessionManager.CreateOrReplace(authorization.PlayerSessionID, ticket, generation)
		slot.mu.Lock()
		slot.CatalogIdentity = input.CatalogIdentity
		slot.mu.Unlock()
		if workers != nil && probeContext != nil {
			workers.Add(1)
			go func() {
				defer workers.Done()
				watchPlaybackAuthorization(probeContext, generation, ticket, 30*time.Second, activeMagnetsCopy...)
			}()
		}
		appendLog(fmt.Sprintf("[MultiSession] Reused active playback generation=%d for %s ep=%d (shared subs=%d)", generation, input.Title, input.Episode, len(externalSubtitles)))
		return playbackPrepareOutcome{
			StatusCode: http.StatusOK,
			Body: map[string]interface{}{
				"success":         true,
				"status":          "preparing",
				"sources":         len(activeMagnetsCopy),
				"playbackTicket":  ticket,
				"providerStatus":  input.ManifestSnapshots.statusByID(),
				"catalogIdentity": input.CatalogIdentity,
			},
		}
	}
	requestedEpisode = episodeContextForPrepare(input)
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && currentEpisodeKey != "" && epKey != currentEpisodeKey {
		parkActiveEpisodeSessionLocked()
	}
	if epKey == "" || epKey != currentEpisodeKey {
		externalSubtitles = nil
	}
	generation := resetPlaybackLocked()
	activeMagnetProvenance = provenance
	currentAccountPlaybackProfile = input.AccountPlaybackProfile
	currentWorkPlaybackProfile = input.WorkPlaybackProfile
	currentSessionToken = input.Token
	currentSessionDeviceID = input.DeviceID
	currentSessionWorkID = input.CatalogIdentity.WorkID
	if currentSessionWorkID == "" {
		currentSessionWorkID = input.WorkID
	}
	currentSessionEpisodeID = input.CatalogIdentity.EpisodeID
	if currentSessionEpisodeID == "" {
		currentSessionEpisodeID = input.EpisodeID
	}
	currentSessionEpisodeNum = input.Episode
	currentSessionStartedAt = time.Now()
	winningPathReportedKey = ""
	winningPathTrackKey = ""
	if len(playbackLanguages) > 0 {
		currentSiteLanguages = playbackLanguages
	}
	if input.ActiveLocale != "" {
		normalizedLocale := normalizeServiceLocale(input.ActiveLocale)
		if currentActiveLocale != normalizedLocale {
			currentActiveLocale = normalizedLocale
			refreshNativeWindowLocale()
		}
	}
	playbackInventoryScanning = true
	currentCatalogIdentity = input.CatalogIdentity
	currentEpisodeKey = epKey
	probeContext := context.WithValue(playbackContext, episodeCacheContextKey{}, epKey)
	if len(providerSubtitles) > 0 {
		externalSubtitles = providerSubtitles
	}
	currentActiveTitle = input.Title
	currentMixQualities = []string{}
	currentMixAudios = []string{}
	currentMixSubs = []string{}
	activeLinks = append([]string(nil), magnets...)
	playbackMagnets = append([]string(nil), magnets...)
	workers := playbackWorkers
	workers.Add(1)
	subtitleCache := playbackInputs
	subtitleCatalog := subtitleTracksLocked()
	swarmMu.Unlock()
	broadcastStartupTelemetry()
	subtitleCache.bundle().startExtras(subtitleCatalog)
	ticket, ticketErr := issuePlaybackGrant(input.Token, input.DeviceID, authorization.AccountID, authorization.PlayerSessionID)
	if ticketErr != nil {
		workers.Done()
		return playbackPrepareOutcome{
			StatusCode: http.StatusInternalServerError,
			PlainError: "Playback credential unavailable",
		}
	}
	slot := globalSessionManager.CreateOrReplace(authorization.PlayerSessionID, ticket, generation)
	slot.mu.Lock()
	slot.CatalogIdentity = input.CatalogIdentity
	slot.mu.Unlock()
	// Monitora a autorização contínua da reprodução em segundo plano.
	workers.Add(1)
	go func() {
		defer workers.Done()
		watchPlaybackAuthorization(probeContext, generation, ticket, 30*time.Second, magnets...)
	}()
	if asyncSubtitles {
		workers.Add(1)
		go func(req PlaybackPrepareRequest, gen uint64, subCtx context.Context) {
			defer workers.Done()
			found := searchSubtitleProviders(req, subCtx)
			if len(found) == 0 || subCtx.Err() != nil {
				return
			}
			globalMeshHub.PublishSubtitleLinks(req.MALID, req.Episode, found)
			added := 0
			swarmMu.Lock()
			sameGen := gen == playbackGeneration
			if sameGen {
				seenSub := make(map[string]bool, len(externalSubtitles))
				for _, s := range externalSubtitles {
					seenSub[s.URL] = true
				}
				for _, s := range found {
					if !seenSub[s.URL] {
						seenSub[s.URL] = true
						externalSubtitles = append(externalSubtitles, s)
						added++
					}
				}
			}
			swarmMu.Unlock()
			if sameGen && added > 0 {
				if epKey != "" {
					go globalEpisodeStorage.recordExternalSubtitles(epKey, found)
				}
				appendLog(fmt.Sprintf("Async subtitle providers merged subs=%d", added))
				broadcastWSEvent("manifest", buildCurrentManifest())
			}
		}(input, generation, probeContext)
	}
	// Descobre fontes em paralelo e publica o manifesto assim que a primeira fonte responde.
	go func(sources []string) {
		defer workers.Done()
		firstTriggered := false
		triggerFirstReady := func() {
			swarmMu.Lock()
			if generation != playbackGeneration || len(currentMixQualities) == 0 || firstTriggered {
				swarmMu.Unlock()
				return
			}
			firstTriggered = true
			refreshAudioSelectionLocked()
			audioSelectionFrozen = true
			playbackDiscoveryComplete = true
			qualities := append([]string(nil), currentMixQualities...)
			audioCandidates := append([]AudioCandidate(nil), selectedAudioCandidates...)
			episodeDuration := playbackEpisodeDurationLocked()
			firstSubSource := ""
			for _, src := range activeLinks {
				if len(probedStreams[src]) > 0 {
					firstSubSource = src
					break
				}
			}
			swarmMu.Unlock()

			initialStart := 0.0
			resumeCandidate := 0.0
			if autoStart != nil && autoStart.Enabled && isFiniteWindowPosition(autoStart.ResumePosition) && autoStart.ResumePosition > 2 {
				resumeCandidate = autoStart.ResumePosition
			} else if isFiniteWindowPosition(effectiveResumePosition) && effectiveResumePosition > 2 {
				resumeCandidate = effectiveResumePosition
			}
			if resumeCandidate > 2 {
				pos := math.Floor(resumeCandidate/4) * 4
				if episodeDuration > 8 && pos >= episodeDuration-4 {
					pos = math.Floor(math.Max(0, episodeDuration-8)/4) * 4
				}
				if pos >= 0 {
					initialStart = pos
				}
			}

			if firstSubSource != "" && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				go prewarmPrioritySubtitles(probeContext, subtitleCache, firstSubSource, initialStart)
				go enrichSubtitlesByVideoHash(probeContext, generation, firstSubSource, input, subtitleCache)
			}
			broadcastWSEvent("manifest", buildCurrentManifest())

			if autoStart != nil && autoStart.Enabled && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				ordered := selectVariantQualities(qualities)
				if len(ordered) > 0 {
					chosenQuality := selectStartupQuality(ordered)
					if chosenQuality == "" {
						chosenQuality = ordered[0]
					}
					if autoStart.PreferredQuality != "" && containsString(ordered, autoStart.PreferredQuality) {
						chosenQuality = autoStart.PreferredQuality
					}
					// If no magnets are probed yet (instant disk-cache unlock) and the preferred
					// quality has no disk cache at initialStart, pick the highest quality that
					// DOES have disk cache at initialStart so playback starts immediately without stalling.
					if firstSubSource == "" && epKey != "" && globalEpisodeStorage.cachedContiguousAhead(epKey, chosenQuality, initialStart) < 4 {
						for _, candQ := range ordered {
							if globalEpisodeStorage.cachedContiguousAhead(epKey, candQ, initialStart) >= 4 {
								chosenQuality = candQ
								break
							}
						}
					}
					chosenAudio := ""
					if len(audioCandidates) > 0 {
						chosenAudio = audioCandidates[0].Language
						for _, candidate := range audioCandidates {
							if candidate.Language == "jpn" {
								chosenAudio = "jpn"
							}
						}
						if autoStart.PreferredAudio != "" {
							for _, candidate := range audioCandidates {
								if candidate.Language == autoStart.PreferredAudio {
									chosenAudio = candidate.Language
									break
								}
							}
						}
					}
					go func(gen uint64, q, a string, startPos float64) {
						preparePlaybackMu.Lock()
						defer preparePlaybackMu.Unlock()
						swarmMu.Lock()
						if playbackShuttingDown || gen != playbackGeneration || playbackContext.Err() != nil ||
							currentPlaybackWindow != nil || currentPlaybackSession.Revision != 0 || !containsString(currentMixQualities, q) {
							swarmMu.Unlock()
							return
						}
						if dur := playbackEpisodeDurationLocked(); dur > 0 && startPos >= dur {
							startPos = 0
						}
						applied := applyPlaybackSessionCommandLocked(playbackSessionCommand{
							Action:        "seek",
							Quality:       q,
							Audio:         a,
							Position:      startPos,
							Playing:       true,
							BufferSeconds: 30,
						})
						swarmMu.Unlock()
						if applied && requestPlaybackWindow(q, startPos) {
							swarmMu.Lock()
							startSessionPreparationLocked()
							swarmMu.Unlock()
							wakeSessionPreparation()
						}
					}(generation, chosenQuality, chosenAudio, initialStart)
				}
			}

			if os.Getenv("ANIRIUM_CONTINUOUS_BUFFER") != "1" && (autoStart == nil || !autoStart.Enabled) {
				for index, candidate := range audioCandidates {
					workers.Add(1)
					go func(c AudioCandidate, i int) { defer workers.Done(); buildAudioTrack(c, i, generation) }(candidate, index)
				}
				if startupQuality := selectStartupQuality(qualities); startupQuality != "" {
					requestVideoVariant(startupQuality, generation)
				}
			}
		}

		// Instant disk-cache fast path: if valid muxed HLS windows already exist
		// on disk in anirium-cache, hydrate qualities, audios, and cached subtitles
		// immediately (< 5ms) without requiring magnets to be probed first.
		if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && epKey != "" {
			if cachedQuals, cachedAudios, hasCache := globalEpisodeStorage.cachedMuxedInventory(epKey); hasCache {
				resumePos := 0.0
				prefQ := ""
				if autoStart != nil {
					if isFiniteWindowPosition(autoStart.ResumePosition) && autoStart.ResumePosition > 0 {
						resumePos = autoStart.ResumePosition
					}
					prefQ = autoStart.PreferredQuality
				}
				if resumePos <= 2 && isFiniteWindowPosition(effectiveResumePosition) && effectiveResumePosition > 2 {
					resumePos = effectiveResumePosition
				}
				cachedAhead := globalEpisodeStorage.cachedContiguousAhead(epKey, prefQ, resumePos)
				if cachedAhead < 60 && prefQ != "" {
					// Also check if any higher/lower cached quality covers >= 60s from resumePos.
					if anyAhead := globalEpisodeStorage.cachedContiguousAhead(epKey, "", resumePos); anyAhead > cachedAhead {
						cachedAhead = anyAhead
					}
				}
				cachedSubs := globalEpisodeStorage.loadSubtitles(epKey)
				subLangSet := map[string]bool{}
				cachedSubLangs := make([]string, 0)
				for _, sb := range cachedSubs {
					lang := canonicalLanguage(sb.Language)
					if lang != "" && !subLangSet[lang] {
						subLangSet[lang] = true
						cachedSubLangs = append(cachedSubLangs, lang)
					}
				}
				var diskSubTracks []SubtitleTrack
				if len(cachedSubs) > 0 && subtitleCache != nil {
					diskSubTracks = subtitleCache.bundle().hydrateDiskCachedSubtitles(generation, cachedSubs, magnets)
				}
				swarmMu.Lock()
				var instantSubTracks []SubtitleTrack
				if generation == playbackGeneration {
					if len(currentMixQualities) == 0 {
						currentMixQualities = cachedQuals
					}
					if len(currentMixAudios) == 0 {
						currentMixAudios = cachedAudios
					}
					if len(currentMixSubs) == 0 && len(cachedSubLangs) > 0 {
						currentMixSubs = cachedSubLangs
					}
					if len(diskSubTracks) > 0 {
						cachedDiskSubtitleTracks = diskSubTracks
					}
					instantSubTracks = subtitleTracksLocked()
				}
				swarmMu.Unlock()
				if len(instantSubTracks) > 0 && subtitleCache != nil {
					subtitleCache.bundle().startExtras(instantSubTracks)
				}
				appendLog(fmt.Sprintf("[EpisodeCache] Instant muxed playback unlocked ep=%s ahead=%.1fs qualities=%v audios=%v subs=%v", epKey, cachedAhead, cachedQuals, cachedAudios, cachedSubLangs))
				if cachedAhead >= 60 || cachedAhead > 0 {
					triggerFirstReady()
				}
			}
		}

		var discoveryWg sync.WaitGroup
		discoveryWg.Add(1)
		go func() {
			defer discoveryWg.Done()
			discoverPlaybackInventory(probeContext, sources, generation, triggerFirstReady)
		}()
		if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && probeContext.Err() == nil {
			discoveryWg.Add(1)
			go func() {
				defer discoveryWg.Done()
				if hasPreferredMagnets {
					timer := time.NewTimer(12 * time.Second)
					select {
					case <-timer.C:
					case <-probeContext.Done():
						timer.Stop()
						return
					}
					swarmMu.RLock()
					generationChanged := generation != playbackGeneration
					swarmMu.RUnlock()
					if generationChanged {
						return
					}
				}
				refreshCtx, cancelRefresh := context.WithCancel(context.WithValue(probeContext, exhaustiveProviderSearchKey{}, true))
				freshResults := searchProviderServers(input, refreshCtx)
				cancelRefresh()
				if probeContext.Err() != nil || len(freshResults) == 0 {
					return
				}
				refreshAuthorization, rejection := validateServiceTokenDetailed(input.Token, input.DeviceID)
				if rejection != nil || recheckPrepareAuthorization(authorization, refreshAuthorization) != nil {
					return
				}
				providerMu.RLock()
				currentLocalProviders := append([]ProviderServer(nil), providerServers...)
				providerMu.RUnlock()
				refreshScope := scopedEpisodeCacheKey("provider-scope", refreshAuthorization.AccountID, refreshAuthorization.AuthorizedAddonIDs, mergeAccountProviderServers(currentLocalProviders, accountProviderServers(refreshAuthorization)))
				if refreshScope == "" || refreshScope != providerScope || probeContext.Err() != nil {
					return
				}
				freshSources, freshHints, freshProvenance, conflicts := reconcilePlaybackSearch(sources, freshResults)
				freshSources = append(freshSources, inspectableConflictingMagnets(sources, freshResults, conflicts)...)
				swarmMu.Lock()
				if generation != playbackGeneration || probeContext.Err() != nil {
					swarmMu.Unlock()
					return
				}
				if activeMagnetProvenance == nil {
					activeMagnetProvenance = make(map[string]magnetProvenance)
				}
				for hash, origin := range freshProvenance {
					activeMagnetProvenance[hash] = mergeMagnetProvenance(activeMagnetProvenance[hash], origin)
				}
				swarmMu.Unlock()
				if len(conflicts) > 0 {
					globalEpisodeStorage.ensureEpisodeDir(epKey, input.Title, input.CatalogIdentity.WorkID, input.Season, input.Episode, input.CatalogIdentity.EpisodeID)
					globalEpisodeStorage.quarantineEpisodeHashes(epKey, conflicts)
				}
				for _, magnet := range existingTorrentDiscoveryHints(sources, freshSources) {
					if probeContext.Err() != nil {
						return
					}
					if _, err := addPlaybackTorrent(probeContext, nil, magnet); err != nil {
						appendLog("Playback could not merge late torrent discovery hints")
					}
				}
				registerSourceAudioHints(freshHints)
				if len(freshHints) > 0 && epKey != "" {
					go globalEpisodeStorage.recordAudioHints(epKey, freshHints)
				}
				existingSet := make(map[string]bool, len(sources))
				for _, s := range sources {
					existingSet[magnetStorageKey(s)] = true
				}
				newSources := []string{}
				for _, s := range freshSources {
					key := magnetStorageKey(s)
					if key != "" && !existingSet[key] {
						existingSet[key] = true
						newSources = append(newSources, s)
					}
				}
				if len(newSources) > 0 && probeContext.Err() == nil {
					swarmMu.Lock()
					if generation != playbackGeneration || probeContext.Err() != nil {
						swarmMu.Unlock()
						return
					}
					addPlaybackMagnetsLocked(newSources)
					swarmMu.Unlock()
					if persistable := onlyTorrentMagnets(append(append([]string(nil), sources...), newSources...)); len(persistable) > 0 && epKey != "" {
						go globalEpisodeRetention.saveEpisodeMagnets(epKey, persistable)
						go globalEpisodeStorage.recordMagnets(epKey, input.Title, input.CatalogIdentity.WorkID, input.Season, input.Episode, input.CatalogIdentity.EpisodeID, persistable)
					}
					discoverPlaybackInventory(probeContext, newSources, generation, triggerFirstReady)
				}
			}()
		}
		discoveryWg.Wait()
		swarmMu.Lock()
		if generation != playbackGeneration {
			swarmMu.Unlock()
			return
		}
		freezeCompatibleSourceSetLocked()
		if os.Getenv("ANIRIUM_E2E_CHILD") == "1" || len(activeLinks) > 1 {
			releaseExcludedSourceTorrentsLocked()
		}
		refreshAudioSelectionLocked()
		audioSelectionFrozen = true
		playbackDiscoveryComplete = true
		playbackInventoryScanning = false
		qualities := append([]string(nil), currentMixQualities...)
		audioCandidates := append([]AudioCandidate(nil), selectedAudioCandidates...)
		swarmMu.Unlock()
		broadcastStartupTelemetry()
		broadcastWSEvent("manifest", buildCurrentManifest())
		// Em modo contínuo ou windowed autoStart a janela inicial já é gerada sob demanda.
		if os.Getenv("ANIRIUM_CONTINUOUS_BUFFER") == "1" || (autoStart != nil && autoStart.Enabled) {
			return
		}
		for index, candidate := range audioCandidates {
			workers.Add(1)
			go func(c AudioCandidate, i int) { defer workers.Done(); buildAudioTrack(c, i, generation) }(candidate, index)
		}
		if startupQuality := selectStartupQuality(qualities); startupQuality != "" {
			requestVideoVariant(startupQuality, generation)
		}
	}(append([]string(nil), magnets...))

	return playbackPrepareOutcome{
		StatusCode: http.StatusOK,
		Ticket:     ticket,
		Body: map[string]interface{}{
			"success":               true,
			"status":                "preparing",
			"localCacheHit":         len(cachedMagnets) > 0,
			"sessionId":             slot.ID,
			"sources":               len(magnets),
			"playbackTicket":        ticket,
			"providerStatus":        input.ManifestSnapshots.statusByID(),
			"catalogIdentity":       input.CatalogIdentity,
			"resumePositionSeconds": effectiveResumePosition,
		},
	}
}

func (c *wsClient) handleWSPrepare(cmd map[string]interface{}) {
	requestID, _ := cmd["requestId"].(string)
	autoStart, _ := cmd["autoStart"].(bool)
	preferredQuality, _ := cmd["preferredQuality"].(string)
	preferredAudio, _ := cmd["preferredAudio"].(string)
	resumePosition, _ := cmd["resumePosition"].(float64)

	allowedFields := []string{
		"workId", "episodeId", "malId", "episodeCount", "format",
		"videoId", "mediaType", "token", "deviceId", "title",
		"titleEnglish", "titleRomaji", "titleNative", "aliases",
		"season", "episode",
	}
	cleanPayload := map[string]interface{}{}
	for _, key := range allowedFields {
		if val, exists := cmd[key]; exists {
			cleanPayload[key] = val
		}
	}
	raw, marshalErr := json.Marshal(cleanPayload)
	if marshalErr != nil {
		c.sendEvent("prepare_result", map[string]interface{}{
			"requestId":  requestID,
			"ok":         false,
			"statusCode": http.StatusBadRequest,
			"reason":     "invalid_payload",
		})
		return
	}
	input, inputErr := decodePlaybackPrepare(bytes.NewReader(raw))
	if inputErr != nil {
		c.sendEvent("prepare_result", map[string]interface{}{
			"requestId":  requestID,
			"ok":         false,
			"statusCode": http.StatusBadRequest,
			"reason":     "invalid_payload",
		})
		return
	}

	reqCtx := c.ctx
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	outcome := executePlaybackPrepare(reqCtx, input, &wsAutoStartOptions{
		Enabled:          autoStart,
		PreferredQuality: preferredQuality,
		PreferredAudio:   preferredAudio,
		ResumePosition:   resumePosition,
	})
	if outcome.Ticket != "" {
		c.setAuthorizedTicket(outcome.Ticket)
	}
	if sid, ok := outcome.Body["sessionId"].(string); ok && strings.TrimSpace(sid) != "" {
		c.setSessionID(sid)
	}
	if outcome.Rejection != nil {
		c.sendEvent("prepare_result", map[string]interface{}{
			"requestId":  requestID,
			"ok":         false,
			"statusCode": outcome.Rejection.status,
			"reason":     outcome.Rejection.reason,
		})
		return
	}
	resp := map[string]interface{}{
		"requestId":  requestID,
		"ok":         outcome.StatusCode >= 200 && outcome.StatusCode < 300,
		"statusCode": outcome.StatusCode,
	}
	if outcome.PlainError != "" {
		resp["reason"] = outcome.PlainError
	}
	for key, val := range outcome.Body {
		resp[key] = val
	}
	c.sendEvent("prepare_result", resp)
	if reused, _ := outcome.Body["reusedSession"].(bool); reused {
		swarmMu.RLock()
		hasReady := len(currentMixQualities) > 0
		inputs := playbackInputs
		var readyWinPayload map[string]interface{}
		if currentPlaybackWindow != nil && currentPlaybackWindow.ctx.Err() == nil && currentPlaybackWindow.Status == "ready" &&
			(currentPlaybackWindow.ContinuousPlaylistURL != "" || currentPlaybackWindow.PlaylistURL != "") {
			tlStart, minRetained, cEnd, _ := activeContinuousWindowRangeLocked()
			readyWinPayload = map[string]interface{}{
				"windowId":              currentPlaybackWindow.ID,
				"quality":               currentPlaybackWindow.Quality,
				"start":                 currentPlaybackWindow.Start,
				"timelineStart":         tlStart,
				"minRetainedStart":      minRetained,
				"cachedEnd":             cEnd,
				"playlistUrl":           currentPlaybackWindow.PlaylistURL,
				"continuousPlaylistUrl": currentPlaybackWindow.ContinuousPlaylistURL,
				"status":                "ready",
				"reusedTimeline":        true,
			}
		}
		swarmMu.RUnlock()
		if hasReady {
			c.sendEvent("manifest", buildCurrentManifest())
		}
		if readyWinPayload != nil {
			c.sendEvent("window_ready", readyWinPayload)
		}
		if inputs != nil {
			b := inputs.existingBundle()
			if b != nil {
				snap := b.snapshot(0, 0)
				for _, tr := range snap.Tracks {
					for _, part := range tr.Parts {
						if part.Failed || len(part.Cues) == 0 {
							continue
						}
						c.sendEvent("subtitle_data", wsSubtitlePayload{
							TrackID:     tr.ID,
							BlockStart:  math.Floor(part.Start/60) * 60,
							Offset:      part.Start,
							CoverageEnd: part.End,
							Partial:     !tr.Complete && (part.End-part.Start) < 55,
							Complete:    tr.Complete,
							Alignment:   tr.Alignment,
							VTT:         bundleVTT(part.Cues, part.Start),
						})
					}
				}
			}
		}
		broadcastStartupTelemetry()
	}
}

func (c *wsClient) handleWSRenew(cmd map[string]interface{}) {
	requestID, _ := cmd["requestId"].(string)
	ticket, _ := cmd["playbackTicket"].(string)
	if ticket == "" {
		ticket = c.getAuthorizedTicket()
	}
	token, _ := cmd["token"].(string)
	device, _ := cmd["deviceId"].(string)

	rejection := renewPlaybackGrantDetailed(ticket, token, device)
	if rejection != nil {
		c.sendEvent("renew_result", map[string]interface{}{
			"requestId":  requestID,
			"ok":         false,
			"statusCode": rejection.status,
			"reason":     rejection.reason,
		})
		return
	}
	c.setAuthorizedTicket(ticket)
	c.touchSession(ticket)
	c.sendEvent("renew_result", map[string]interface{}{
		"requestId":  requestID,
		"ok":         true,
		"statusCode": http.StatusOK,
		"status":     "authorized",
	})
}

func (c *wsClient) sendSubtitleError(requestID, trackID string, blockStart float64, status int, reason string) {
	c.sendEvent("subtitle_error", map[string]interface{}{
		"requestId":  requestID,
		"trackId":    trackID,
		"blockStart": blockStart,
		"status":     status,
		"reason":     reason,
	})
}

func (c *wsClient) handleWSGetSubtitle(cmd map[string]interface{}) {
	requestID, _ := cmd["requestId"].(string)
	trackID, _ := cmd["trackId"].(string)
	ticket, _ := cmd["playbackTicket"].(string)
	if ticket == "" {
		ticket = c.getAuthorizedTicket()
	}
	start := -1.0
	if rawStart, ok := cmd["start"].(float64); ok {
		start = rawStart
	}
	if trackID == "" {
		c.sendSubtitleError(requestID, trackID, start, http.StatusBadRequest, "missing_track_id")
		return
	}
	if start != -1.0 && !isFiniteWindowPosition(start) {
		c.sendSubtitleError(requestID, trackID, start, http.StatusBadRequest, "invalid_interval")
		return
	}
	if !hasActivePlaybackGrant(ticket) {
		c.sendSubtitleError(requestID, trackID, start, http.StatusUnauthorized, serviceAuthReasonInvalid)
		return
	}
	c.setAuthorizedTicket(ticket)
	c.touchSession(ticket)
	c.setActiveSubtitleTrack(trackID)

	at := math.Max(0, start)
	if start >= 0 {
		if rawAt, ok := cmd["at"].(float64); ok && isFiniteWindowPosition(rawAt) && rawAt >= start && rawAt < start+60 {
			at = math.Floor(rawAt/4) * 4
		}
	}
	fast, _ := cmd["fast"].(bool)
	prefetch, _ := cmd["prefetch"].(bool)

	reqCtx := c.ctx
	if reqCtx == nil {
		reqCtx = context.Background()
	}

	swarmMu.RLock()
	bundleCache := playbackInputs
	if bundleCache != nil && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		tracks := subtitleTracksLocked()
		episodeDuration := playbackEpisodeDurationLocked()
		var targetSource string
		baseTrackID := unwrapTranslatedTrackID(trackID)
		for _, tr := range tracks {
			if (tr.ID == trackID || tr.ID == baseTrackID) && tr.Source != "" && tr.StreamIndex >= 0 {
				targetSource = tr.Source
				break
			}
		}
		swarmMu.RUnlock()
		if targetSource != "" {
			b := bundleCache.bundle()
			b.configure(targetSource, tracks, episodeDuration)
		}
	} else {
		swarmMu.RUnlock()
	}

	if bundleCache != nil {
		if handled := c.tryServeBundledWSSubtitle(reqCtx, bundleCache, requestID, trackID, start, at, fast, prefetch); handled {
			return
		}
	}

	c.serveFallbackWSSubtitle(reqCtx, bundleCache, requestID, trackID, start, at, fast)
}

func (c *wsClient) tryServeBundledWSSubtitle(ctx context.Context, cache *mediaInputCache, requestID, trackID string, start, at float64, fast bool, prefetch ...bool) bool {
	isPrefetch := len(prefetch) > 0 && prefetch[0]
	b := cache.existingBundle()
	if b == nil {
		return false
	}
	lookupID := unwrapTranslatedTrackID(trackID)
	snapshot := b.snapshot(0, 0)
	for _, track := range snapshot.Tracks {
		if track.ID != trackID && track.ID != lookupID {
			continue
		}
		intervals := []preparedPlaybackInterval{}
		cues := []subtitleCue{}
		failed := false
		for _, part := range track.Parts {
			if part.Failed {
				if start < 0 || (start >= part.Start && start < part.End) {
					failed = true
				}
				continue
			}
			intervals = append(intervals, preparedPlaybackInterval{part.Start, part.End})
			cues = append(cues, part.Cues...)
		}
		sort.Slice(intervals, func(i, j int) bool { return intervals[i].Start < intervals[j].Start })
		b.mu.Lock()
		duration := b.duration
		b.mu.Unlock()
		ready := track.Complete || (duration > 0 && preparedPlaybackAhead(intervals, 0) >= duration)
		if start >= 0 {
			needed := 60.0
			if duration > 0 {
				needed = math.Min(60, math.Max(0, duration-start))
			}
			ready = track.Complete || (needed > 0 && preparedPlaybackAhead(intervals, start) >= needed)
		}
		if failed || (track.Status == "failed" && len(track.Parts) == 0) {
			if start >= 0 && track.Embedded && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				if fast {
					if headPart, ok := b.fastHeadFor(trackID, at); ok {
						c.sendEvent("subtitle_data", wsSubtitlePayload{
							RequestID:   requestID,
							TrackID:     trackID,
							BlockStart:  math.Floor(start/60) * 60,
							Offset:      headPart.Start,
							CoverageEnd: headPart.End,
							Partial:     true,
							Complete:    false,
							Alignment:   track.Alignment,
							VTT:         bundleVTT(headPart.Cues, headPart.Start),
						})
						return true
					}
				}
				return false
			}
			c.sendSubtitleError(requestID, trackID, start, http.StatusBadGateway, "subtitle_preparation_failed")
			return true
		}
		if ready {
			sort.SliceStable(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
			if track.Complete {
				c.sendEvent("subtitle_data", wsSubtitlePayload{
					RequestID:  requestID,
					TrackID:    trackID,
					BlockStart: 0,
					Offset:     0,
					Partial:    false,
					Complete:   true,
					Alignment:  track.Alignment,
					VTT:        bundleVTT(cues, 0),
				})
				return true
			}
			offset := math.Max(0, start)
			if start >= 0 {
				bounded := []subtitleCue{}
				for _, cue := range cues {
					if cue.End <= start || cue.Start >= start+60 {
						continue
					}
					cue.End = math.Min(cue.End, start+60)
					bounded = append(bounded, cue)
				}
				cues = bounded
			}
			c.sendEvent("subtitle_data", wsSubtitlePayload{
				RequestID:  requestID,
				TrackID:    trackID,
				BlockStart: math.Max(0, start),
				Offset:     offset,
				Partial:    false,
				Complete:   start < 0,
				Alignment:  track.Alignment,
				VTT:        bundleVTT(cues, offset),
			})
			return true
		}

		if track.track.Kind == "embedded" && !track.Embedded && !track.Complete {
			c.sendSubtitleError(requestID, trackID, start, http.StatusNotFound, "subtitle_source_unavailable")
			return true
		}

		// Not ready yet: serve fast-head if already cached, else trigger fast-head + full 60s push.
		if fast && start >= 0 {
			if headPart, ok := b.fastHeadFor(trackID, at); ok {
				if track.Embedded {
					job := b.schedule(start, isPrefetch)
					if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
						b.schedule(start+60, true)
						go func(tr SubtitleTrack, blk float64, scheduled *subtitleBatchJob) {
							if scheduled != nil {
								select {
								case <-scheduled.done:
								case <-b.cache.ctx.Done():
									return
								}
							}
							if b.hasReadyBlock(tr.ID, blk) {
								pushBundledSubtitleBlockToSubscribers(b, blk, blk+60)
							} else if cache != nil && cache.load != nil {
								key := subtitleWindowKey{source: tr.Source, stream: tr.StreamIndex, start: blk}
								if vtt, err := cache.sharedSubtitleWindow(b.cache.ctx, key, func(shared context.Context) (string, error) {
									return extractSubtitleWindowInput(shared, cache, tr.Source, tr.StreamIndex, blk)
								}); err == nil {
									if b.recordBundledTrackWindow(tr, blk, blk+60, vtt) {
										pushBundledSubtitleBlockToSubscribers(b, blk, blk+60)
									}
								}
							}
						}(track.track, start, job)
					}
				}
				c.sendEvent("subtitle_data", wsSubtitlePayload{
					RequestID:   requestID,
					TrackID:     trackID,
					BlockStart:  start,
					Offset:      headPart.Start,
					CoverageEnd: headPart.End,
					Partial:     true,
					Complete:    false,
					Prefetch:    isPrefetch,
					Alignment:   track.Alignment,
					VTT:         bundleVTT(headPart.Cues, headPart.Start),
				})
				return true
			}
			if !isPrefetch {
				c.sendEvent("subtitle_pending", map[string]interface{}{
					"requestId":  requestID,
					"trackId":    trackID,
					"blockStart": start,
					"at":         at,
					"prefetch":   false,
				})
			}
			if track.Embedded {
				if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
					b.schedule(start, false)
					singleTrack := []SubtitleTrack{track.track}
					if b.prepareFastHead(b.cache.ctx, track.track.Source, singleTrack, at, 16) {
						if headPart, ok := b.fastHeadFor(trackID, at); ok && ctx.Err() == nil {
							c.sendEvent("subtitle_data", wsSubtitlePayload{
								RequestID:   requestID,
								TrackID:     trackID,
								BlockStart:  start,
								Offset:      headPart.Start,
								CoverageEnd: headPart.End,
								Partial:     true,
								Complete:    false,
								Alignment:   track.Alignment,
								VTT:         bundleVTT(headPart.Cues, headPart.Start),
							})
						}
						return true
					}
					if b.cache.ctx.Err() != nil {
						c.sendSubtitleError(requestID, trackID, start, http.StatusUnauthorized, "playback_session_closed")
						return true
					}
					return true
				}
				// Run 16s fast-head first so it never competes with a simultaneous 60s FFmpeg reader on the same torrent file,
				// then immediately schedule the 60s full block and 60s lookahead in the background.
				singleTrack := []SubtitleTrack{track.track}
				src := track.track.Source
				go func(reqID, reqTrackID string, tr SubtitleTrack, blk, atPos float64, align string) {
					fastSent := false
					if b.prepareFastHead(b.cache.ctx, src, singleTrack, atPos, 16) {
						if headPart, ok := b.fastHeadFor(tr.ID, atPos); ok && ctx.Err() == nil {
							fastSent = true
							c.sendEvent("subtitle_data", wsSubtitlePayload{
								RequestID:   reqID,
								TrackID:     reqTrackID,
								BlockStart:  blk,
								Offset:      headPart.Start,
								CoverageEnd: headPart.End,
								Partial:     true,
								Complete:    false,
								Alignment:   align,
								VTT:         bundleVTT(headPart.Cues, headPart.Start),
							})
						}
					} else if b.cache.ctx.Err() != nil {
						c.sendSubtitleError(reqID, reqTrackID, blk, http.StatusUnauthorized, "playback_session_closed")
						return
					}
					job := b.schedule(blk, isPrefetch)
					b.schedule(blk+60, true)
					if job != nil {
						select {
						case <-job.done:
						case <-b.cache.ctx.Done():
							return
						}
					}
					if b.hasReadyBlock(tr.ID, blk) {
						pushBundledSubtitleBlockToSubscribers(b, blk, blk+60)
						return
					}
					if cache != nil && cache.load != nil {
						key := subtitleWindowKey{source: tr.Source, stream: tr.StreamIndex, start: blk}
						if vtt, err := cache.sharedSubtitleWindow(b.cache.ctx, key, func(shared context.Context) (string, error) {
							return extractSubtitleWindowInput(shared, cache, tr.Source, tr.StreamIndex, blk)
						}); err == nil {
							if b.recordBundledTrackWindow(tr, blk, blk+60, vtt) {
								pushBundledSubtitleBlockToSubscribers(b, blk, blk+60)
								return
							}
						} else {
							var partialErr *partialSubtitleError
							if errors.As(err, &partialErr) && !fastSent && ctx.Err() == nil {
								b.recordFastHead(tr.ID, blk, blk+16, partialErr.content)
								c.sendEvent("subtitle_data", wsSubtitlePayload{
									RequestID:   reqID,
									TrackID:     reqTrackID,
									BlockStart:  blk,
									Offset:      blk,
									CoverageEnd: blk + 16,
									Partial:     true,
									Complete:    false,
									Alignment:   align,
									VTT:         partialErr.content,
								})
								return
							}
						}
					}
					if !fastSent && ctx.Err() == nil {
						c.sendSubtitleError(reqID, reqTrackID, blk, http.StatusGatewayTimeout, "subtitle_timeout")
					}
				}(requestID, trackID, track.track, start, at, track.Alignment)
			}
			return true
		}

		if !isPrefetch {
			c.sendEvent("subtitle_pending", map[string]interface{}{
				"requestId":  requestID,
				"trackId":    trackID,
				"blockStart": math.Max(0, start),
				"prefetch":   false,
			})
		}
		if start < 0 && track.Embedded {
			b.completeLegacy()
		} else if start >= 0 && track.Embedded {
			job := b.schedule(start, isPrefetch)
			if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				b.schedule(start+60, true)
			}
			if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				go func(reqID string, tr SubtitleTrack, blk float64, scheduled *subtitleBatchJob) {
					if scheduled != nil {
						select {
						case <-scheduled.done:
						case <-b.cache.ctx.Done():
							return
						}
					}
					if b.hasReadyBlock(tr.ID, blk) {
						pushBundledSubtitleBlockToSubscribers(b, blk, blk+60)
						return
					}
					if cache != nil && cache.load != nil {
						key := subtitleWindowKey{source: tr.Source, stream: tr.StreamIndex, start: blk}
						if vtt, err := cache.sharedSubtitleWindow(b.cache.ctx, key, func(shared context.Context) (string, error) {
							return extractSubtitleWindowInput(shared, cache, tr.Source, tr.StreamIndex, blk)
						}); err == nil {
							if b.recordBundledTrackWindow(tr, blk, blk+60, vtt) {
								pushBundledSubtitleBlockToSubscribers(b, blk, blk+60)
								return
							}
						}
					}
				}(requestID, track.track, start, job)
			}
		}
		return true
	}

	if fast && start >= 0 {
		if headPart, ok := b.fastHeadFor(trackID, at); ok {
			c.sendEvent("subtitle_data", wsSubtitlePayload{
				RequestID:   requestID,
				TrackID:     trackID,
				BlockStart:  start,
				Offset:      headPart.Start,
				CoverageEnd: headPart.End,
				Partial:     true,
				Complete:    false,
				Alignment:   "unverified",
				VTT:         bundleVTT(headPart.Cues, headPart.Start),
			})
			return true
		}
	}
	return false
}

func (c *wsClient) serveFallbackWSSubtitle(reqCtx context.Context, cache *mediaInputCache, requestID, trackID string, start, at float64, fast bool) {
	swarmMu.RLock()
	mediaContext := playbackContext
	subtitleCache := playbackInputs
	subtitleContext, cancelSubtitle := subtitleRequestContext(reqCtx, mediaContext)
	defer cancelSubtitle()

	var remote *ProviderSubtitle
	lookupTrackID := unwrapTranslatedTrackID(trackID)
	for index, subtitle := range externalSubtitles {
		if lookupTrackID == fmt.Sprintf("external-%d-%d", playbackGeneration, index) {
			copySub := subtitle
			remote = &copySub
			break
		}
	}
	if remote != nil {
		swarmMu.RUnlock()
		content, err := externalSubtitleVTT(subtitleContext, *remote)
		if err != nil {
			c.sendSubtitleError(requestID, trackID, start, http.StatusBadGateway, "subtitle_provider_unavailable")
			return
		}
		if subtitleCache != nil {
			subtitleCache.rememberCompleteSubtitle(trackID)
			prepareSubtitleAlignmentReference(subtitleContext, subtitleCache, remote.Language, extractCachedSubtitle)
		}
		alignment := "unverified"
		if subtitleCache != nil {
			if adjusted, verified := alignExternalSubtitleToVideo(subtitleCache, remote.Language, content, trackID); verified {
				content, alignment = adjusted, "verified"
			}
		}
		c.sendEvent("subtitle_data", wsSubtitlePayload{
			RequestID:  requestID,
			TrackID:    trackID,
			BlockStart: 0,
			Offset:     0,
			Partial:    false,
			Complete:   true,
			Alignment:  alignment,
			VTT:        content,
		})
		return
	}

	magnet := ""
	requestedIndex := -1
	requestedFile := ""
	tracks := subtitleTracksLocked()
	for _, track := range tracks {
		if track.ID == trackID || track.ID == lookupTrackID {
			magnet = track.Source
			requestedIndex = track.StreamIndex
			requestedFile = track.FilePath
			break
		}
	}
	// If the requested trackID became stale after a quality/source switch or
	// discovery freeze, fall back to the active available track instead of
	// stranding the player in a 404 retry loop.
	if magnet == "" && !testing.Testing() {
		for _, track := range tracks {
			if track.Source != "" {
				magnet = track.Source
				requestedIndex = track.StreamIndex
				requestedFile = track.FilePath
				break
			}
		}
	}
	client := torrentClient
	swarmMu.RUnlock()

	if magnet == "" {
		c.sendSubtitleError(requestID, trackID, start, http.StatusNotFound, "subtitle_track_not_found")
		return
	}
	t, err := addPlaybackTorrent(subtitleContext, client, resolveMediaSource(magnet).Magnet)
	if err != nil {
		status := http.StatusBadRequest
		reason := "subtitle_source_unavailable"
		if subtitleContext.Err() != nil {
			status = http.StatusUnauthorized
			reason = "playback_session_closed"
		}
		c.sendSubtitleError(requestID, trackID, start, status, reason)
		return
	}

	select {
	case <-t.GotInfo():
	case <-subtitleContext.Done():
		c.sendSubtitleError(requestID, trackID, start, http.StatusUnauthorized, "playback_session_closed")
		return
	case <-time.After(25 * time.Second):
		if t.Info() == nil {
			c.sendSubtitleError(requestID, trackID, start, http.StatusGatewayTimeout, "torrent_metadata_timeout")
			return
		}
	}

	var matchedSub *torrent.File
	for _, f := range t.Files() {
		if requestedFile != "" && f.DisplayPath() == requestedFile {
			matchedSub = f
		}
	}
	if matchedSub != nil {
		matchedSub.Download()
		reader := matchedSub.NewReader()
		defer reader.Close()
		readContext, cancelRead := context.WithTimeout(subtitleContext, 90*time.Second)
		defer cancelRead()
		stopReader := context.AfterFunc(readContext, func() { reader.Close() })
		defer stopReader()
		const maxSubtitleBytes = 16 << 20
		contentBytes, err := io.ReadAll(io.LimitReader(reader, maxSubtitleBytes+1))
		if len(contentBytes) > maxSubtitleBytes {
			c.sendSubtitleError(requestID, trackID, start, http.StatusRequestEntityTooLarge, "subtitle_too_large")
			return
		}
		if err == nil && len(contentBytes) > 0 {
			vtt, conversionErr := convertSidecarVTT(readContext, contentBytes, filepath.Ext(matchedSub.DisplayPath()))
			if conversionErr != nil {
				c.sendSubtitleError(requestID, trackID, start, http.StatusUnprocessableEntity, "subtitle_conversion_failed")
				return
			}
			if vtt != "" {
				if subtitleCache != nil {
					subtitleCache.rememberCompleteSubtitle(trackID)
				}
				c.sendEvent("subtitle_data", wsSubtitlePayload{
					RequestID:  requestID,
					TrackID:    trackID,
					BlockStart: 0,
					Offset:     0,
					Partial:    false,
					Complete:   true,
					Alignment:  "unverified",
					VTT:        vtt,
				})
				return
			}
		}
	}

	if requestedFile != "" {
		c.sendSubtitleError(requestID, trackID, start, http.StatusNotFound, "sidecar_unreadable")
		return
	}

	videoFile, _ := selectSourceVideo(mediaContext, t.Files(), magnet)
	if videoFile == nil || requestedIndex < 0 {
		c.sendSubtitleError(requestID, trackID, start, http.StatusNotFound, "subtitle_stream_not_found")
		return
	}

	waitContext := subtitleContext
	if start < 0 {
		var cancelWait context.CancelFunc
		waitContext, cancelWait = context.WithTimeout(subtitleContext, 15*time.Second)
		defer cancelWait()
	}

	if fast && start >= 0 && subtitleCache != nil {
		fullKey := subtitleWindowKey{source: magnet, stream: requestedIndex, start: start}
		if fullContent, ok := subtitleCache.cachedSubtitleWindow(fullKey); ok {
			c.sendEvent("subtitle_data", wsSubtitlePayload{
				RequestID:  requestID,
				TrackID:    trackID,
				BlockStart: start,
				Offset:     start,
				Partial:    false,
				Complete:   false,
				Alignment:  embeddedSubtitleAlignment(subtitleCache, magnet),
				VTT:        fullContent,
			})
			return
		}
		if fastContent, fastErr := extractCachedSubtitleSpan(waitContext, subtitleCache, magnet, requestedIndex, at, 16); fastErr == nil {
			subtitleCache.bundle().recordFastHead(trackID, at, at+16, fastContent)
			c.sendEvent("subtitle_data", wsSubtitlePayload{
				RequestID:   requestID,
				TrackID:     trackID,
				BlockStart:  start,
				Offset:      at,
				CoverageEnd: at + 16,
				Partial:     true,
				Complete:    false,
				Alignment:   embeddedSubtitleAlignment(subtitleCache, magnet),
				VTT:         fastContent,
			})
			// Agenda upgrade completo de 60s usando mediaContext (não subtitleContext, que é cancelado pelo defer ao retornar!)
			go func() {
				key := subtitleWindowKey{source: magnet, stream: requestedIndex, start: start}
				fullVTT, fullErr := subtitleCache.sharedSubtitleWindow(mediaContext, key, func(shared context.Context) (string, error) {
					return extractSubtitleWindowInput(shared, subtitleCache, magnet, requestedIndex, start)
				})
				if fullErr == nil {
					subtitleCache.bundle().recordBundledTrackWindow(SubtitleTrack{ID: trackID, Source: magnet, StreamIndex: requestedIndex}, start, start+60, fullVTT)
					if c.getActiveSubtitleTrack() == trackID {
						c.sendEvent("subtitle_data", wsSubtitlePayload{
							RequestID:  requestID,
							TrackID:    trackID,
							BlockStart: start,
							Offset:     start,
							Partial:    false,
							Complete:   false,
							Alignment:  embeddedSubtitleAlignment(subtitleCache, magnet),
							VTT:        fullVTT,
						})
					}
					nextKey := subtitleWindowKey{source: magnet, stream: requestedIndex, start: start + 60}
					_ = subtitleCache.prefetchSubtitleWindow(nextKey, func(shared context.Context) (string, error) {
						return extractSubtitleWindowInput(shared, subtitleCache, magnet, requestedIndex, start+60)
					})
				}
			}()
			return
		}
	}

	if content, ok := subtitleCache.cachedSubtitleWindow(subtitleWindowKey{source: magnet, stream: requestedIndex, start: start}); ok {
		b := subtitleCache.bundle()
		b.recordBundledTrackWindow(SubtitleTrack{ID: trackID, Source: magnet, StreamIndex: requestedIndex}, start, start+60, content)
		c.sendEvent("subtitle_data", wsSubtitlePayload{
			RequestID:  requestID,
			TrackID:    trackID,
			BlockStart: math.Max(0, start),
			Offset:     math.Max(0, start),
			Partial:    false,
			Complete:   start < 0,
			Alignment:  embeddedSubtitleAlignment(subtitleCache, magnet),
			VTT:        content,
		})
		return
	}
	extractWindowFn := func(ctx context.Context) (string, error) {
		if subtitleCache == nil {
			return extractSubtitleWindowInput(ctx, subtitleCache, magnet, requestedIndex, start)
		}
		key := subtitleWindowKey{source: magnet, stream: requestedIndex, start: start}
		return subtitleCache.sharedSubtitleWindow(ctx, key, func(shared context.Context) (string, error) {
			return extractSubtitleWindowInput(shared, subtitleCache, magnet, requestedIndex, start)
		})
	}
	if content, err := extractWindowFn(waitContext); err == nil {
		if start >= 0 && subtitleCache != nil {
			subtitleCache.bundle().recordBundledTrackWindow(SubtitleTrack{ID: trackID, Source: magnet, StreamIndex: requestedIndex}, start, start+60, content)
			if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				nextKey := subtitleWindowKey{source: magnet, stream: requestedIndex, start: start + 60}
				_ = subtitleCache.prefetchSubtitleWindow(nextKey, func(shared context.Context) (string, error) {
					return extractSubtitleWindowInput(shared, subtitleCache, magnet, requestedIndex, start+60)
				})
			}
		}
		if start < 0 && subtitleCache != nil {
			subtitleCache.mu.Lock()
			delete(subtitleCache.externalSubtitleAlignmentSources, trackID)
			subtitleCache.mu.Unlock()
			subtitleCache.rememberCompleteSubtitle(trackID)
		}
		c.sendEvent("subtitle_data", wsSubtitlePayload{
			RequestID:  requestID,
			TrackID:    trackID,
			BlockStart: math.Max(0, start),
			Offset:     math.Max(0, start),
			Partial:    false,
			Complete:   start < 0,
			Alignment:  embeddedSubtitleAlignment(subtitleCache, magnet),
			VTT:        content,
		})
		return
	} else {
		var partialErr *partialSubtitleError
		if start >= 0 && errors.As(err, &partialErr) {
			covEnd := start + 16
			if parsedCues, parseErr := parseBundleCues(partialErr.content, start); parseErr == nil && len(parsedCues) > 0 {
				if lastEnd := parsedCues[len(parsedCues)-1].End; lastEnd > covEnd {
					covEnd = math.Min(start+60, lastEnd)
				}
			}
			if subtitleCache != nil {
				subtitleCache.bundle().recordFastHead(trackID, start, covEnd, partialErr.content)
			}
			c.sendEvent("subtitle_data", wsSubtitlePayload{
				RequestID:   requestID,
				TrackID:     trackID,
				BlockStart:  start,
				Offset:      start,
				CoverageEnd: covEnd,
				Partial:     true,
				Complete:    false,
				Alignment:   embeddedSubtitleAlignment(subtitleCache, magnet),
				VTT:         partialErr.content,
			})
			return
		}
		if start < 0 && subtitleContext.Err() == nil && subtitleCache != nil {
			if recovered, producer, ready := recoverCompleteEmbeddedSubtitle(subtitleCache, trackID); ready {
				c.sendEvent("subtitle_data", wsSubtitlePayload{
					RequestID:  requestID,
					TrackID:    trackID,
					BlockStart: 0,
					Offset:     0,
					Partial:    false,
					Complete:   true,
					Alignment:  embeddedSubtitleAlignment(subtitleCache, producer),
					VTT:        recovered,
				})
				return
			}
		}
		status := http.StatusBadGateway
		reason := "subtitle_extraction_failed"
		if err == context.DeadlineExceeded {
			status = http.StatusGatewayTimeout
			reason = "subtitle_timeout"
		}
		c.sendSubtitleError(requestID, trackID, start, status, reason)
	}
}

func pushBundledSubtitleBlockToSubscribers(b *subtitleBundle, start, end float64) {
	if b == nil {
		return
	}
	clients := globalHub.snapshotClients()
	if len(clients) == 0 {
		return
	}
	snapshot := b.snapshot(0, 0)
	if len(snapshot.Tracks) == 0 {
		return
	}
	trackMap := make(map[string]bundledSubtitle, len(snapshot.Tracks))
	for _, tr := range snapshot.Tracks {
		trackMap[tr.ID] = tr
	}
	for _, client := range clients {
		trackID := client.getActiveSubtitleTrack()
		if trackID == "" || !hasActivePlaybackGrant(client.getAuthorizedTicket()) {
			continue
		}
		lookupID := unwrapTranslatedTrackID(trackID)
		tr, exists := trackMap[lookupID]
		if !exists {
			continue
		}
		if tr.Complete {
			cues := []subtitleCue{}
			for _, part := range tr.Parts {
				if !part.Failed {
					cues = append(cues, part.Cues...)
				}
			}
			sort.SliceStable(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
			client.sendEvent("subtitle_data", wsSubtitlePayload{
				TrackID:    trackID,
				BlockStart: 0,
				Offset:     0,
				Partial:    false,
				Complete:   true,
				Alignment:  tr.Alignment,
				VTT:        bundleVTT(cues, 0),
			})
			continue
		}
		hasBlock := false
		cues := []subtitleCue{}
		for _, part := range tr.Parts {
			if part.Failed {
				continue
			}
			if math.Abs(part.Start-start) < 0.05 || (part.Start <= start+0.05 && part.End >= end-0.05) {
				hasBlock = true
			}
			cues = append(cues, part.Cues...)
		}
		if !hasBlock {
			continue
		}
		sort.SliceStable(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
		bounded := []subtitleCue{}
		for _, cue := range cues {
			if cue.Start >= start+60 {
				continue
			}
			cue.End = math.Min(cue.End, start+60)
			if cue.End > cue.Start {
				bounded = append(bounded, cue)
			}
		}
		client.sendEvent("subtitle_data", wsSubtitlePayload{
			TrackID:    trackID,
			BlockStart: start,
			Offset:     start,
			Partial:    false,
			Complete:   false,
			Alignment:  tr.Alignment,
			VTT:        bundleVTT(bounded, start),
		})
	}
}

func pushFastHeadSubtitleToSubscribers(b *subtitleBundle, start, end float64, onlyTrackID string) {
	if b == nil {
		return
	}
	clients := globalHub.snapshotClients()
	if len(clients) == 0 {
		return
	}
	blockStart := math.Floor(math.Max(0, start)/60) * 60
	for _, client := range clients {
		trackID := client.getActiveSubtitleTrack()
		lookupID := unwrapTranslatedTrackID(trackID)
		if trackID == "" || (onlyTrackID != "" && lookupID != onlyTrackID) {
			continue
		}
		if !hasActivePlaybackGrant(client.getAuthorizedTicket()) {
			continue
		}
		headPart, ok := b.fastHeadFor(lookupID, start)
		if !ok {
			continue
		}
		client.sendEvent("subtitle_data", wsSubtitlePayload{
			TrackID:     trackID,
			BlockStart:  blockStart,
			Offset:      headPart.Start,
			CoverageEnd: headPart.End,
			Partial:     true,
			Complete:    false,
			Alignment:   "verified",
			VTT:         bundleVTT(headPart.Cues, headPart.Start),
		})
	}
}

func pushCompleteSubtitleToSubscribers(trackID, vtt, alignment string) {
	if trackID == "" || vtt == "" {
		return
	}
	clients := globalHub.snapshotClients()
	for _, client := range clients {
		activeTrack := client.getActiveSubtitleTrack()
		if unwrapTranslatedTrackID(activeTrack) != trackID {
			continue
		}
		if !hasActivePlaybackGrant(client.getAuthorizedTicket()) {
			continue
		}
		client.sendEvent("subtitle_data", wsSubtitlePayload{
			TrackID:    activeTrack,
			BlockStart: 0,
			Offset:     0,
			Partial:    false,
			Complete:   true,
			Alignment:  alignment,
			VTT:        vtt,
		})
	}
}

func recordPatternProbeOutcome(magnet string, ttfm time.Duration, ready bool, audios, subs []string, hasPositionedSubs bool) {
	hash, ok := normalizedMagnetHash(magnet)
	if !ok {
		return
	}
	swarmMu.RLock()
	prov := activeMagnetProvenance[hash]
	workKey := currentSessionWorkID
	swarmMu.RUnlock()
	title := magnetTitleForPattern(magnet, prov)
	addonIDs := prov.AddonIDs
	if len(addonIDs) == 0 {
		addonIDs = []string{""}
	}
	for _, aid := range addonIDs {
		globalPatternQuality.RecordProbe(aid, title, workKey, ttfm, ready, audios, subs, hasPositionedSubs)
	}
}

func maybeRecordWinningPlaybackPath(pos float64, finalAudio, finalSubTrackID string) {
	if testing.Testing() || os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return
	}
	swarmMu.Lock()
	win := currentPlaybackWindow
	if win == nil || win.Status != "ready" || win.ctx.Err() != nil {
		swarmMu.Unlock()
		return
	}
	gen := playbackGeneration
	trackKey := fmt.Sprintf("%d|%s|%s|%s", gen, win.Quality, canonicalLanguage(finalAudio), finalSubTrackID)
	now := time.Now()
	if winningPathTrackKey != trackKey {
		winningPathTrackKey = trackKey
		winningPathTrackStartAt = now
		swarmMu.Unlock()
		return
	}
	if winningPathReportedKey == trackKey || now.Sub(winningPathTrackStartAt) < 15*time.Second {
		swarmMu.Unlock()
		return
	}
	winningPathReportedKey = trackKey
	videoSource := ""
	if runtime, ok := readyVariantSnapshot(win.ID + "-video"); ok {
		videoSource = runtime.videoSource
	}
	if videoSource == "" && len(activeLinks) > 0 {
		videoSource = activeLinks[0]
	}
	magnet := resolveMediaSource(videoSource).Magnet
	hash, hasHash := normalizedMagnetHash(magnet)
	prov := magnetProvenance{}
	if hasHash {
		prov = activeMagnetProvenance[hash]
	}
	var allAudios, allSubs []string
	hasPositionedSubs := false
	for _, st := range probedStreams[videoSource] {
		if st.CodecType == "audio" {
			if c := canonicalLanguage(st.Tags.Language); c != "" && c != "und" {
				allAudios = append(allAudios, c)
			}
		} else if st.CodecType == "subtitle" {
			if c := canonicalLanguage(st.Tags.Language); c != "" && c != "und" {
				allSubs = append(allSubs, c)
			}
			if st.CodecName == "ass" || st.CodecName == "ssa" {
				hasPositionedSubs = true
			}
		}
	}
	finalSubLang := ""
	if finalSubTrackID != "" && finalSubTrackID != "off" {
		for _, tr := range subtitleTracksLocked() {
			if tr.ID == finalSubTrackID || tr.ID == unwrapTranslatedTrackID(finalSubTrackID) {
				finalSubLang = canonicalLanguage(tr.Language)
				break
			}
		}
	}
	token := currentSessionToken
	deviceID := currentSessionDeviceID
	workID := currentSessionWorkID
	activeTitle := currentActiveTitle
	winQuality := win.Quality
	episodeID := currentSessionEpisodeID
	episodeNum := currentSessionEpisodeNum
	startupMs := time.Since(currentSessionStartedAt).Milliseconds()
	if startupMs < 1 {
		startupMs = 1
	}
	if startupMs > 600000 {
		startupMs = 600000
	}
	swarmMu.Unlock()

	title := magnetTitleForPattern(magnet, prov)
	globalPatternQuality.RecordWinningDelivery(
		prov.AddonIDs,
		title,
		workID,
		startupMs,
		canonicalLanguage(finalAudio),
		finalSubLang,
		allAudios,
		allSubs,
		hasPositionedSubs,
	)
	globalSessionAffinity.RecordWinningRelease(
		workID,
		activeTitle,
		title,
		winQuality,
		finalAudio,
		finalSubLang,
		len(allSubs) > 0,
		prov.AddonIDs,
	)
	if epKey := currentEpisodeRetentionKey(); epKey != "" && magnet != "" {
		globalPermanentMagnets.Record(epKey, magnet)
	}

	if len(prov.AddonIDs) > 0 && token != "" && deviceID != "" {
		go sendCorePlaybackOutcomeHeartbeat(token, deviceID, workID, episodeID, episodeNum, int(pos), prov.AddonIDs[0], allAudios, allSubs, startupMs)
	}
}

func sendCorePlaybackOutcomeHeartbeat(token, deviceID, workID, episodeID string, episodeNum, positionSec int, addonID string, audioLangs, subLangs []string, startupMs int64) {
	coreURL := configuredCoreURL()
	if coreURL == "" || token == "" || deviceID == "" || addonID == "" {
		return
	}
	payload := map[string]interface{}{
		"status":          "playing",
		"episodeNumber":   episodeNum,
		"positionSeconds": positionSec,
		"playbackOutcome": map[string]interface{}{
			"addonId":    addonID,
			"audioLangs": audioLangs,
			"subLangs":   subLangs,
			"startupMs":  startupMs,
		},
	}
	if catalogUUID.MatchString(workID) {
		payload["workId"] = workID
	}
	if catalogUUID.MatchString(episodeID) {
		payload["episodeId"] = episodeID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, coreURL+"/api/service/session/heartbeat", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Anirium-Device", deviceID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := coreAuthorizationClient.Do(req)
	if err == nil && resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}
