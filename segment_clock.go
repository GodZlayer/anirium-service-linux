package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
)

// One common positive transport origin for window encoders. Without explicit
// MPEG-TS timestamp preservation, independent muxers shift video B-frame DTS
// and AAC priming by different amounts, especially in the first window.
const windowTransportOffset = 1.4

func segmentPacketPTS(parent context.Context, path, stream string) (float64, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	data, err := mediaCommandContext(ctx, mediaTool("ffprobe"), "-v", "error", "-select_streams", stream,
		"-show_entries", "packet=pts_time,dts_time", "-of", "json", path).Output()
	if err != nil {
		return 0, err
	}
	var result struct {
		Packets []struct {
			PTS string `json:"pts_time"`
			DTS string `json:"dts_time"`
		} `json:"packets"`
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.Packets) == 0 {
		return 0, fmt.Errorf("segment has no valid clock packet")
	}
	pts, err := strconv.ParseFloat(result.Packets[0].PTS, 64)
	if err != nil || math.IsNaN(pts) || math.IsInf(pts, 0) {
		return 0, fmt.Errorf("invalid segment clock")
	}
	var previous float64
	for index, packet := range result.Packets {
		dts, err := strconv.ParseFloat(packet.DTS, 64)
		if err != nil || math.IsNaN(dts) || math.IsInf(dts, 0) {
			return 0, fmt.Errorf("invalid segment decode timestamp")
		}
		if index > 0 && (dts < previous-0.001 || dts-previous > 0.5) {
			return 0, fmt.Errorf("discontinuous segment decode timeline")
		}
		previous = dts
	}
	return pts, nil
}

// Validate the complete segment: the first packets may be aligned even when
// audio ends early and the browser cannot play the remainder of the video.
func validateMuxedSegmentCoverage(parent context.Context, path string) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	data, err := mediaCommandContext(ctx, mediaTool("ffprobe"), "-v", "error",
		"-show_entries", "packet=codec_type,pts_time,duration_time", "-of", "json", path).Output()
	if err != nil {
		return err
	}
	var result struct {
		Packets []struct {
			CodecType string `json:"codec_type"`
			PTS       string `json:"pts_time"`
			Duration  string `json:"duration_time"`
		} `json:"packets"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	type coverage struct {
		first, last float64
		found       bool
	}
	var video, audio coverage
	for _, packet := range result.Packets {
		var current *coverage
		switch packet.CodecType {
		case "video":
			current = &video
		case "audio":
			current = &audio
		default:
			continue
		}
		pts, parseErr := strconv.ParseFloat(packet.PTS, 64)
		if parseErr != nil || math.IsNaN(pts) || math.IsInf(pts, 0) {
			continue
		}
		duration, _ := strconv.ParseFloat(packet.Duration, 64)
		if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
			duration = 0
		}
		if !current.found || pts < current.first {
			current.first = pts
		}
		if !current.found || pts+duration > current.last {
			current.last = pts + duration
		}
		current.found = true
	}
	if !video.found || !audio.found || math.Abs(video.first-audio.first) > 0.25 || audio.last < video.last-0.35 {
		return fmt.Errorf("muxed segment has incomplete audio coverage")
	}
	return nil
}
