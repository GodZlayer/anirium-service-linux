package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var subtitleAnchorClass = regexp.MustCompile(`(?s)<c\.an([1-9])>(.*?)</c>`)

// All text streams share one demuxer/input read. Outputs remain private until
// the bounded process completes; silence is a successful empty interval.
func extractSubtitleBatch(ctx context.Context, cache *mediaInputCache, source string, tracks []SubtitleTrack, start float64) map[int]string {
	return extractSubtitleSpan(ctx, cache, source, tracks, start, 60)
}

func extractSubtitleSpan(ctx context.Context, cache *mediaInputCache, source string, tracks []SubtitleTrack, start, span float64) map[int]string {
	result := map[int]string{}
	if span <= 0 {
		return result
	}
	missing := []SubtitleTrack{}
	for _, track := range tracks {
		if span == 60 {
			if content, ok := cache.cachedSubtitleWindow(subtitleWindowKey{source, track.StreamIndex, start}); ok {
				result[track.StreamIndex] = content
				continue
			}
		}
		if content, ok := cache.cachedSubtitleWindow(subtitleWindowKey{source, track.StreamIndex, -1}); ok {
			if normalized, err := normalizeWebVTTWindowNaturalTail(content, start, span); err == nil {
				result[track.StreamIndex] = normalized
				continue
			}
		}
		missing = append(missing, track)
	}
	tracks = missing
	if len(tracks) == 0 {
		return result
	}
	cache.retryFailed([]string{source})
	path, release, err := cache.acquire(ctx, source, 0)
	if err != nil {
		return result
	}
	defer release()
	dir, err := os.MkdirTemp("", "anirium-subtitles-")
	if err != nil {
		return result
	}
	defer os.RemoveAll(dir)
	// Limit input demuxing too: sparse subtitle streams must not force a scan
	// to the next distant subtitle packet merely to close their output.
	// Add an 8s tail margin so cues starting inside [start, start+span) retain
	// their full natural end timestamp instead of being chopped at the boundary.
	tailMargin := 8.0
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-copyts", "-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", span+tailMargin), "-i", path, "-vn", "-an"}
	for _, track := range tracks {
		if track.CodecName == "ass" || track.CodecName == "ssa" {
			args = append(args, "-map", fmt.Sprintf("0:%d", track.StreamIndex), "-to", fmt.Sprintf("%.3f", start+span+tailMargin), "-c:s", "ass", "-f", "ass", filepath.Join(dir, fmt.Sprintf("%d.ass", track.StreamIndex)))
		} else {
			args = append(args, "-map", fmt.Sprintf("0:%d", track.StreamIndex), "-to", fmt.Sprintf("%.3f", start+span+tailMargin), "-c:s", "webvtt", "-f", "webvtt", filepath.Join(dir, fmt.Sprintf("%d.vtt", track.StreamIndex)))
		}
	}
	if len(tracks) == 0 {
		return result
	}
	err = mediaCommandContext(ctx, mediaTool("ffmpeg"), args...).Run()
	if err != nil && ctx.Err() != context.DeadlineExceeded {
		return result
	}
	if ctx.Err() == context.Canceled {
		return result
	}
	for _, track := range tracks {
		if track.CodecName == "ass" || track.CodecName == "ssa" {
			assPath := filepath.Join(dir, fmt.Sprintf("%d.ass", track.StreamIndex))
			info, statErr := os.Stat(assPath)
			if statErr != nil || info.Size() > 1<<20 {
				continue
			}
			rawASS, readErr := os.ReadFile(assPath)
			if readErr != nil {
				continue
			}
			if converted, ok := convertASSToEnrichedWebVTT(string(rawASS), track.Forced); ok {
				if normalized, normErr := normalizeWebVTTWindowNaturalTail(converted, start, span); normErr == nil {
					result[track.StreamIndex] = normalized
				}
			}
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("%d.vtt", track.StreamIndex))
		info, err := os.Stat(path)
		if err != nil || info.Size() > 512<<10 {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if normalized, err := normalizeWebVTTWindowNaturalTail(string(raw), start, span); err == nil {
			result[track.StreamIndex] = normalized
		}
	}
	return result
}

func parseBundleCues(vtt string, offset float64) ([]subtitleCue, error) {
	if len(vtt) > 16<<20 || !strings.HasPrefix(strings.TrimPrefix(vtt, "\ufeff"), "WEBVTT") {
		return nil, fmt.Errorf("invalid subtitle")
	}
	cues := []subtitleCue{}
	for _, block := range strings.Split(strings.ReplaceAll(vtt, "\r\n", "\n"), "\n\n") {
		lines := strings.Split(block, "\n")
		for index, line := range lines {
			if !strings.Contains(line, "-->") {
				continue
			}
			times := strings.SplitN(line, "-->", 2)
			endFields := strings.Fields(times[1])
			if len(endFields) == 0 {
				return nil, fmt.Errorf("invalid timing")
			}
			a, e1 := parseWebVTTMillis(strings.TrimSpace(times[0]))
			z, e2 := parseWebVTTMillis(endFields[0])
			if e1 != nil || e2 != nil || a < 0 || z > 86400000 {
				return nil, fmt.Errorf("invalid timing")
			}
			if z <= a {
				break
			}
			text := strings.TrimSpace(strings.Join(lines[index+1:], "\n"))
			if text != "" {
				if len(cues) >= 100000 {
					return nil, fmt.Errorf("subtitle cue limit exceeded")
				}
				var linePtr, posPtr *float64
				align := ""
				zone := ""
				role := ""
				anchor := 0
				for _, setting := range endFields[1:] {
					if strings.HasPrefix(setting, "line:") {
						rawVal := strings.TrimSuffix(strings.TrimPrefix(setting, "line:"), "%")
						if v, err := strconv.ParseFloat(rawVal, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
							if strings.HasSuffix(setting, "%") {
								clamped := clampPercent(v)
								linePtr = &clamped
							} else if v >= 0 && v <= 20 {
								topPct := clampPercent(v * 5.0)
								linePtr = &topPct
							}
						}
					} else if strings.HasPrefix(setting, "position:") {
						rawVal := strings.TrimSuffix(strings.TrimPrefix(setting, "position:"), "%")
						if v, err := strconv.ParseFloat(rawVal, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
							clamped := clampPercent(v)
							posPtr = &clamped
						}
					} else if strings.HasPrefix(setting, "align:") {
						align = strings.TrimPrefix(setting, "align:")
					}
				}
				if match := subtitleAnchorClass.FindStringSubmatch(text); len(match) == 3 {
					anchor, _ = strconv.Atoi(match[1])
					text = subtitleAnchorClass.ReplaceAllString(text, "$2")
				}
				if strings.HasPrefix(text, "<c.complementary>") && strings.HasSuffix(text, "</c>") {
					role = "complementary"
					text = strings.TrimPrefix(text, "<c.complementary>")
					text = strings.TrimSuffix(text, "</c>")
					text = strings.TrimSpace(text)
				}
				if linePtr != nil && posPtr != nil {
					zone = "pos"
					if role == "" && (*linePtr < 72.0 || *posPtr < 22.0 || *posPtr > 78.0) {
						role = "complementary"
					}
				} else if linePtr != nil && *linePtr <= 30.0 {
					zone = "top"
					if role == "" {
						role = "complementary"
					}
				} else {
					zone = "bottom"
					if role == "" {
						role = "dialogue"
					}
				}
				if text != "" {
					cues = append(cues, subtitleCue{
						Start:  float64(a)/1000 + offset,
						End:    float64(z)/1000 + offset,
						Text:   text,
						Zone:   zone,
						Role:   role,
						Line:   linePtr,
						Pos:    posPtr,
						Align:  align,
						Anchor: anchor,
					})
				}
			}
			break
		}
	}
	return cues, nil
}
