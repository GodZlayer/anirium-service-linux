package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const fixtureCatalogWork = "00000000-0000-4000-8000-000000000001"
const fixtureCatalogEpisode = "00000000-0000-4000-8000-000000000002"
const fixtureCatalogSeason = "00000000-0000-4000-8000-000000000003"

func writeFixtureCatalogContext(w http.ResponseWriter, account, session, title string, episode int) {
	_ = json.NewEncoder(w).Encode(corePlaybackContext{Schema: 1, WorkID: fixtureCatalogWork, EpisodeID: fixtureCatalogEpisode,
		AccountID: account, PlayerSessionID: session, Title: title, Episode: episode, Season: 1, Format: "TV", EpisodeCount: 24})
}

func catalogContextFixture() corePlaybackContext {
	return corePlaybackContext{Schema: 1, WorkID: fixtureCatalogWork, EpisodeID: fixtureCatalogEpisode, SeasonID: fixtureCatalogSeason,
		AccountID: "fixture-account", PlayerSessionID: "fixture-player", Title: "Authoritative work", Episode: 49, Season: 2, Format: "TV", EpisodeCount: 50,
		References: []catalogExternalReference{{Provider: "kitsu", Namespace: "anime:work", ID: "700"}}}
}

func TestCatalogPrepareAcceptsOnlyValidEntityIDsAndKeepsProviderFieldsPrivate(t *testing.T) {
	input, err := decodePlaybackPrepare(strings.NewReader(`{"workId":"` + fixtureCatalogWork + `","episodeId":"` + fixtureCatalogEpisode + `","token":"fixture","deviceId":"fixture"}`))
	if err != nil || input.WorkID != fixtureCatalogWork || input.EpisodeID != fixtureCatalogEpisode {
		t.Fatalf("canonical request rejected: %v", err)
	}
	for _, body := range []string{
		`{"workId":"bad"}`, `{"episodeId":"` + fixtureCatalogEpisode + `"}`,
		`{"workId":"` + fixtureCatalogWork + `","kitsuId":700}`,
		`{"workId":"` + fixtureCatalogWork + `","catalogIdentity":{}}`,
		`{"workId":"` + fixtureCatalogWork + `","relatedTitles":["untrusted"]}`,
	} {
		if _, err := decodePlaybackPrepare(strings.NewReader(body)); err == nil {
			t.Fatal("invalid or private catalog field accepted")
		}
	}
}

func TestCatalogContextOverridesPlayerMetadataAndSupportsStremioWithoutMAL(t *testing.T) {
	data := catalogContextFixture()
	data.RelatedTitles = []string{"Previous work"}
	input := PlaybackPrepareRequest{WorkID: fixtureCatalogWork, EpisodeID: fixtureCatalogEpisode, Title: "Spoof", MALID: 999, Episode: 1, Season: 99, VideoID: "tt999", MediaType: "movie"}
	resolved, err := applyCatalogPlaybackContext(input, data, serviceAuthorization{AccountID: data.AccountID, PlayerSessionID: data.PlayerSessionID})
	if err != nil || resolved.Title != data.Title || resolved.Episode != 49 || resolved.Season != 2 || resolved.MALID != 0 || resolved.VideoID != "" || resolved.CatalogIdentity.EpisodeID != fixtureCatalogEpisode {
		t.Fatalf("untrusted player metadata used: %v", err)
	}
	if len(resolved.RelatedTitles) != 1 || resolved.RelatedTitles[0] != "Previous work" {
		t.Fatal("authenticated previous-work titles were lost")
	}
	var manifest ProviderManifest
	json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu:"]}]}`), &manifest)
	if identity := streamIdentity(context.Background(), manifest, resolved); identity.ID != "kitsu:700:49" {
		t.Fatal("explicit Kitsu mapping lost without MAL")
	}
	data.References = append(data.References, catalogExternalReference{Provider: "mal", Namespace: "anime:work", ID: "1"}, catalogExternalReference{Provider: "mal", Namespace: "anime:work", ID: "2"})
	resolved, _ = applyCatalogPlaybackContext(input, data, serviceAuthorization{AccountID: data.AccountID, PlayerSessionID: data.PlayerSessionID})
	if resolved.MALID != 0 {
		t.Fatal("ambiguous external aliases selected arbitrarily")
	}
}

func TestCatalogMovieKeepsWorkIdentityWithoutAnEpisodeAndResetClearsTheOldIdentity(t *testing.T) {
	data := catalogContextFixture()
	data.EpisodeID, data.SeasonID, data.Format, data.Episode = "", "", "MOVIE", 1
	data.References = []catalogExternalReference{{Provider: "imdb", Namespace: "anime:work", ID: "tt1254207"}}
	resolved, err := applyCatalogPlaybackContext(PlaybackPrepareRequest{WorkID: data.WorkID}, data, serviceAuthorization{AccountID: data.AccountID, PlayerSessionID: data.PlayerSessionID})
	if err != nil || resolved.CatalogIdentity.EpisodeID != "" || resolved.VideoID != "tt1254207" || resolved.MediaType != "movie" {
		t.Fatalf("movie identity fabricated: %v", err)
	}
	swarmMu.Lock()
	currentCatalogIdentity = resolved.CatalogIdentity
	resetPlaybackLocked()
	cleared := currentCatalogIdentity.WorkID == ""
	swarmMu.Unlock()
	if !cleared {
		t.Fatal("previous catalog identity survived session reset")
	}
}

func TestCatalogNumberingEvidenceRequiresMatchingWorkAndEpisode(t *testing.T) {
	data := catalogContextFixture()
	data.Episode = 4
	data.References = []catalogExternalReference{{Provider: "mal", Namespace: "anime:work", ID: "123"}}
	data.NumberingEvidence = &catalogNumberingEvidence{Provider: "anizip", SourceURL: "https://api.ani.zip/mappings?mal_id=123", CheckedAt: "2026-12-12T00:00:00Z", MALID: 123, Episode: 4, AbsoluteEpisode: 16, TVDBShowID: 456, MappedSeason: 2, MappedEpisode: 4}
	input := PlaybackPrepareRequest{WorkID: data.WorkID, EpisodeID: data.EpisodeID}
	auth := serviceAuthorization{AccountID: data.AccountID, PlayerSessionID: data.PlayerSessionID}
	resolved, err := applyCatalogPlaybackContext(input, data, auth)
	if err != nil || resolved.AbsoluteEpisode != 16 || resolved.MappedSeason != 2 || resolved.MappedEpisode != 4 {
		t.Fatalf("verified numbering evidence lost: %+v %v", resolved, err)
	}
	data.NumberingConflict = true
	resolved, err = applyCatalogPlaybackContext(input, data, auth)
	if err != nil || !resolved.NumberingConflict || resolved.AbsoluteEpisode != 0 || resolved.MappedSeason != 0 || resolved.MappedEpisode != 0 {
		t.Fatalf("conflicting numbering was not quarantined: %+v %v", resolved, err)
	}
	data.NumberingConflict = false
	data.NumberingEvidence.MALID = 999
	resolved, err = applyCatalogPlaybackContext(input, data, auth)
	if err != nil || resolved.AbsoluteEpisode != 0 || resolved.MappedSeason != 0 || resolved.MappedEpisode != 0 {
		t.Fatalf("different work's numbering accepted: %+v %v", resolved, err)
	}
}

func TestCatalogVirtualEpisodeRequiresSameWorkAndRequestedNumber(t *testing.T) {
	data := catalogContextFixture()
	data.EpisodeID, data.SeasonID, data.Episode, data.VirtualEpisode = "", "", 4, true
	data.References = []catalogExternalReference{{Provider: "mal", Namespace: "anime:work", ID: "37932"}}
	input := PlaybackPrepareRequest{WorkID: data.WorkID, Episode: 4}
	auth := serviceAuthorization{AccountID: data.AccountID, PlayerSessionID: data.PlayerSessionID}
	resolved, err := applyCatalogPlaybackContext(input, data, auth)
	if err != nil || !resolved.VirtualEpisode || resolved.VirtualEpisodeVerified || resolved.MALID != 37932 || resolved.Episode != 4 {
		t.Fatalf("virtual episode not bound to catalog work: %+v %v", resolved, err)
	}
	data.Episode = 5
	if _, err := applyCatalogPlaybackContext(input, data, auth); err == nil {
		t.Fatal("different virtual episode accepted")
	}
}

func TestCatalogCanResolveExistingEpisodeFromWorkAndNumber(t *testing.T) {
	data := catalogContextFixture()
	input := PlaybackPrepareRequest{WorkID: data.WorkID, Episode: data.Episode}
	auth := serviceAuthorization{AccountID: data.AccountID, PlayerSessionID: data.PlayerSessionID}
	resolved, err := applyCatalogPlaybackContext(input, data, auth)
	if err != nil || resolved.VirtualEpisode || resolved.CatalogIdentity.EpisodeID != data.EpisodeID {
		t.Fatalf("existing episode identity was not restored: %+v %v", resolved, err)
	}
}
