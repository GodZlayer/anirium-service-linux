package main

import (
	"context"
	"fmt"
	"github.com/anacrolix/torrent"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type episodeContextKey struct{}
type episodeContext struct {
	Episode, Season, AbsoluteEpisode, MappedSeason, MappedEpisode int
	SeasonUnverified                                              bool
	CurrentTitles, RelatedTitles                                  []string
}

var requestedEpisode = episodeContext{Episode: 1, Season: 1} // guarded by swarmMu
var seasonEpisodePattern = regexp.MustCompile(`(?i)\bS(\d+)E(\d+)(?:v\d+)?\b`)
var episodeNumberPattern = regexp.MustCompile(`(?i)(?:\b(?:EP|Episode|Epis[oó]dio|E)\s*|\s-\s*)(\d+)(?:v\d+)?(?:\b|_)`)
var ordinalSeasonFilePattern = regexp.MustCompile(`(?i)\b(\d{1,4})(?:st|nd|rd|th)\s+season\b`)

func episodeContextForPrepare(input PlaybackPrepareRequest) episodeContext {
	titles := []string{input.Title, input.TitleEnglish, input.TitleRomaji, input.TitleNative}
	titles = append(titles, input.Aliases...)
	return episodeContext{Episode: input.Episode, Season: input.Season, AbsoluteEpisode: input.AbsoluteEpisode,
		MappedSeason: input.MappedSeason, MappedEpisode: input.MappedEpisode, SeasonUnverified: input.SeasonUnverified,
		CurrentTitles: titles, RelatedTitles: append([]string(nil), input.RelatedTitles...)}
}

func episodeFileExplicitSeasons(value string) []int {
	var seasons []int
	for _, pattern := range []*regexp.Regexp{explicitSourceSeason, ordinalSeasonFilePattern} {
		for _, match := range pattern.FindAllStringSubmatch(value, -1) {
			season, _ := strconv.Atoi(match[1])
			seasons = append(seasons, season)
		}
	}
	return seasons
}

func episodeFilenameHasConflictingNumbers(name string, wanted episodeContext) bool {
	mappedSeasonPresent := false
	pairs := seasonEpisodePattern.FindAllStringSubmatch(name, -1)
	for _, match := range pairs {
		season, _ := strconv.Atoi(match[1])
		episode, _ := strconv.Atoi(match[2])
		localMatch := !wanted.SeasonUnverified && wanted.Season > 0 && season == wanted.Season && episode == wanted.Episode
		mappedMatch := wanted.MappedSeason > 0 && season == wanted.MappedSeason && episode == wanted.MappedEpisode
		if !localMatch && !mappedMatch {
			return true
		}
		mappedSeasonPresent = mappedSeasonPresent || mappedMatch
	}
	for _, season := range episodeFileExplicitSeasons(name) {
		localMatch := !wanted.SeasonUnverified && wanted.Season > 0 && season == wanted.Season
		mappedMatch := wanted.MappedSeason > 0 && season == wanted.MappedSeason
		if !localMatch && !mappedMatch {
			return true
		}
		if len(pairs) == 0 {
			for _, episodeMatch := range rssNamedEpisodeRe.FindAllStringSubmatch(name, -1) {
				episode, _ := strconv.Atoi(episodeMatch[1])
				if !(localMatch && episode == wanted.Episode) && !(mappedMatch && episode == wanted.MappedEpisode) {
					return true
				}
			}
		}
		mappedSeasonPresent = mappedSeasonPresent || mappedMatch
	}
	for _, match := range episodeNumberPattern.FindAllStringSubmatch(name, -1) {
		episode, _ := strconv.Atoi(match[1])
		if episode != wanted.Episode && (wanted.AbsoluteEpisode < 1 || episode != wanted.AbsoluteEpisode) && !(mappedSeasonPresent && wanted.MappedEpisode > 0 && episode == wanted.MappedEpisode) {
			return true
		}
	}
	return false
}

func episodePathSeasonAndConflict(path string, wanted episodeContext) (int, bool) {
	parts := strings.Split(strings.ReplaceAll(path, `\`, "/"), "/")
	name := parts[len(parts)-1]
	folderSeason := 0
	for _, folder := range parts[:len(parts)-1] {
		for _, season := range episodeFileExplicitSeasons(folder) {
			localMatch := !wanted.SeasonUnverified && wanted.Season > 0 && season == wanted.Season
			mappedMatch := wanted.MappedSeason > 0 && season == wanted.MappedSeason
			if (!localMatch && !mappedMatch) || (folderSeason > 0 && folderSeason != season) {
				return 0, true
			}
			folderSeason = season
		}
	}
	nameWithFolderSeason := name
	if folderSeason > 0 {
		nameWithFolderSeason = fmt.Sprintf("Season %d %s", folderSeason, name)
	}
	if episodeFilenameHasConflictingNumbers(nameWithFolderSeason, wanted) {
		return folderSeason, true
	}
	if folderSeason == 0 {
		return 0, false
	}
	pairs := seasonEpisodePattern.FindAllStringSubmatch(name, -1)
	for _, match := range pairs {
		season, _ := strconv.Atoi(match[1])
		if season != folderSeason {
			return folderSeason, true
		}
	}
	for _, season := range episodeFileExplicitSeasons(name) {
		if season != folderSeason {
			return folderSeason, true
		}
	}
	if len(pairs) == 0 {
		for _, match := range rssNamedEpisodeRe.FindAllStringSubmatch(name, -1) {
			episode, _ := strconv.Atoi(match[1])
			localMatch := !wanted.SeasonUnverified && folderSeason == wanted.Season && episode == wanted.Episode
			mappedMatch := wanted.MappedSeason > 0 && folderSeason == wanted.MappedSeason && episode == wanted.MappedEpisode
			if !localMatch && !mappedMatch {
				return folderSeason, true
			}
		}
	}
	return folderSeason, false
}

func episodeFileMatchesKnownTitle(title string, candidates []string) bool {
	signature := strings.Join(rssTokenize(title), " ")
	if signature == "" {
		return false
	}
	for _, candidate := range candidates {
		for _, form := range []string{candidate, spacedPinyinVariant(candidate), strings.Join(strings.Fields(candidate), "")} {
			if signature == strings.Join(rssTokenize(form), " ") {
				return true
			}
		}
	}
	return false
}

func episodePathUsesAmbiguousRelatedTitle(path string, wanted episodeContext, folderSeason int) bool {
	if len(wanted.RelatedTitles) == 0 {
		return false
	}
	parts := strings.Split(strings.ReplaceAll(path, `\`, "/"), "/")
	name := parts[len(parts)-1]
	title, _, episode, start, _ := rssExtractTitleAndEpisode(name)
	if start > 0 {
		if loc := rssBatchRangeRe.FindStringSubmatchIndex(name); loc != nil && strings.TrimSpace(name[loc[3]:loc[4]]) == "-" {
			candidate := strings.TrimSpace(rssBracketRe.ReplaceAllString(name[:loc[3]], " "))
			if episodeFileMatchesKnownTitle(candidate, wanted.CurrentTitles) {
				return false
			}
		}
	}
	if !episodeFileMatchesKnownTitle(title, wanted.RelatedTitles) {
		return false
	}
	request := PlaybackPrepareRequest{RelatedTitles: wanted.RelatedTitles, Episode: wanted.Episode, Season: wanted.Season,
		SeasonUnverified: wanted.SeasonUnverified, AbsoluteEpisode: wanted.AbsoluteEpisode, MappedSeason: wanted.MappedSeason, MappedEpisode: wanted.MappedEpisode}
	if len(wanted.CurrentTitles) > 0 {
		request.Title = wanted.CurrentTitles[0]
		request.Aliases = wanted.CurrentTitles[1:]
	}
	if rssItemMatchesRequest(name, request) {
		return false
	}
	return folderSeason < 1 || folderSeason != wanted.MappedSeason || episode < 1 || episode != wanted.MappedEpisode
}

func episodePathContradicts(path string, wanted episodeContext) bool {
	if wanted.Episode < 1 || wanted.Season < 1 {
		return true
	}
	folderSeason, conflict := episodePathSeasonAndConflict(path, wanted)
	return conflict || episodePathUsesAmbiguousRelatedTitle(path, wanted, folderSeason)
}

func matchingEpisodePaths(paths []string, episode, season int, absoluteEpisodes ...int) []int {
	if episode < 1 || season < 0 {
		return nil
	}
	absoluteEpisode := 0
	mappedSeason, mappedEpisode := 0, 0
	if len(absoluteEpisodes) > 0 {
		absoluteEpisode = absoluteEpisodes[0]
	}
	if len(absoluteEpisodes) >= 3 {
		mappedSeason, mappedEpisode = absoluteEpisodes[1], absoluteEpisodes[2]
	}
	wanted := episodeContext{Episode: episode, Season: season, SeasonUnverified: season == 0, AbsoluteEpisode: absoluteEpisode, MappedSeason: mappedSeason, MappedEpisode: mappedEpisode}
	return matchingEpisodePathsWithContext(paths, wanted)
}

func matchingEpisodePathsWithContext(paths []string, wanted episodeContext) []int {
	episode, season := wanted.Episode, wanted.Season
	if wanted.SeasonUnverified {
		season = 0
	}
	if episode < 1 || season < 0 {
		return nil
	}
	absoluteEpisode, mappedSeason, mappedEpisode := wanted.AbsoluteEpisode, wanted.MappedSeason, wanted.MappedEpisode
	videos := []int{}
	seasonMatches := []int{}
	localMatches := []int{}
	absoluteMatches := []int{}
	for index, path := range paths {
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".mkv" && ext != ".mp4" && ext != ".webm" && ext != ".avi" {
			continue
		}
		videos = append(videos, index)
		name := filepath.Base(path)
		folderSeason, conflict := episodePathSeasonAndConflict(path, wanted)
		if conflict || episodePathUsesAmbiguousRelatedTitle(path, wanted, folderSeason) {
			continue
		}
		if match := seasonEpisodePattern.FindStringSubmatch(name); len(match) > 0 {
			s, _ := strconv.Atoi(match[1])
			e, _ := strconv.Atoi(match[2])
			if (season > 0 && s == season && e == episode) || (mappedSeason > 0 && s == mappedSeason && e == mappedEpisode) {
				seasonMatches = append(seasonMatches, index)
			}
			continue
		}
		if match := episodeNumberPattern.FindStringSubmatch(name); len(match) > 0 {
			e, _ := strconv.Atoi(match[1])
			mappedPair := mappedSeason > 0 && folderSeason == mappedSeason && e == mappedEpisode
			if mappedSeason > 0 && e == mappedEpisode {
				for _, s := range episodeFileExplicitSeasons(name) {
					mappedPair = mappedPair || s == mappedSeason
				}
			}
			if mappedPair {
				seasonMatches = append(seasonMatches, index)
			} else if e == episode {
				localMatches = append(localMatches, index)
			} else if absoluteEpisode > 0 && e == absoluteEpisode {
				absoluteMatches = append(absoluteMatches, index)
			}
		}
	}
	if len(seasonMatches) > 0 {
		return seasonMatches
	}
	if len(localMatches) > 0 && len(absoluteMatches) > 0 {
		return nil
	}
	if len(localMatches) > 0 {
		return localMatches
	}
	if len(absoluteMatches) > 0 {
		return absoluteMatches
	}
	if len(videos) == 1 {
		// The provider validates single-file release context. Explicit conflicting
		// episode metadata must still fail instead of relying on file size.
		name := filepath.Base(paths[videos[0]])
		_, conflict := episodePathSeasonAndConflict(paths[videos[0]], wanted)
		if conflict || episodePathUsesAmbiguousRelatedTitle(paths[videos[0]], wanted, 0) || seasonEpisodePattern.MatchString(name) || episodeNumberPattern.MatchString(name) {
			return nil
		}
		return []int{videos[0]}
	}
	return nil
}

func selectEpisodePath(paths []string, episode, season int) (int, bool) {
	matches := matchingEpisodePaths(paths, episode, season)
	if len(matches) == 1 {
		return matches[0], true
	}
	return 0, false
}

func matchingTorrentVideos(ctx context.Context, files []*torrent.File) []*torrent.File {
	wanted, _ := ctx.Value(episodeContextKey{}).(episodeContext)
	paths := make([]string, len(files))
	for index, file := range files {
		paths[index] = file.DisplayPath()
	}
	selected := []*torrent.File{}
	for _, index := range matchingEpisodePathsWithContext(paths, wanted) {
		selected = append(selected, files[index])
	}
	return selected
}

func selectTorrentVideo(ctx context.Context, files []*torrent.File) (*torrent.File, error) {
	matches := matchingTorrentVideos(ctx, files)
	if len(matches) == 1 {
		return matches[0], nil
	}
	return nil, fmt.Errorf("episode file missing or ambiguous")
}
