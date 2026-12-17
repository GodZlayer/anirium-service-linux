package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"time"
)

const (
	audioAlignmentSampleRate   = 8000
	audioAlignmentMaxOffsetSec = 5.0
	audioAlignmentMinApplySec  = 0.025
)

type audioOffsetCacheKey struct {
	videoSource string
	audioSource string
}

type audioOffsetCacheEntry struct {
	offset    float64
	confident bool
}

var (
	audioOffsetCacheMu sync.Mutex
	audioOffsetCache   = map[audioOffsetCacheKey]audioOffsetCacheEntry{}
)

// extractAudioAlignmentPCM decodes a short mono 8 kHz s16le snippet from a
// media input starting at startSec for durationSec.
func extractAudioAlignmentPCM(parent context.Context, input string, streamIndex int, startSec, durationSec float64) ([]byte, error) {
	if streamIndex < 0 || durationSec <= 0 {
		return nil, fmt.Errorf("invalid alignment extraction parameters")
	}
	release, err := acquireMediaSlot(parent, videoSignatureSlots)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-threads", "1", "-filter_threads", "1",
		"-ss", fmt.Sprintf("%.3f", max(0, startSec)),
		"-i", input,
		"-t", fmt.Sprintf("%.3f", durationSec),
		"-map", fmt.Sprintf("0:%d", streamIndex),
		"-vn",
		"-ac", "1", "-ar", fmt.Sprint(audioAlignmentSampleRate),
		"-f", "s16le", "-",
	}
	data, err := mediaCommandContext(ctx, mediaTool("ffmpeg"), args...).Output()
	if err != nil {
		return nil, err
	}
	if len(data) < audioAlignmentSampleRate*2*3 || len(data)%2 != 0 {
		return nil, fmt.Errorf("insufficient audio alignment pcm")
	}
	return data, nil
}

// confidentAudioOffset estimates the constant time shift delta (in seconds)
// such that candidate(t + delta) aligns with reference(t).
// Positive delta means candidate is delayed relative to reference, so seeking
// candidate to (start + delta) aligns it to reference's timeline.
func confidentAudioOffset(refPCM, candPCM []byte, sampleRate int, maxOffsetSec float64) (float64, bool) {
	if sampleRate <= 0 || maxOffsetSec <= 0 || len(refPCM)%2 != 0 || len(candPCM)%2 != 0 {
		return 0, false
	}
	frameSamples := sampleRate / 100 // 10 ms per envelope frame
	if frameSamples <= 0 {
		return 0, false
	}
	refEnv := pcmRMSEnvelope(refPCM, frameSamples)
	candEnv := pcmRMSEnvelope(candPCM, frameSamples)
	minOverlapFrames := 300 // require at least 3.0s overlap
	if len(refEnv) < minOverlapFrames || len(candEnv) < minOverlapFrames {
		return 0, false
	}
	maxLag := int(math.Round(maxOffsetSec * 100))
	if maxLag > len(refEnv)-minOverlapFrames {
		maxLag = len(refEnv) - minOverlapFrames
	}
	if maxLag > len(candEnv)-minOverlapFrames {
		maxLag = len(candEnv) - minOverlapFrames
	}
	if maxLag < 1 {
		return 0, false
	}

	bestLag := 0
	bestCorr := -1.0
	corrs := make([]float64, 2*maxLag+1)
	for lag := -maxLag; lag <= maxLag; lag++ {
		r := envelopeNCC(refEnv, candEnv, lag, minOverlapFrames)
		corrs[lag+maxLag] = r
		if r > bestCorr {
			bestCorr = r
			bestLag = lag
		}
	}
	if bestCorr < 0.65 {
		return 0, false
	}
	// Ensure the peak is unambiguous: no unrelated peak >= 150ms away may rival it.
	secondBest := -1.0
	for lag := -maxLag; lag <= maxLag; lag++ {
		if int(math.Abs(float64(lag-bestLag))) < 15 {
			continue
		}
		if corrs[lag+maxLag] > secondBest {
			secondBest = corrs[lag+maxLag]
		}
	}
	if bestCorr-secondBest < 0.12 {
		return 0, false
	}

	// Refine at 1 ms resolution around bestLag*10ms using 1 ms RMS envelope.
	fineFrameSamples := max(1, sampleRate/1000)
	refFine := pcmRMSEnvelope(refPCM, fineFrameSamples)
	candFine := pcmRMSEnvelope(candPCM, fineFrameSamples)
	centerFine := bestLag * 10
	bestFineLag := centerFine
	bestFineCorr := -1.0
	for lag := centerFine - 15; lag <= centerFine+15; lag++ {
		r := envelopeNCC(refFine, candFine, lag, 3000)
		if r > bestFineCorr {
			bestFineCorr = r
			bestFineLag = lag
		}
	}
	if bestFineCorr < 0.60 {
		return float64(bestLag) / 100.0, true
	}
	return float64(bestFineLag) / 1000.0, true
}

func pcmRMSEnvelope(pcm []byte, frameSamples int) []float64 {
	totalSamples := len(pcm) / 2
	frames := totalSamples / frameSamples
	if frames <= 0 {
		return nil
	}
	env := make([]float64, frames)
	for f := 0; f < frames; f++ {
		var sumSq float64
		base := f * frameSamples * 2
		for s := 0; s < frameSamples; s++ {
			v := float64(int16(binary.LittleEndian.Uint16(pcm[base+s*2:])))
			sumSq += v * v
		}
		env[f] = math.Sqrt(sumSq / float64(frameSamples))
	}
	return env
}

// envelopeNCC computes zero-mean normalized cross-correlation between ref[i] and cand[i+lag].
func envelopeNCC(ref, cand []float64, lag, minOverlap int) float64 {
	refStart := 0
	candStart := lag
	if candStart < 0 {
		refStart = -candStart
		candStart = 0
	}
	overlap := min(len(ref)-refStart, len(cand)-candStart)
	if overlap < minOverlap {
		return -1
	}
	var sumA, sumB, aa, bb, ab float64
	for i := 0; i < overlap; i++ {
		a := ref[refStart+i]
		b := cand[candStart+i]
		sumA += a
		sumB += b
		aa += a * a
		bb += b * b
		ab += a * b
	}
	n := float64(overlap)
	varA := aa - sumA*sumA/n
	varB := bb - sumB*sumB/n
	if varA <= 1e-6 || varB <= 1e-6 {
		return -1
	}
	return (ab - sumA*sumB/n) / math.Sqrt(varA*varB)
}

// resolveCrossSourceAudioOffset returns the cached or freshly measured time
// offset between videoSource's reference audio and audioSource.
func resolveCrossSourceAudioOffset(ctx context.Context, inputs *mediaInputCache, videoSource string, videoAudioStream int, audioSource string, audioStream int, sampleStart float64) (float64, bool) {
	if inputs == nil || videoSource == "" || audioSource == "" || videoSource == audioSource || videoAudioStream < 0 || audioStream < 0 {
		return 0, false
	}
	key := audioOffsetCacheKey{videoSource: videoSource, audioSource: audioSource}
	audioOffsetCacheMu.Lock()
	if entry, exists := audioOffsetCache[key]; exists {
		audioOffsetCacheMu.Unlock()
		return entry.offset, entry.confident
	}
	audioOffsetCacheMu.Unlock()

	refInput, refRelease, err := inputs.acquire(ctx, videoSource, 0)
	if err != nil {
		return 0, false
	}
	defer refRelease()
	candInput, candRelease, err := inputs.acquire(ctx, audioSource, 0)
	if err != nil {
		return 0, false
	}
	defer candRelease()

	refPCM, err := extractAudioAlignmentPCM(ctx, refInput, videoAudioStream, sampleStart, 12.0)
	if err != nil {
		return 0, false
	}
	candPCM, err := extractAudioAlignmentPCM(ctx, candInput, audioStream, sampleStart, 12.0)
	if err != nil {
		return 0, false
	}
	offset, ok := confidentAudioOffset(refPCM, candPCM, audioAlignmentSampleRate, audioAlignmentMaxOffsetSec)
	audioOffsetCacheMu.Lock()
	audioOffsetCache[key] = audioOffsetCacheEntry{offset: offset, confident: ok}
	audioOffsetCacheMu.Unlock()
	if ok {
		appendLog(fmt.Sprintf("[AudioSync] cross-source offset=%.3fs video=%s audio=%s", offset, sourceStorageKey(videoSource), sourceStorageKey(audioSource)))
	}
	return offset, ok
}

func referenceAudioStreamForSource(source, preferredLang string, alternatives []AudioCandidate) int {
	fallback := -1
	for _, alt := range alternatives {
		if alt.Source != source || alt.Commentary || alt.StreamIndex < 0 {
			continue
		}
		if preferredLang != "" && alt.Language == preferredLang {
			return alt.StreamIndex
		}
		if fallback < 0 {
			fallback = alt.StreamIndex
		}
	}
	return fallback
}
