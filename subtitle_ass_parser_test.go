package main

import (
	"strings"
	"testing"
)

func TestConvertASSToEnrichedWebVTTPreservesPositioningAndRoles(t *testing.T) {
	ass := `[Script Info]
ScriptType: v4.00+
PlayResX: 1920
PlayResY: 1080

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, Alignment, MarginV
Style: Default,Arial,48,&H00FFFFFF,2,40
Style: Signs,Arial,42,&H00FFFFFF,8,30

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:05.00,0:00:09.00,Default,,0,0,0,,Normal bottom dialogue
Dialogue: 1,0:00:05.50,0:00:08.50,Default,,0,0,0,,Overlapping background voice
Dialogue: 0,0:00:10.00,0:00:14.00,Signs,,0,0,0,,{\pos(960,216)}Tokyo Station
Dialogue: 0,0:00:15.00,0:00:18.00,Default,,0,0,0,,{\an8}Top notice
Dialogue: 0,0:00:19.00,0:00:21.00,Signs,,0,0,0,,{\p1}m 0 0 l 100 0 100 100 0 100
`

	vtt, ok := convertASSToEnrichedWebVTT(ass, false)
	if !ok {
		t.Fatal("expected ASS conversion to succeed")
	}
	if strings.Contains(vtt, "m 0 0 l 100") {
		t.Fatalf("vector drawing commands leaked into VTT:\n%s", vtt)
	}
	if !strings.Contains(vtt, "line:20.0% position:50.0%") {
		t.Fatalf("expected \\pos(960,216) to map to line:20.0%% position:50.0%%, got:\n%s", vtt)
	}
	if !strings.Contains(vtt, "<c.complementary><c.an8>Tokyo Station</c></c>") {
		t.Fatalf("expected Signs cue to be tagged complementary, got:\n%s", vtt)
	}
	if !strings.Contains(vtt, "<c.complementary><c.an8>Top notice</c></c>") {
		t.Fatalf("expected \\an8 cue to be tagged complementary, got:\n%s", vtt)
	}

	cues, err := parseBundleCues(vtt, 0)
	if err != nil {
		t.Fatalf("parseBundleCues failed: %v", err)
	}
	if len(cues) != 4 {
		t.Fatalf("expected 4 cues (vector drawing dropped), got %d: %+v", len(cues), cues)
	}

	// Overlapping primary dialogue at 5.5s must STAY at bottom + dialogue (never ejected to top/complementary)
	if cues[0].Zone != "" && cues[0].Zone != "bottom" {
		t.Fatalf("expected primary dialogue cue at bottom, got %+v", cues[0])
	}
	if (cues[1].Zone != "" && cues[1].Zone != "bottom") || cues[1].Role == "complementary" {
		t.Fatalf("expected overlapping primary dialogue to stay at bottom+dialogue, got %+v", cues[1])
	}
	if cues[2].Zone != "pos" || cues[2].Role != "complementary" || cues[2].Pos == nil || *cues[2].Pos != 50.0 || cues[2].Anchor != 8 || cues[2].Text != "Tokyo Station" {
		t.Fatalf("expected positioned sign cue, got %+v", cues[2])
	}
	if cues[3].Zone != "top" || cues[3].Role != "complementary" || cues[3].Anchor != 8 || cues[3].Text != "Top notice" {
		t.Fatalf("expected \\an8 cue at top+complementary, got %+v", cues[3])
	}

	// Verify bundleVTT preserves positioning and complementary tags
	roundTrip := bundleVTT(cues, 0)
	if !strings.Contains(roundTrip, "line:20.0% position:50.0%") || !strings.Contains(roundTrip, "<c.complementary><c.an8>Tokyo Station</c></c>") {
		t.Fatalf("bundleVTT stripped positioning or complementary tags:\n%s", roundTrip)
	}
}

func TestConvertASSDefaultPlayResAndBottomPosDialogueStayPrimary(t *testing.T) {
	// Script omits PlayResX/PlayResY (libass default 384x288) and uses \pos(192,260) for bottom-center dialogue
	ass := `[Script Info]
ScriptType: v4.00+

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, Alignment, MarginV
Style: Default,Arial,20,&H00FFFFFF,2,10
Style: Signs,Arial,18,&H00FFFFFF,8,10

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:01.00,0:00:04.00,Default,,0,0,0,,{\pos(192,260)}Main bottom speech
Dialogue: 0,0:00:05.00,0:00:08.00,Signs,,0,0,0,,{\pos(192,50)}Sign at top
`
	vtt, ok := convertASSToEnrichedWebVTT(ass, false)
	if !ok {
		t.Fatal("expected ASS conversion to succeed")
	}
	cues, err := parseBundleCues(vtt, 0)
	if err != nil || len(cues) != 2 {
		t.Fatalf("unexpected cues: err=%v cues=%+v", err, cues)
	}
	if cues[0].Zone != "bottom" || cues[0].Role != "dialogue" {
		t.Fatalf("bottom \\pos dialogue was misclassified: %+v", cues[0])
	}
	if cues[1].Zone != "pos" || cues[1].Role != "complementary" {
		t.Fatalf("top sign was misclassified: %+v", cues[1])
	}
}
