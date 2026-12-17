package main

import "testing"

func TestAudioPolicySelectsOneAllowedTrackPerLanguage(t *testing.T) {
	candidates := []AudioCandidate{
		{Language: "por", Source: "small", Codec: "aac", BitRate: 128000, Channels: 2, SampleRate: 48000},
		{Language: "por", Source: "better", Codec: "aac", BitRate: 256000, Channels: 2, SampleRate: 48000},
		{Language: "por", Source: "too-heavy", Codec: "flac", BitRate: 1500000, Channels: 6, SampleRate: 96000},
		{Language: "eng", Source: "english", Codec: "aac", BitRate: 192000, Channels: 2, SampleRate: 48000},
		{Language: "jpn", Source: "unknown-bitrate", Codec: "aac", Channels: 2},
	}
	selected := selectAudioCandidates(candidates, AudioPolicy{MaxBitRate: 320000, MaxChannels: 2, MaxSampleRate: 48000})
	if len(selected) != 2 || selected[0].Source != "better" || selected[1].Source != "english" {
		t.Fatalf("unexpected selection: %+v", selected)
	}
	unrestricted := selectAudioCandidates(candidates, AudioPolicy{})
	if unrestricted[0].Source != "too-heavy" {
		t.Fatal("highest quality allowed was not preferred")
	}
}

func TestAudioInventoryUsesContainerLanguageAndExactIndex(t *testing.T) {
	stream := ffprobeStream{Index: 7, CodecType: "audio", CodecName: "aac", Channels: 2, BitRate: "192000", SampleRate: "48000"}
	stream.Tags.Language = "pt-BR"
	stream.Tags.Title = "Misleading English Release"
	candidates := audioCandidates([]string{"source"}, map[string][]ffprobeStream{"source": {stream, {Index: 8, CodecType: "video"}}})
	if len(candidates) != 1 || candidates[0].Language != "por" || candidates[0].StreamIndex != 7 || candidates[0].BitRate != 192000 {
		t.Fatalf("bad inventory: %+v", candidates)
	}
}

func TestLateAudioDiscoveryPreservesPublishedTrack(t *testing.T) {
	swarmMu.Lock()
	defer swarmMu.Unlock()
	oldLinks, oldStreams := activeLinks, probedStreams
	oldCandidates, oldAudios := selectedAudioCandidates, currentMixAudios
	oldPolicy, oldFrozen := selectedAudioPolicy, audioSelectionFrozen
	defer func() {
		activeLinks, probedStreams = oldLinks, oldStreams
		selectedAudioCandidates, currentMixAudios = oldCandidates, oldAudios
		selectedAudioPolicy, audioSelectionFrozen = oldPolicy, oldFrozen
	}()
	initial := ffprobeStream{Index: 1, CodecType: "audio", CodecName: "aac", Channels: 2, BitRate: "128000"}
	initial.Tags.Language = "jpn"
	laterJapanese := ffprobeStream{Index: 2, CodecType: "audio", CodecName: "flac", Channels: 2, BitRate: "900000"}
	laterJapanese.Tags.Language = "jpn"
	laterPortuguese := ffprobeStream{Index: 3, CodecType: "audio", CodecName: "aac", Channels: 2, BitRate: "128000"}
	laterPortuguese.Tags.Language = "por"
	activeLinks = []string{"initial"}
	probedStreams = map[string][]ffprobeStream{"initial": {initial}}
	audioSelectionFrozen = false
	refreshAudioSelectionLocked()
	if len(selectedAudioCandidates) != 1 || selectedAudioCandidates[0].Source != "initial" {
		t.Fatalf("initial track not selected: %+v", selectedAudioCandidates)
	}
	audioSelectionFrozen = true
	activeLinks = append(activeLinks, "later")
	probedStreams["later"] = []ffprobeStream{laterJapanese, laterPortuguese}

	appendLateAudioLanguagesLocked()

	if len(selectedAudioCandidates) != 2 || selectedAudioCandidates[0].Source != "initial" || selectedAudioCandidates[1].Language != "por" {
		t.Fatalf("published track replaced or late language lost: %+v", selectedAudioCandidates)
	}
}
