package main

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/anacrolix/torrent"
)

func qualityPixels(quality string) int {
	if quality == "4k" {
		return 2160
	}
	if !strings.HasSuffix(quality, "p") {
		return 0
	}
	height, err := strconv.Atoi(strings.TrimSuffix(quality, "p"))
	if err != nil || height < 2 || height > 8640 || height%2 != 0 {
		return 0
	}
	return height
}

func qualityForHeight(height int) string {
	if height == 2160 {
		return "4k"
	}
	quality := strconv.Itoa(height) + "p"
	if qualityPixels(quality) == 0 {
		return "unknown"
	}
	return quality
}

func orderedExistingQualities(available []string) []string {
	heights := map[int]bool{}
	for _, quality := range available {
		if height := qualityPixels(quality); height > 0 {
			heights[height] = true
		}
	}
	ordered := make([]int, 0, len(heights))
	for height := range heights {
		ordered = append(ordered, height)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ordered)))
	qualities := make([]string, 0, len(ordered))
	for _, height := range ordered {
		qualities = append(qualities, qualityForHeight(height))
	}
	return qualities
}

// expandDownscaleQualities exposes standard lower-tier rungs (e.g. 720p, 480p)
// when a higher-resolution source is available, since FFmpeg can downscale on demand.
func expandDownscaleQualities(existing []string) []string {
	ordered := orderedExistingQualities(existing)
	if len(ordered) == 0 {
		return ordered
	}
	maxPixels := qualityPixels(ordered[0])
	if maxPixels <= 0 {
		return ordered
	}
	combined := append([]string{}, ordered...)
	for _, rung := range []string{"1080p", "720p", "480p"} {
		if qualityPixels(rung) < maxPixels {
			combined = append(combined, rung)
		}
	}
	return orderedExistingQualities(combined)
}

// selectStartupQuality chooses the initial variant to transcode for fast startup.
// Resolutions above 1080p (e.g. 4K/1440p) are kept available on-demand in the
// manifest, while automatic startup caps at 1080p so CPU transcoding stays ahead
// of real-time playback.
func selectStartupQuality(available []string) string {
	expanded := expandDownscaleQualities(available)
	if len(expanded) == 0 {
		return ""
	}
	for _, quality := range expanded {
		if pixels := qualityPixels(quality); pixels > 0 && pixels <= 1080 {
			return quality
		}
	}
	return expanded[0]
}

// The encoder maps the first video stream. A lower-resolution stream cannot
// contribute to a higher-quality variant simply because scaling is possible.
func videoSupportsQuality(streams []ffprobeStream, quality string) bool {
	minimum := qualityPixels(quality)
	if minimum == 0 {
		return false
	}
	for _, stream := range streams {
		if stream.CodecType == "video" && stream.Disposition.AttachedPic == 0 {
			return stream.Height >= minimum
		}
	}
	return false
}

func subtitleSourceComplete(ctx context.Context, source string) bool {
	resolved := resolveMediaSource(source)
	if torrentClient == nil || resolved.Magnet == "" || resolved.DirectURL != "" {
		return false
	}
	spec, err := torrent.TorrentSpecFromMagnetUri(resolved.Magnet)
	if err != nil || spec == nil {
		return false
	}
	tor, ok := torrentClient.Torrent(spec.InfoHash)
	if !ok || tor == nil || tor.Info() == nil {
		return false
	}
	file, err := selectSourceVideo(ctx, tor.Files(), source)
	return err == nil && file != nil && file.Length() > 0 && file.BytesCompleted() >= file.Length()
}

func localSourceCompletedBytes(source string) int64 {
	resolved := resolveMediaSource(source)
	if resolved.Magnet == "" {
		return 0
	}
	client := torrentClient
	if client == nil {
		return 0
	}
	spec, err := torrent.TorrentSpecFromMagnetUri(resolved.Magnet)
	if err != nil || spec == nil {
		return 0
	}
	tor, ok := client.Torrent(spec.InfoHash)
	if !ok || tor == nil || tor.Info() == nil {
		return 0
	}
	if resolved.FilePath != "" {
		for _, f := range tor.Files() {
			if f.Path() == resolved.FilePath {
				return f.BytesCompleted()
			}
		}
	}
	return tor.BytesCompleted()
}

// Caller supplies only the already compatible episode source set. Unknown
// lengths remain fallback candidates; they must not appear lighter than known
// files. Sources that already have substantial local cache on disk are always
// prioritized so playback generates buffer directly from the saved file.
func orderedVideoSources(sources []string, streams map[string][]ffprobeStream, quality string) []string {
	eligible := []string{}
	weights := map[string]int64{}
	cached := map[string]int64{}
	const minLocalCachePriorityBytes int64 = 4 << 20
	for _, source := range sources {
		if videoSupportsQuality(streams[source], quality) {
			eligible = append(eligible, source)
			weights[source] = resolveMediaSource(source).FileBytes
			cached[source] = localSourceCompletedBytes(source)
		}
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		ca, cb := cached[eligible[i]], cached[eligible[j]]
		aCached := ca >= minLocalCachePriorityBytes
		bCached := cb >= minLocalCachePriorityBytes
		if aCached != bCached {
			return aCached
		}
		if aCached && bCached && ca != cb {
			return ca > cb
		}
		a, b := weights[eligible[i]], weights[eligible[j]]
		if a <= 0 {
			return false
		}
		if b <= 0 {
			return true
		}
		return a < b
	})
	return eligible
}

// Ranking estimates whether observed swarm payload can sustain the actual
// selected episode's average bytes per second with headroom. It is not an ISP
// guarantee, and an unmeasured source is not classified as slow. Discovery and
// playback still validate episode identity and stream compatibility separately.
func orderedSustainableVideoSources(sources []string, streams map[string][]ffprobeStream, formats map[string]ffprobeOutput, quality string, capacity transferCapacity) []string {
	eligible := orderedVideoSources(sources, streams, quality)
	class := map[string]int{}
	for _, id := range eligible {
		class[id] = 1
		source := resolveMediaSource(id)
		hash, valid := normalizedMagnetHash(source.Magnet)
		_, duration, timingValid := sourceTiming(formats[id])
		rate := capacity.SwarmRates[hash]
		if !valid || !timingValid || duration <= 0 || source.FileBytes <= 0 || rate.Samples < 3 || rate.BytesPerSecond <= 0 {
			if valid {
				if benchScore, hasBench := globalMagnetBenchmarks.Score(hash); hasBench {
					if benchScore >= 65 {
						class[id] = 0
					} else if benchScore < 40 {
						class[id] = 2
					}
				}
			}
			continue
		}
		class[id] = 2
		if rate.BytesPerSecond >= 1.25*float64(source.FileBytes)/duration {
			class[id] = 0
		}
	}
	sort.SliceStable(eligible, func(i, j int) bool { return class[eligible[i]] < class[eligible[j]] })
	return eligible
}
