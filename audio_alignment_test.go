package main

import (
	"context"
	"encoding/binary"
	"math"
	"os/exec"
	"path/filepath"
	"testing"
)

func makeSyntheticAudioPCM(sampleRate int, durationSec, shiftSec float64) []byte {
	total := int(float64(sampleRate) * durationSec)
	buf := make([]byte, total*2)
	// Non-periodic sequence of bursts so cross-correlation has a unique peak.
	bursts := []struct{ start, end, freq float64 }{
		{1.0, 1.35, 440},
		{2.1, 2.55, 660},
		{3.6, 3.85, 880},
		{4.9, 5.40, 520},
		{6.7, 7.10, 740},
		{8.2, 8.65, 390},
	}
	for i := 0; i < total; i++ {
		t := float64(i)/float64(sampleRate) - shiftSec
		var val float64
		for _, b := range bursts {
			if t >= b.start && t <= b.end {
				val = 16000 * math.Sin(2*math.Pi*b.freq*t)
				break
			}
		}
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(int16(val)))
	}
	return buf
}

func TestConfidentAudioOffsetDetectsPositiveAndNegativeShift(t *testing.T) {
	ref := makeSyntheticAudioPCM(audioAlignmentSampleRate, 10.0, 0)

	// Candidate delayed by +0.350s relative to reference.
	delayed := makeSyntheticAudioPCM(audioAlignmentSampleRate, 10.0, 0.350)
	offset, ok := confidentAudioOffset(ref, delayed, audioAlignmentSampleRate, 2.0)
	if !ok || math.Abs(offset-0.350) > 0.010 {
		t.Fatalf("expected offset ~+0.350s, got offset=%.4f ok=%t", offset, ok)
	}

	// Candidate ahead by -0.250s relative to reference.
	ahead := makeSyntheticAudioPCM(audioAlignmentSampleRate, 10.0, -0.250)
	offset, ok = confidentAudioOffset(ref, ahead, audioAlignmentSampleRate, 2.0)
	if !ok || math.Abs(offset-(-0.250)) > 0.010 {
		t.Fatalf("expected offset ~-0.250s, got offset=%.4f ok=%t", offset, ok)
	}

	// Silence must not produce a confident offset.
	silence := make([]byte, len(ref))
	if _, ok := confidentAudioOffset(ref, silence, audioAlignmentSampleRate, 2.0); ok {
		t.Fatal("silence should not produce a confident audio offset")
	}
}

func TestTranscodeAudioWindowWithOffsetAlignsShiftedAudio(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	input := filepath.Join(root, "shifted.mkv")
	// Tone starts at t=5.35s in the file (shifted +0.35s from expected t=5.00s).
	output, err := exec.Command(mediaTool("ffmpeg"), "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "aevalsrc='if(between(t,5.35,5.65),sin(2*PI*1000*t),0)':s=48000:d=10",
		"-c:a", "aac", input).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture: %v %s", err, output)
	}
	dir := filepath.Join(root, "aligned")
	// Window starts at 4.0s, with +0.35s offset -> tone should appear at 1.00s into the window.
	if err := transcodeAudioWindowWithOffset(ctx, input, dir, 0, audioOutputConfig{BitRate: 128000, SampleRate: 48000, Channels: 1}, 4, 4, 0.35); err != nil {
		t.Fatal(err)
	}
	decoded, err := exec.Command(mediaTool("ffmpeg"), "-v", "error", "-i", filepath.Join(dir, "index.m3u8"), "-ac", "1", "-ar", "48000", "-f", "s16le", "pipe:1").Output()
	if err != nil || len(decoded) < 2*48000*2 {
		t.Fatalf("decode: %v bytes=%d", err, len(decoded))
	}
	avgAmp := func(startSec, endSec float64) float64 {
		first := int(startSec * 48000)
		last := min(len(decoded)/2, int(endSec*48000))
		var sum float64
		for i := first; i < last; i++ {
			sum += math.Abs(float64(int16(binary.LittleEndian.Uint16(decoded[i*2:]))))
		}
		return sum / float64(max(1, last-first))
	}
	before := avgAmp(0.2, 0.8)
	during := avgAmp(1.05, 1.25)
	if before > 50 || during < 5000 {
		t.Fatalf("aligned tone not at expected 1.0s position: before=%.1f during=%.1f", before, during)
	}
}
