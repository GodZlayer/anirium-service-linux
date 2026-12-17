package main

import (
	"reflect"
	"testing"
)

func TestEpisodeInventoryRetainsAllMatchingVersions(t *testing.T) {
	paths := []string{"Show S01E03 [720p].mkv", "Show S01E03 [1080p].mp4", "Show S02E03.mkv", "Show S01E04.mkv", "Show S01E03.por.srt"}
	if got := matchingEpisodePaths(paths, 3, 1); !reflect.DeepEqual(got, []int{0, 1}) {
		t.Fatalf("lost versions or wrong episode: %v", got)
	}
	if got := matchingEpisodePaths([]string{"release.mkv", "unknown.mp4"}, 3, 1); len(got) != 0 {
		t.Fatalf("unidentified batch included: %v", got)
	}
	if got := matchingEpisodePaths(paths, 0, 1); len(got) != 0 {
		t.Fatal("invalid episode inventoried")
	}
}

func TestEpisodeInventoryRecognizesAbsoluteNumberWithoutOverridingSeason(t *testing.T) {
	paths := []string{"Show - 15.mkv", "Show S02E03.mkv", "Show S01E15.mkv", "Show - 16.mkv"}

	if got := matchingEpisodePaths(paths, 3, 2, 15); !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("absolute and seasonal matches incorrect: %v", got)
	}
	if got := matchingEpisodePaths([]string{"Show - 03.mkv", "Show - 15.mkv"}, 3, 2, 15); len(got) != 0 {
		t.Fatalf("ambiguous local and absolute numbers accepted: %v", got)
	}
	if got := matchingEpisodePaths([]string{"Show - 15.mkv"}, 3, 2, 15); !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("single-file absolute episode rejected: %v", got)
	}
	if got := matchingEpisodePaths([]string{"Show - 16.mkv"}, 3, 2, 15); len(got) != 0 {
		t.Fatalf("different episode accepted: %v", got)
	}
}

func TestExplicitFileRejectsContradictoryEpisodeMetadata(t *testing.T) {
	wanted := episodeContext{Season: 2, Episode: 3, AbsoluteEpisode: 15}
	for _, path := range []string{"Show S01E03.mkv", "Show S02E04.mkv", "Show - 16.mkv"} {
		if !episodePathContradicts(path, wanted) {
			t.Errorf("conflicting file accepted: %s", path)
		}
	}
	for _, path := range []string{"video.mkv", "Show S02E03.mkv", "Show - 15.mkv"} {
		if episodePathContradicts(path, wanted) {
			t.Errorf("eligible file rejected: %s", path)
		}
	}
}

func TestEpisodeFilesRejectConflictingAdditionalNumbers(t *testing.T) {
	wanted := episodeContext{Season: 1, Episode: 4, AbsoluteEpisode: 16, MappedSeason: 2, MappedEpisode: 4, SeasonUnverified: true}
	for _, path := range []string{"Show S02E04 S02E05.mkv", "Show S02E04 S03E04.mkv", "Show S02E04 Episode 05.mkv", "Show S02E04 Season 3.mkv", "Show Season 3 Episode 04.mkv", "Show Season 2 Episode 16.mkv", "Show Season 2 Episode 16v2.mkv", "Show S02E05v2.mkv"} {
		if !episodePathContradicts(path, wanted) || len(matchingEpisodePaths([]string{path}, 4, 0, 16, 2, 4)) != 0 {
			t.Errorf("conflicting episode file accepted: %s", path)
		}
	}
	for _, path := range []string{"Show S02E04 Episode 16.mkv", "Show Season 2 Episode 04.mkv", "Show Temporada 2 Episódio 04.mkv", "Show Season 2 Episode 04v2.mkv", "Show S02E04v2.mkv"} {
		if episodePathContradicts(path, wanted) || !reflect.DeepEqual(matchingEpisodePaths([]string{path}, 4, 0, 16, 2, 4), []int{0}) {
			t.Errorf("compatible episode file rejected: %s", path)
		}
	}
	mapped := episodeContext{Season: 1, Episode: 4, AbsoluteEpisode: 50, MappedSeason: 2, MappedEpisode: 16, SeasonUnverified: true}
	if episodePathContradicts("Show Season 2 Episode 16.mkv", mapped) || !reflect.DeepEqual(matchingEpisodePaths([]string{"Show Season 2 Episode 16.mkv"}, 4, 0, 50, 2, 16), []int{0}) {
		t.Error("confirmed season-specific episode number rejected")
	}
}

func TestEpisodeFilesRespectSeasonNamedByContainingFolder(t *testing.T) {
	wanted := episodeContext{Season: 1, Episode: 4, AbsoluteEpisode: 16, MappedSeason: 2, MappedEpisode: 4, SeasonUnverified: true}
	for _, path := range []string{"Show/Season 3/Show - 04.mkv", `Show\Temporada 3\Show - 04.mkv`, "Show/3rd Season/Show - 04.mkv", "Show 3rd Season Episode 04.mkv", "Show/Season 2/S03E04.mkv", "Show/Season 2/Episode 16.mkv"} {
		if !episodePathContradicts(path, wanted) || len(matchingEpisodePaths([]string{path}, 4, 0, 16, 2, 4)) != 0 {
			t.Errorf("conflicting folder season accepted: %s", path)
		}
	}
	for _, path := range []string{"Show/Season 2/Show - 04.mkv", `Show\Temporada 2\Episode 04.mkv`, "Show/2nd Season/Show - 04.mkv", "Show 2nd Season Episode 04.mkv", "Show/Season 2/Show - 16.mkv"} {
		if episodePathContradicts(path, wanted) || !reflect.DeepEqual(matchingEpisodePaths([]string{path}, 4, 0, 16, 2, 4), []int{0}) {
			t.Errorf("matching folder season rejected: %s", path)
		}
	}
	mapped := episodeContext{Season: 1, Episode: 4, AbsoluteEpisode: 50, MappedSeason: 2, MappedEpisode: 16, SeasonUnverified: true}
	path := "Show/Season 2/Episode 16.mkv"
	if episodePathContradicts(path, mapped) || !reflect.DeepEqual(matchingEpisodePaths([]string{path}, 4, 0, 50, 2, 16), []int{0}) {
		t.Error("confirmed episode inside matching season folder rejected")
	}
}

func TestEpisodeFilesDoNotConfusePreviousWorkWithContinuation(t *testing.T) {
	wanted := episodeContext{Season: 1, Episode: 4, AbsoluteEpisode: 16, MappedSeason: 2, MappedEpisode: 4, SeasonUnverified: true,
		CurrentTitles: []string{"Quanzhi Gaoshou 2"}, RelatedTitles: []string{"Quanzhi Gaoshou", "The King's Avatar"}}
	for _, path := range []string{"Quanzhi Gaoshou - 04.mkv", "The Kings Avatar - 04.mkv"} {
		if !episodePathContradicts(path, wanted) {
			t.Errorf("previous work accepted as current episode: %s", path)
		}
	}
	for _, path := range []string{"Quanzhi Gaoshou 2 - 04.mkv", "Quanzhi Gaoshou - 16.mkv", "Quanzhi Gaoshou S02E04.mkv", "Season 2/Quanzhi Gaoshou - 04.mkv"} {
		if episodePathContradicts(path, wanted) {
			t.Errorf("confirmed current episode rejected: %s", path)
		}
	}
	paths := []string{"Quanzhi Gaoshou - 04.mkv", "Quanzhi Gaoshou 2 - 04.mkv"}
	if got := matchingEpisodePathsWithContext(paths, wanted); !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("work-specific file not isolated from previous work: %v", got)
	}
}

func TestPlaybackContextRetainsWorkAndRelatedTitles(t *testing.T) {
	input := PlaybackPrepareRequest{Title: "Quanzhi Gaoshou 2", Aliases: []string{"The King's Avatar 2"}, RelatedTitles: []string{"Quanzhi Gaoshou"},
		Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	wanted := episodeContextForPrepare(input)
	input.Aliases[0], input.RelatedTitles[0] = "changed", "changed"
	if !episodeFileMatchesKnownTitle("The King's Avatar 2", wanted.CurrentTitles) || !episodePathContradicts("Quanzhi Gaoshou - 04.mkv", wanted) {
		t.Fatalf("playback lost the work title context: %+v", wanted)
	}
}

func TestEpisodeInventoryUsesVerifiedSeasonalPair(t *testing.T) {
	paths := []string{"Example S02E16.mkv", "Example S02E04.mkv", "Example S01E16.mkv"}
	if got := matchingEpisodePaths(paths, 4, 1, 50, 2, 16); !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("verified mapping selected wrong file: %v", got)
	}
	wanted := episodeContext{Episode: 4, Season: 1, AbsoluteEpisode: 50, MappedSeason: 2, MappedEpisode: 16}
	if episodePathContradicts(paths[0], wanted) || !episodePathContradicts(paths[1], wanted) {
		t.Fatal("explicit file did not respect the verified seasonal pair")
	}
	wanted.SeasonUnverified = true
	if !episodePathContradicts("Example S01E04.mkv", wanted) || episodePathContradicts(paths[0], wanted) {
		t.Fatal("unverified seasonal pair was treated as confirmed")
	}
	if got := matchingEpisodePaths([]string{"Example S01E04.mkv", paths[0]}, 4, 0, 50, 2, 16); !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("unverified seasonal pair was selected: %v", got)
	}
}

func TestEpisodeFileSelectionDoesNotChooseLargestOrAmbiguousVideo(t *testing.T) {
	cases := []struct {
		paths                  []string
		episode, season, index int
		valid                  bool
	}{
		{[]string{"Example S01E01.mkv", "Example S01E03.mkv", "Example S02E03.mkv"}, 3, 1, 1, true},
		{[]string{"Example - 02.mkv", "Example - 03 [1080p].mkv"}, 3, 1, 1, true},
		{[]string{"Example S02E03.mkv"}, 3, 1, 0, false},
		{[]string{"Example - 04.mkv"}, 3, 1, 0, false},
		{[]string{"video.mkv", "other.mp4"}, 3, 1, 0, false},
		{[]string{"Example - 03.mkv", "Example EP03.mp4"}, 3, 1, 0, false},
		{[]string{"subtitle.srt", "episode.mkv"}, 3, 1, 1, true},
	}
	for _, item := range cases {
		index, valid := selectEpisodePath(item.paths, item.episode, item.season)
		if valid != item.valid || (valid && index != item.index) {
			t.Fatalf("%v -> %d %v", item.paths, index, valid)
		}
	}
}
