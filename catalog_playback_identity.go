package main

import (
	"fmt"
	"strconv"
	"strings"
)

var currentCatalogIdentity catalogPlaybackIdentity

func applyCatalogPlaybackContext(input PlaybackPrepareRequest, data corePlaybackContext, auth serviceAuthorization) (PlaybackPrepareRequest, error) {
	episodeMatches := data.EpisodeID == input.EpisodeID || (input.EpisodeID == "" && input.Episode > 0 && data.Episode == input.Episode)
	if data.Schema != 1 || data.WorkID != input.WorkID || !episodeMatches || data.AccountID != auth.AccountID || data.PlayerSessionID != auth.PlayerSessionID ||
		!catalogUUID.MatchString(data.WorkID) || (data.EpisodeID != "" && (!catalogUUID.MatchString(data.EpisodeID) || data.EpisodeID == data.WorkID)) ||
		(data.SeasonID != "" && (!catalogUUID.MatchString(data.SeasonID) || data.SeasonID == data.WorkID || data.SeasonID == data.EpisodeID || data.Season < 1)) || data.Episode < 1 || data.Title == "" ||
		(data.VirtualEpisode && (data.EpisodeID != "" || input.EpisodeID != "" || input.Episode != data.Episode || data.Format == "MOVIE")) ||
		(data.EpisodeID == "" && data.Format != "MOVIE" && !data.VirtualEpisode) {
		return input, fmt.Errorf("catalog context mismatch")
	}
	input.CatalogIdentity = catalogPlaybackIdentity{data.WorkID, data.EpisodeID, data.SeasonID}
	input.VirtualEpisode, input.VirtualEpisodeVerified = data.VirtualEpisode, false
	input.Title, input.TitleEnglish = data.Title, data.TitleEnglish
	input.TitleRomaji = data.TitleRomaji
	if input.TitleRomaji == "" {
		input.TitleRomaji = data.Title
	}
	input.TitleNative = data.TitleNative
	input.Aliases = append([]string(nil), data.Aliases...)
	input.RelatedTitles = append([]string(nil), data.RelatedTitles...)
	input.RelatedMALIDs = nil
	seenRelated := map[int]bool{}
	for _, id := range data.RelatedMALIDs {
		if id > 0 && id <= 1000000000 && !seenRelated[id] && len(input.RelatedMALIDs) < 8 {
			seenRelated[id] = true
			input.RelatedMALIDs = append(input.RelatedMALIDs, id)
		}
	}
	input.Episode, input.AbsoluteEpisode, input.Season, input.EpisodeCount, input.Format = data.Episode, data.AbsoluteEpisode, data.Season, data.EpisodeCount, data.Format
	input.MappedSeason, input.MappedEpisode = 0, 0
	input.NumberingConflict = data.NumberingConflict
	if input.NumberingConflict {
		input.AbsoluteEpisode = 0
	}
	// A season association does not establish which numbering system the
	// episode number uses; only a confirmed pair can establish SxxExx.
	input.SeasonUnverified = data.Format != "MOVIE"
	if input.Season < 1 {
		input.Season = 1
	}
	input.MALID, input.KitsuID, input.VideoID, input.MediaType = 0, 0, "", ""
	if data.Format == "MOVIE" && data.EpisodeID == "" {
		input.EpisodeCount = 1
	}
	if number, err := strconv.Atoi(singleCatalogReference(data.References, "mal")); err == nil && number > 0 && number <= 1000000000 {
		input.MALID = number
	}
	if evidence := data.NumberingEvidence; !input.NumberingConflict && evidence != nil && input.MALID > 0 && evidence.Provider == "anizip" &&
		evidence.MALID == input.MALID && evidence.Episode == input.Episode &&
		evidence.SourceURL == "https://api.ani.zip/mappings?mal_id="+strconv.Itoa(input.MALID) && evidence.CheckedAt != "" {
		if evidence.AbsoluteEpisode > 0 && evidence.AbsoluteEpisode <= 100000 {
			input.AbsoluteEpisode = evidence.AbsoluteEpisode
		}
		if evidence.TVDBShowID > 0 && evidence.TVDBShowID <= 1000000000 && evidence.MappedSeason > 0 && evidence.MappedSeason <= 10000 && evidence.MappedEpisode > 0 && evidence.MappedEpisode <= 100000 {
			input.MappedSeason, input.MappedEpisode = evidence.MappedSeason, evidence.MappedEpisode
		}
	}
	if number, err := strconv.Atoi(singleCatalogReference(data.References, "kitsu")); err == nil && number > 0 && number <= 1000000000 {
		input.KitsuID = number
	}
	imdb := singleCatalogReference(data.References, "imdb")
	if data.Format == "MOVIE" && stremioIMDbVideoID.MatchString(imdb) && !strings.Contains(imdb, ":") {
		input.VideoID, input.MediaType = imdb, "movie"
	}
	if data.WorkPlaybackProfile.AudioLang != "" || data.WorkPlaybackProfile.FallbackAudioLang != "" ||
		data.WorkPlaybackProfile.SubLang != "" || data.WorkPlaybackProfile.SecondarySubLang != "" ||
		data.WorkPlaybackProfile.SubMode != "" || data.WorkPlaybackProfile.Quality != "" ||
		len(data.WorkPlaybackProfile.PreferredAddonIDs) > 0 {
		input.WorkPlaybackProfile = data.WorkPlaybackProfile
	}
	if data.AccountPlaybackProfile.PrimaryAudioLang != "" || data.AccountPlaybackProfile.SecondaryAudioLang != "" ||
		data.AccountPlaybackProfile.PrimarySubLang != "" || data.AccountPlaybackProfile.SecondarySubLang != "" ||
		len(data.AccountPlaybackProfile.Tier0Addons) > 0 {
		input.AccountPlaybackProfile = data.AccountPlaybackProfile
	}
	if data.ResumePositionSeconds > 0 {
		input.ResumePositionSeconds = data.ResumePositionSeconds
	}
	return input, nil
}

func singleCatalogReference(references []catalogExternalReference, provider string) string {
	value := ""
	for _, ref := range references {
		if ref.Provider != provider || ref.Namespace != "anime:work" {
			continue
		}
		if value != "" && value != ref.ID {
			return ""
		}
		value = ref.ID
	}
	return value
}
