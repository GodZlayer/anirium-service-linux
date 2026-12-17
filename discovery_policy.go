package main

import (
	"context"
	"math"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const streamInventoryBudget = 10 * time.Second

func discoveryInventoryBudget() time.Duration {
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return streamInventoryBudget
	}
	return 120 * time.Second
}

func magnetDisplayLower(magnet string) string {
	name := ""
	if u, err := url.Parse(magnet); err == nil {
		name = u.Query().Get("dn")
	}
	if name == "" {
		if decoded, err := url.QueryUnescape(magnet); err == nil {
			name = decoded
		} else {
			name = magnet
		}
	}
	return strings.ToLower(name)
}

func isMultiOrPorMagnet(magnet string) bool {
	hint := lookupSourceAudioHint(magnet)
	if hint == "por" || hint == "multi" {
		return true
	}
	lower := magnetDisplayLower(magnet)
	if isFrenchOnlyMultiTitle(lower) {
		return false
	}
	return strings.Contains(lower, "pt-br") ||
		strings.Contains(lower, "ptbr") ||
		strings.Contains(lower, "portugues") ||
		strings.Contains(lower, "dublado") ||
		strings.Contains(lower, "multi-audio") ||
		strings.Contains(lower, "multi audio") ||
		strings.Contains(lower, ".multi.") ||
		strings.Contains(lower, " multi ") ||
		strings.Contains(lower, "[multi]")
}

func isDualAudioMagnet(magnet string) bool {
	if lookupSourceAudioHint(magnet) == "dual" {
		return true
	}
	lower := magnetDisplayLower(magnet)
	return strings.Contains(lower, "dual-audio") ||
		strings.Contains(lower, "dual audio") ||
		strings.Contains(lower, ".dual.") ||
		strings.Contains(lower, " dual ") ||
		strings.Contains(lower, "[dual]")
}

func isLowPriorityJunkMagnet(magnet string) bool {
	lower := magnetDisplayLower(magnet)
	return strings.Contains(lower, "xvid") || strings.Contains(lower, ".avi")
}

func preferredMagnetsFromCandidates(preferred, candidates []string) []string {
	available := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		available[magnetStorageKey(candidate)] = true
	}
	var result []string
	for _, magnet := range preferred {
		key := magnetStorageKey(magnet)
		if key != "" && available[key] {
			result = append(result, magnet)
		}
	}
	return result
}

func orderDiscoveryByHistory(candidates, preferred []string) []string {
	available := make(map[string]string, len(candidates))
	for _, candidate := range candidates {
		if key := magnetStorageKey(candidate); key != "" {
			if _, exists := available[key]; !exists {
				available[key] = candidate
			}
		}
	}
	ordered := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range preferred {
		key := magnetStorageKey(candidate)
		if current, ok := available[key]; ok && !seen[key] {
			ordered = append(ordered, current)
			seen[key] = true
		}
	}
	for _, candidate := range candidates {
		key := magnetStorageKey(candidate)
		if key == "" || !seen[key] {
			ordered = append(ordered, candidate)
		}
	}
	return ordered
}

// selectPriorityMagnets returns up to limit magnets prioritizing fast startup
// while guaranteeing slots for global multi-audio / PT-BR dubbed releases and
// dual-audio releases inside the fast discovery window.
func selectPriorityMagnets(magnets []string, limit int) []string {
	if limit <= 0 || len(magnets) == 0 {
		return nil
	}
	if limit > len(magnets) {
		limit = len(magnets)
	}
	selected := make([]string, 0, limit)
	chosen := make([]bool, len(magnets))
	addIdx := func(i int) bool {
		if i < 0 || i >= len(magnets) || chosen[i] || len(selected) >= limit {
			return false
		}
		chosen[i] = true
		selected = append(selected, magnets[i])
		return true
	}

	// 1. Direct HTTPS streams first.
	for i := range magnets {
		if isDirectHTTPSMediaURL(magnets[i]) {
			addIdx(i)
		}
	}

	// 2. Preserve top 4 already-ranked candidates (proven cross-work winning paths
	// from RankCandidateMagnets) right at the front for immediate startup.
	rankedAdded := 0
	for i := range magnets {
		if rankedAdded >= 4 || len(selected) >= limit {
			break
		}
		if !isLowPriorityJunkMagnet(magnets[i]) {
			if addIdx(i) {
				rankedAdded++
			}
		}
	}

	// 3. Up to 4 global multi-audio / PT-BR dubbed magnets.
	multiAdded := 0
	for i := range magnets {
		if multiAdded >= 4 || len(selected) >= limit {
			break
		}
		if isMultiOrPorMagnet(magnets[i]) && !isLowPriorityJunkMagnet(magnets[i]) {
			if addIdx(i) {
				multiAdded++
			}
		}
	}

	// 4. Up to 3 dual-audio magnets.
	dualAdded := 0
	for i := range magnets {
		if dualAdded >= 3 || len(selected) >= limit {
			break
		}
		if isDualAudioMagnet(magnets[i]) && !isLowPriorityJunkMagnet(magnets[i]) {
			if addIdx(i) {
				dualAdded++
			}
		}
	}

	// Fill remaining slots in the learned ranking order before trying legacy formats.
	for i := range magnets {
		if len(selected) >= limit {
			break
		}
		if !chosen[i] && !isLowPriorityJunkMagnet(magnets[i]) {
			addIdx(i)
		}
	}
	for i := range magnets {
		if len(selected) >= limit {
			break
		}
		addIdx(i)
	}
	return selected
}

func waitInitialWindowReady(parent context.Context, generation uint64) {
	deadline := time.Now().Add(6 * time.Second)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		swarmMu.RLock()
		done := generation != playbackGeneration || (currentPlaybackWindow != nil && currentPlaybackWindow.Status == "ready" && (currentPlaybackWindow.EndOfEpisode || preparedCacheEndLocked()-currentPlaybackWindow.Start >= 12))
		swarmMu.RUnlock()
		if done || time.Now().After(deadline) {
			return
		}
		select {
		case <-parent.Done():
			return
		case <-ticker.C:
		}
	}
}

// discoverPlaybackInventory coordinates metadata expansion and media probing.
// When onFirstReady is provided, it is invoked as soon as the first playable media
// filterRemuxCompatibleMagnets removes magnets explicitly tagged as HEVC/x265,
// AV1, 10-bit/Hi10P, or AVI before opening peers so pure H.264 8-bit remux
// sources win immediately. If filtering leaves 0 sources, all candidates are
// kept as a fallback.
func filterRemuxCompatibleMagnets(magnets []string) []string {
	if len(magnets) == 0 {
		return magnets
	}
	compatible := make([]string, 0, len(magnets))
	for _, m := range magnets {
		lower := strings.ToLower(m)
		if decoded, err := url.QueryUnescape(lower); err == nil {
			lower = decoded
		}
		if strings.Contains(lower, "hevc") ||
			strings.Contains(lower, "x265") ||
			strings.Contains(lower, "h265") ||
			strings.Contains(lower, "h.265") ||
			strings.Contains(lower, "10bit") ||
			strings.Contains(lower, "10-bit") ||
			strings.Contains(lower, "10 bit") ||
			strings.Contains(lower, "hi10") ||
			strings.Contains(lower, "main10") ||
			strings.Contains(lower, "yuv420p10") ||
			strings.Contains(lower, ".avi") ||
			strings.Contains(lower, " av1") ||
			strings.Contains(lower, "[av1]") ||
			strings.Contains(lower, "(av1)") {
			continue
		}
		compatible = append(compatible, m)
	}
	if len(compatible) == 0 {
		return magnets
	}
	return compatible
}

// detectMagnetResolution extracts the advertised resolution tier from a magnet's
// display name so the initial wave can dynamically balance qualities (e.g.
// 2x 1080p + 1x 720p + 1x 480p, or 3x 4K + 1x 1080p when 4K is available).
func detectMagnetResolution(magnet string) string {
	lower := strings.ToLower(magnet)
	if decoded, err := url.QueryUnescape(lower); err == nil {
		lower = decoded
	}
	switch {
	case strings.Contains(lower, "2160p") || strings.Contains(lower, "4k") || strings.Contains(lower, "uhd"):
		return "2160p"
	case strings.Contains(lower, "1080p") || strings.Contains(lower, "1080i") || strings.Contains(lower, "fhd"):
		return "1080p"
	case strings.Contains(lower, "720p"):
		return "720p"
	case strings.Contains(lower, "480p") || strings.Contains(lower, "540p") || strings.Contains(lower, "360p"):
		return "480p"
	default:
		return ""
	}
}

// orderMagnetsByDynamicResolutionMix builds a balanced priority head while
// preserving the existing affinity/benchmark order within each resolution tier.
func orderMagnetsByDynamicResolutionMix(magnets []string) []string {
	if len(magnets) <= 3 {
		return magnets
	}
	buckets := map[string][]string{}
	for _, m := range magnets {
		res := detectMagnetResolution(m)
		buckets[res] = append(buckets[res], m)
	}
	for res, list := range buckets {
		if len(list) > 1 {
			sort.SliceStable(list, func(i, j int) bool {
				return globalEpisodeStorage.globalTagScoreForMagnet(list[i]) > globalEpisodeStorage.globalTagScoreForMagnet(list[j])
			})
			buckets[res] = list
		}
	}
	// Dynamic target mix: if 4K is present, favor 3x 4K + 1x 1080p + 1x 720p;
	// otherwise favor 2x 1080p + 1x 720p + 1x 480p (+ extra 1080p/720p).
	var plan []struct {
		res   string
		count int
	}
	if len(buckets["2160p"]) > 0 {
		plan = []struct {
			res   string
			count int
		}{
			{"2160p", 3}, {"1080p", 1}, {"720p", 1}, {"480p", 1},
		}
	} else {
		plan = []struct {
			res   string
			count int
		}{
			{"1080p", 2}, {"720p", 1}, {"480p", 1}, {"1080p", 1}, {"720p", 1},
		}
	}

	used := make(map[string]bool, len(magnets))
	out := make([]string, 0, len(magnets))
	for _, step := range plan {
		list := buckets[step.res]
		taken := 0
		for _, m := range list {
			if used[m] {
				continue
			}
			used[m] = true
			out = append(out, m)
			taken++
			if taken >= step.count {
				break
			}
		}
	}
	for _, m := range magnets {
		if !used[m] {
			out = append(out, m)
		}
	}
	return out
}

// discoverPlaybackInventory probes magnets in parallel and invokes onFirstReady as soon as the first
// source finishes probing, allowing immediate playback without waiting for slower peers.
func discoverPlaybackInventory(parent context.Context, magnets []string, generation uint64, onFirstReady ...func()) {
	orderedMagnets := append([]string(nil), magnets...)
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		orderedMagnets = filterRemuxCompatibleMagnets(orderedMagnets)
	}
	if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		orderedMagnets = globalMagnetBenchmarks.RankMagnets(orderedMagnets)
	}
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		if epKey := currentEpisodeRetentionKey(); epKey != "" {
			savedMagnets := globalPermanentMagnets.Get(epKey)
			if len(savedMagnets) > 0 {
				orderedMagnets = orderDiscoveryByHistory(append(savedMagnets, orderedMagnets...), savedMagnets)
			}
			orderedMagnets = orderDiscoveryByHistory(orderedMagnets, globalEpisodeStorage.preferredMagnetsForEpisode(epKey))
		}
		swarmMu.RLock()
		activeTitle := currentActiveTitle
		swarmMu.RUnlock()
		if activeTitle != "" {
			orderedMagnets = globalSessionAffinity.RankMagnetsForWork("", activeTitle, orderedMagnets, nil)
		}
		orderedMagnets = orderMagnetsByDynamicResolutionMix(orderedMagnets)
	}
	priorityMagnets := orderedMagnets
	if len(priorityMagnets) > 6 {
		priorityMagnets = priorityMagnets[:6]
	}

	prewarmNewlyDiscoveredSubtitles := func(src string) {
		if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
			return
		}
		swarmMu.RLock()
		if generation != playbackGeneration || playbackInputs == nil {
			swarmMu.RUnlock()
			return
		}
		subTracks := subtitleTracksLocked()
		primarySrc := currentSubtitleVideoSourceLocked(playbackInputs)
		if primarySrc == "" {
			primarySrc = playbackInputs.primaryVideoSource()
		}
		inputs := playbackInputs
		pCtx := playbackContext
		swarmMu.RUnlock()

		inputs.bundle().startExtras(subTracks)

		primaryHasPor := false
		var bestPorTrack *SubtitleTrack
		bestPorRank := 99
		for _, track := range subTracks {
			if track.StreamIndex < 0 || canonicalLanguage(track.Language) != "por" {
				continue
			}
			if primarySrc != "" && track.Source == primarySrc {
				primaryHasPor = true
			}
			if track.Source == src {
				rank := 2
				if !isForcedSubtitleTitle(track.Title) {
					rank = 1
					if isBrazilianPortugueseTitle(track.Title) {
						rank = 0
					}
				}
				if rank < bestPorRank {
					copyTrack := track
					bestPorTrack = &copyTrack
					bestPorRank = rank
				}
			}
		}
		if primarySrc != "" {
			swarmMu.RLock()
			resumePos := math.Floor(math.Max(0, currentPlaybackSession.Position)/4) * 4
			swarmMu.RUnlock()
			if src == primarySrc {
				go prewarmPrioritySubtitles(pCtx, inputs, src, resumePos)
			} else if !primaryHasPor && bestPorTrack != nil {
				go inputs.bundle().prepareFastHead(pCtx, src, []SubtitleTrack{*bestPorTrack}, resumePos, 16)
			}
		}
	}

	var firstReadyOnce sync.Once
	var firstReadyFired atomic.Bool
	triggerReady := func() bool {
		triggeredHere := false
		if len(onFirstReady) > 0 && onFirstReady[0] != nil {
			swarmMu.RLock()
			ready := generation == playbackGeneration && len(currentMixQualities) > 0
			swarmMu.RUnlock()
			if ready {
				firstReadyOnce.Do(func() {
					triggeredHere = true
					firstReadyFired.Store(true)
					onFirstReady[0]()
				})
			}
		}
		return triggeredHere
	}

	var probedMu sync.Mutex
	probedFast := map[string]bool{}
	var fastProbeWg sync.WaitGroup
	// 3 parallel fast-standby workers + 1 dedicated 4th scan slot for remaining
	// resolutions (480p/720p/1080p/4K) and audio/subtitle tracks.
	fastLimit := 3
	bgLimit := 1
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		fastLimit = 8
		bgLimit = 8
	}
	probeSlots := make(chan struct{}, fastLimit)
	bgProbeSlots := make(chan struct{}, bgLimit)
	var slotCounter atomic.Int64
	emitProbeSlot := func(slot int, state string) {
		if testing.Testing() || os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
			return
		}
		broadcastWSEvent("probe_slots", map[string]interface{}{
			"slot":  slot % 4,
			"state": state,
		})
	}

	// Contexto da fase rápida usa discoveryInventoryBudget(); a fase abrangente em segundo plano
	// usa o contexto da sessão (parent) para nunca abandonar magnets secundários enquanto a janela
	// inicial carrega ou o usuário ainda está assistindo.
	inventory, cancelInventory := context.WithTimeout(parent, discoveryInventoryBudget())
	defer cancelInventory()

	var failedMu sync.Mutex
	failedSources := map[string]bool{}

	recordProbeOutcome := func(src string) bool {
		swarmMu.RLock()
		hasQualities := generation == playbackGeneration && len(probedStreams[src]) > 0
		swarmMu.RUnlock()
		if !hasQualities {
			probedMu.Lock()
			delete(probedFast, src)
			probedMu.Unlock()
			failedMu.Lock()
			failedSources[src] = true
			failedMu.Unlock()
			return false
		}
		failedMu.Lock()
		delete(failedSources, src)
		failedMu.Unlock()
		return true
	}

	scheduleProbeWith := func(probeCtx context.Context, slots chan struct{}, waitForWindow bool) func(string) {
		return func(source string) {
			if probeCtx.Err() != nil {
				return
			}
			probedMu.Lock()
			if probedFast[source] {
				probedMu.Unlock()
				return
			}
			probedFast[source] = true
			probedMu.Unlock()

			fastProbeWg.Add(1)
			go func(src string) {
				defer fastProbeWg.Done()
				if os.Getenv("ANIRIUM_E2E_CHILD") != "1" && firstReadyFired.Load() {
					waitInitialWindowReady(probeCtx, generation)
				}
				select {
				case slots <- struct{}{}:
				case <-probeCtx.Done():
					return
				}
				defer func() { <-slots }()
				if os.Getenv("ANIRIUM_E2E_CHILD") != "1" && firstReadyFired.Load() {
					waitInitialWindowReady(probeCtx, generation)
				}

				probeStarted := time.Now()
				slotIdx := int(slotCounter.Add(1)-1) % 3
				if waitForWindow {
					slotIdx = 3
				}
				emitProbeSlot(slotIdx, "rolling")
				probeTimeout := 3500 * time.Millisecond
				if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
					probeTimeout = 25 * time.Second
				}
				magnetCtx, cancelMagnet := context.WithTimeout(probeCtx, probeTimeout)
				probeMixFileContext(magnetCtx, src, generation)
				cancelMagnet()
				benchKey := resolveMediaSource(src).Magnet
				probeElapsed := time.Since(probeStarted)
				if !recordProbeOutcome(src) {
					emitProbeSlot(slotIdx, "standby")
					globalMagnetBenchmarks.RecordRead(benchKey, probeElapsed, true)
					if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
						recordPatternProbeOutcome(benchKey, probeElapsed, false, nil, nil, false)
					}
					return
				}
				emitProbeSlot(slotIdx, "locked")
				globalMagnetBenchmarks.RecordTTFM(benchKey, probeElapsed)
				swarmMu.RLock()
				var probedAudioLangs, probedSubLangs []string
				hasPositionedSubs := false
				if generation == playbackGeneration {
					audioCount, subCount := 0, 0
					for _, st := range probedStreams[src] {
						if st.CodecType == "audio" {
							audioCount++
							if lang := canonicalLanguage(st.Tags.Language); lang != "" && lang != "und" {
								probedAudioLangs = append(probedAudioLangs, lang)
							}
						} else if st.CodecType == "subtitle" {
							subCount++
							if lang := canonicalLanguage(st.Tags.Language); lang != "" && lang != "und" {
								probedSubLangs = append(probedSubLangs, lang)
							}
							if st.CodecName == "ass" || st.CodecName == "ssa" {
								hasPositionedSubs = true
							}
						}
					}
					globalMagnetBenchmarks.RecordTrackRichness(benchKey, audioCount, subCount)
				}
				swarmMu.RUnlock()
				if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
					recordPatternProbeOutcome(benchKey, probeElapsed, true, probedAudioLangs, probedSubLangs, hasPositionedSubs)
				}
				broadcastStartupTelemetry()
				if !triggerReady() && firstReadyFired.Load() {
					prewarmNewlyDiscoveredSubtitles(src)
					swarmMu.Lock()
					sameGen := generation == playbackGeneration
					if sameGen {
						appendLateAudioLanguagesLocked()
					}
					swarmMu.Unlock()
					if sameGen {
						broadcastWSEvent("manifest", buildCurrentManifest())
					}
				}
			}(source)
		}
	}

	// 1. Fase Rápida: 3 workers paralelos com fast-standby (2.5s metadata / 3.5s probe)
	// para varrer rapidamente a fila até capturar a primeira fonte com entrega boa.
	fastMetaTimeout := 2500 * time.Millisecond
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		fastMetaTimeout = 5000 * time.Millisecond
	}
	fastMeta, cancelFast := context.WithTimeout(parent, fastMetaTimeout)
	_ = expandMediaSources(fastMeta, priorityMagnets, generation, scheduleProbeWith(inventory, probeSlots, false))
	cancelFast()

	if parent.Err() != nil {
		fastProbeWg.Wait()
		return
	}

	// 2. Se já conseguiu faixas na fase rápida, dispara imediatamente
	triggerReady()

	// 3. Fase Abrangente em Segundo Plano: usa parent (vida da sessão) sem timeout artificial
	// enquanto o usuário estiver assistindo, garantindo descoberta contínua de todas as fontes.
	bgCtx := parent
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		bgCtx = inventory
	}
	sources := expandMediaSources(bgCtx, orderedMagnets, generation, scheduleProbeWith(bgCtx, bgProbeSlots, true))
	if parent.Err() != nil {
		fastProbeWg.Wait()
		return
	}
	probeSources(bgCtx, sources, func(source string) {
		probedMu.Lock()
		alreadyProbed := probedFast[source]
		if !alreadyProbed {
			probedFast[source] = true
		}
		probedMu.Unlock()
		if !alreadyProbed {
			if os.Getenv("ANIRIUM_E2E_CHILD") != "1" && firstReadyFired.Load() {
				waitInitialWindowReady(bgCtx, generation)
			}
			select {
			case bgProbeSlots <- struct{}{}:
			case <-bgCtx.Done():
				return
			}
			defer func() { <-bgProbeSlots }()

			bgProbeTimeout := 5 * time.Second
			if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
				bgProbeTimeout = 25 * time.Second
			}
			magnetCtx, cancelMagnet := context.WithTimeout(bgCtx, bgProbeTimeout)
			probeMixFileContext(magnetCtx, source, generation)
			cancelMagnet()
			if recordProbeOutcome(source) && !triggerReady() && firstReadyFired.Load() {
				prewarmNewlyDiscoveredSubtitles(source)
				swarmMu.Lock()
				sameGen := generation == playbackGeneration
				if sameGen {
					appendLateAudioLanguagesLocked()
				}
				swarmMu.Unlock()
				if sameGen {
					broadcastWSEvent("manifest", buildCurrentManifest())
				}
			}
		} else {
			triggerReady()
		}
	})
	fastProbeWg.Wait()

	// 4. Passada de retry controlada (15s depois) para magnets que deram timeout de peer na 1ª rodada,
	// garantindo que vídeo/áudio/legendas de fontes mais lentas ainda entrem na mixagem ao vivo.
	if os.Getenv("ANIRIUM_E2E_CHILD") != "1" && parent.Err() == nil {
		failedMu.Lock()
		retryList := make([]string, 0, len(failedSources))
		for src := range failedSources {
			retryList = append(retryList, src)
		}
		failedMu.Unlock()
		if len(retryList) > 0 {
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-timer.C:
			case <-parent.Done():
				timer.Stop()
				return
			}
			probeSources(parent, retryList, func(source string) {
				select {
				case bgProbeSlots <- struct{}{}:
				case <-parent.Done():
					return
				}
				defer func() { <-bgProbeSlots }()
				magnetCtx, cancelMagnet := context.WithTimeout(parent, 20*time.Second)
				probeMixFileContext(magnetCtx, source, generation)
				cancelMagnet()
				if recordProbeOutcome(source) && !triggerReady() && firstReadyFired.Load() {
					prewarmNewlyDiscoveredSubtitles(source)
					swarmMu.Lock()
					sameGen := generation == playbackGeneration
					if sameGen {
						appendLateAudioLanguagesLocked()
					}
					swarmMu.Unlock()
					if sameGen {
						broadcastWSEvent("manifest", buildCurrentManifest())
					}
				}
			})
		}
	}
}
