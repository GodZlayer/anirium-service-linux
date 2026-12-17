package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// Produce a bounded, independently decodable window on the episode timeline.
// Input must already be episode/source-set selected. This does not publish or
// replace any existing playlist; the demand scheduler owns that decision.
func transcodeVideoWindow(ctx context.Context, input, dir, quality string, start, duration float64) error {
	if qualityPixels(quality) == 0 || math.IsNaN(start) || math.IsInf(start, 0) || start < 0 || start > 86400 || math.Mod(start, 4) != 0 || math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 || duration > 24 || math.Mod(duration, 4) != 0 {
		return fmt.Errorf("invalid video window")
	}
	return runQueuedVideoInput(ctx, quality, func() error {
		return transcodeVideoWindowWithOwnedSlot(ctx, input, dir, quality, start, duration)
	})
}

func tryRemuxVideoWindow(ctx context.Context, input, dir string, start, duration float64) bool {
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return false
	}
	playlist := filepath.Join(dir, "index.m3u8")
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-ss", fmt.Sprint(start), "-i", input, "-t", fmt.Sprint(duration),
		"-map", "0:V:0", "-an",
		"-c:v", "copy", "-bsf:v", "h264_mp4toannexb",
		"-output_ts_offset", fmt.Sprint(start + windowTransportOffset),
		"-f", "hls", "-hls_time", "4", "-hls_segment_options", "mpegts_copyts=1",
		"-hls_flags", "independent_segments+temp_file", "-hls_playlist_type", "vod",
		"-start_number", fmt.Sprint(int(start / 4)),
		"-hls_segment_filename", filepath.Join(dir, "segment-%06d.ts"), playlist,
	}
	if err := mediaCommandContext(ctx, mediaTool("ffmpeg"), args...).Run(); err != nil {
		return false
	}
	segments, complete, err := readGeneratedHLS(playlist)
	if err != nil || !complete || len(segments) == 0 {
		return false
	}
	// Verify every remuxed segment is ~4s and total duration + first-segment PTS
	// align with the requested 4s window boundary. Variable-GOP MKVs that don't
	// have exact keyframes would otherwise trigger "continuous sequence denied".
	var totalDur float64
	for _, seg := range segments {
		d, parseErr := strconv.ParseFloat(seg.duration, 64)
		if parseErr != nil || d < 3.0 || d > 4.75 {
			return false
		}
		totalDur += d
	}
	if totalDur < duration-0.5 || totalDur > duration+0.75 {
		return false
	}
	if pts, ptsErr := segmentPacketPTS(ctx, segments[0].path, "v:0"); ptsErr == nil {
		expectedPTS := start + windowTransportOffset
		if math.Abs(pts-expectedPTS) > 0.25 {
			return false
		}
	}
	return true
}

func transcodeVideoWindowWithOwnedSlot(ctx context.Context, input, dir, quality string, start, duration float64, allowRemux ...bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Fast path: pure H.264 8-bit remux (-c:v copy) runs at 100x-300x realtime
	// with near-zero CPU. Falls back to libx264 only when source is incompatible.
	if len(allowRemux) > 0 && allowRemux[0] && tryRemuxVideoWindow(ctx, input, dir, start, duration) {
		return nil
	}
	preset := "ultrafast"
	cpuThreads := runtime.NumCPU()
	if cpuThreads < 4 {
		cpuThreads = 4
	} else if cpuThreads > 8 {
		cpuThreads = 8
	}
	threads := strconv.Itoa(cpuThreads)
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		preset = "veryfast"
		threads = "2"
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-ss", fmt.Sprint(start), "-i", input, "-t", fmt.Sprint(duration),
		"-map", "0:V:0", "-an", "-vf", "fps=24,scale=-2:" + qualityHeight(quality), "-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-preset"}
	if duration <= 4 || (duration <= 8 && os.Getenv("ANIRIUM_E2E_CHILD") != "1") {
		args = append(args, preset, "-tune", "zerolatency")
	} else {
		args = append(args, preset)
	}
	args = append(args, "-g", "96", "-keyint_min", "96", "-sc_threshold", "0",
		"-force_key_frames", "expr:gte(t,n_forced*4)", "-output_ts_offset", fmt.Sprint(start+windowTransportOffset),
		"-f", "hls", "-hls_time", "4", "-hls_segment_options", "mpegts_copyts=1", "-hls_flags", "independent_segments+temp_file", "-hls_playlist_type", "vod",
		"-start_number", fmt.Sprint(int(start/4)), "-hls_segment_filename", filepath.Join(dir, "segment-%06d.ts"), filepath.Join(dir, "index.m3u8"))
	return mediaCommandContext(ctx, mediaTool("ffmpeg"), boundedTranscodeArgs(args, threads)...).Run()
}
