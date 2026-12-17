package main

import (
	"os"
	"path/filepath"
	"testing"
)

func createDummyTrackBufferDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte("#EXTM3U\n#EXT-X-ENDLIST\n"), 0600); err != nil {
		t.Fatalf("write playlist: %v", err)
	}
	return dir
}

func TestIndependentVideoAndAudioTrackBuffers(t *testing.T) {
	const gen uint64 = 4242
	resetTrackBufferCache(gen)
	defer resetTrackBufferCache(gen + 1)

	video1080Dir := createDummyTrackBufferDir(t, "test-trackbuf-v1080-")
	audioJpnDir := createDummyTrackBufferDir(t, "test-trackbuf-ajpn-")

	if !storeTrackBuffer(trackBufferEntry{
		Generation:        gen,
		Kind:              "video",
		Variant:           "1080p",
		Start:             0,
		Duration:          24,
		DeliveredDuration: 24,
		Dir:               video1080Dir,
		Bandwidth:         4500000,
		VideoSource:       "src-1",
	}) {
		t.Fatal("expected 1080p video buffer to be stored")
	}
	if !storeTrackBuffer(trackBufferEntry{
		Generation:        gen,
		Kind:              "audio",
		Variant:           "jpn",
		Start:             0,
		Duration:          24,
		DeliveredDuration: 24,
		Dir:               audioJpnDir,
	}) {
		t.Fatal("expected jpn audio buffer to be stored")
	}

	// Switching video quality to 720p: audio buffer for jpn is still a HIT, video 720p is a MISS.
	if _, ok := lookupTrackBuffer(gen, "video", "720p", 0); ok {
		t.Fatal("expected 720p video buffer to be a miss before buffering")
	}
	if audioHit, ok := lookupTrackBuffer(gen, "audio", "jpn", 0); !ok || audioHit.Dir != audioJpnDir {
		t.Fatalf("expected jpn audio buffer to survive quality switch, got ok=%v", ok)
	}

	// Switching audio track to por: video buffer for 1080p is still a HIT, audio por is a MISS.
	if _, ok := lookupTrackBuffer(gen, "audio", "por", 0); ok {
		t.Fatal("expected por audio buffer to be a miss before buffering")
	}
	if videoHit, ok := lookupTrackBuffer(gen, "video", "1080p", 0); !ok || videoHit.Dir != video1080Dir {
		t.Fatalf("expected 1080p video buffer to survive audio switch, got ok=%v", ok)
	}

	// Independent intervals report each track's buffered coverage.
	if ahead := preparedPlaybackAhead(trackBufferIntervals(gen, "video", "1080p"), 0); ahead != 24 {
		t.Fatalf("expected 24s video ahead, got %v", ahead)
	}
	if ahead := preparedPlaybackAhead(trackBufferIntervals(gen, "audio", "jpn"), 0); ahead != 24 {
		t.Fatalf("expected 24s audio ahead, got %v", ahead)
	}

	// Generation reset clears entries and removes cached directories.
	resetTrackBufferCache(gen + 1)
	if _, ok := lookupTrackBuffer(gen, "video", "1080p", 0); ok {
		t.Fatal("expected cache miss after generation reset")
	}
	if _, err := os.Stat(video1080Dir); !os.IsNotExist(err) {
		t.Fatalf("expected cached video dir to be removed on reset, err=%v", err)
	}
	if _, err := os.Stat(audioJpnDir); !os.IsNotExist(err) {
		t.Fatalf("expected cached audio dir to be removed on reset, err=%v", err)
	}
}

func TestTrackBufferMidWindowSliceOnAudioReturn(t *testing.T) {
	const gen uint64 = 5252
	resetTrackBufferCache(gen)
	defer resetTrackBufferCache(gen + 1)

	audioJpnDir, err := os.MkdirTemp("", "test-trackbuf-slice-")
	if err != nil {
		t.Fatalf("mkdir temp: %v", err)
	}
	// 6 segments of 4s each (0..24s)
	playlist := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n"
	for i := 0; i < 6; i++ {
		name := filepath.Join(audioJpnDir, "segment-00000"+string(rune('0'+i))+".ts")
		if err := os.WriteFile(name, []byte("tsdata"), 0600); err != nil {
			t.Fatalf("write seg: %v", err)
		}
		playlist += "#EXTINF:4.000,\n" + filepath.Base(name) + "\n"
	}
	playlist += "#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(audioJpnDir, "index.m3u8"), []byte(playlist), 0600); err != nil {
		t.Fatalf("write playlist: %v", err)
	}

	if !storeTrackBuffer(trackBufferEntry{
		Generation:        gen,
		Kind:              "audio",
		Variant:           "jpn",
		Start:             0,
		Duration:          24,
		DeliveredDuration: 24,
		Dir:               audioJpnDir,
	}) {
		t.Fatal("expected jpn audio buffer to be stored")
	}

	// Switch to por at 12s (miss), then return to jpn at 16s (mid-window slice hit: 16..24s = 8s).
	sliceRoot := t.TempDir()
	if _, ok := lookupTrackBuffer(gen, "audio", "por", 12, sliceRoot); ok {
		t.Fatal("expected por audio to be a miss")
	}
	hit, ok := lookupTrackBuffer(gen, "audio", "jpn", 16, sliceRoot)
	if !ok {
		t.Fatal("expected jpn audio mid-window slice to be a hit when returning to previous track")
	}
	if hit.Start != 16 || hit.DeliveredDuration != 8 {
		t.Fatalf("expected sliced jpn audio 16..24 (8s), got start=%v delivered=%v", hit.Start, hit.DeliveredDuration)
	}
	segs, complete, err := readGeneratedHLS(filepath.Join(hit.Dir, "index.m3u8"))
	if err != nil || !complete || len(segs) != 2 {
		t.Fatalf("expected 2 valid sliced segments, got len=%d complete=%v err=%v", len(segs), complete, err)
	}
}

func TestTrackBufferCoverageRejectsShortEarlierWindow(t *testing.T) {
	short := &trackBufferEntry{Start: 20, Duration: 4, DeliveredDuration: 4}
	if trackBufferCoversRequest(short, 20, 12) {
		t.Fatal("a four-second audio buffer must not satisfy a twelve-second window")
	}
	if !trackBufferCoversRequest(short, 20, 4) {
		t.Fatal("matching window should remain reusable")
	}
	endOfEpisode := &trackBufferEntry{Start: 20, Duration: 12, DeliveredDuration: 8}
	if trackBufferCoversRequest(endOfEpisode, 20, 12) {
		t.Fatal("requested duration must not be mistaken for delivered duration")
	}
	if !trackBufferCoversRequest(endOfEpisode, 20, 8) {
		t.Fatal("the delivered part should cover a verified eight-second final interval")
	}
}
