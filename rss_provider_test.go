package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRSSSearchReturnsReadyResultWhenOtherQueriesStall(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `<rss><channel><item><title>Example - 03 [1080p]</title><link>magnet:?xt=urn:btih:0123456789012345678901234567890123456789</link></item></channel></rss>`)
			return
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()

	results := searchRSSProvider(ctx, ProviderServer{ID: "fixture", ManifestURL: server.URL + "/rss?q={query}"}, PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 3})

	if len(results) != 1 || time.Since(started) >= 4*time.Second {
		t.Fatalf("stalled feed queries blocked ready result after %v: %+v", time.Since(started), results)
	}
}

func TestRSSExhaustiveSearchRetainsLaterResult(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `<rss><channel><item><title>Example - 03</title><link>magnet:?xt=urn:btih:1111111111111111111111111111111111111111</link></item></channel></rss>`)
		case 2:
			select {
			case <-time.After(2 * time.Second):
				fmt.Fprint(w, `<rss><channel><item><title>Example - 03</title><link>magnet:?xt=urn:btih:2222222222222222222222222222222222222222</link></item></channel></rss>`)
			case <-r.Context().Done():
			}
		default:
			fmt.Fprint(w, `<rss><channel></channel></rss>`)
		}
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx := context.WithValue(deadline, exhaustiveProviderSearchKey{}, true)

	results := searchRSSProvider(ctx, ProviderServer{ID: "fixture", ManifestURL: server.URL + "/rss?q={query}"}, PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 3})

	if len(results) != 2 {
		t.Fatalf("later matching source lost: %+v", results)
	}
}

func TestRSSRejectsReleaseWhenWorkIdentityIsMissing(t *testing.T) {
	if rssItemMatchesRequest("[Group] Unrelated Work - 01 [1080p]", PlaybackPrepareRequest{Season: 1, Episode: 1}) {
		t.Fatal("release accepted without an expected work title")
	}
}

func TestRelatedWorkTitleRequiresDistinctConfirmedEpisodeNumbering(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example 2nd Season", RelatedTitles: []string{"Example"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	for _, title := range []string{"Example S02E04", "Example - 16", "Example 2nd Season - 04"} {
		if !rssItemMatchesRequest(title, query) {
			t.Errorf("identified episode rejected: %s", title)
		}
	}
	for _, title := range []string{"Example - 04", "Example S01E04", "Example S02E05", "Another Example - 16"} {
		if rssItemMatchesRequest(title, query) {
			t.Errorf("ambiguous or incorrect related work accepted: %s", title)
		}
	}
	query.AbsoluteEpisode = 0
	if rssItemMatchesRequest("Example - 16", query) {
		t.Fatal("unmapped absolute episode accepted")
	}
}

func TestRelatedTitleAcceptsNamedSeasonOnlyWithConfirmedEpisode(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example 2nd Season", RelatedTitles: []string{"Example"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	for _, searches := range [][]string{providerTextQueries(query), buildRSSSearchQueries(query)} {
		for _, want := range []string{"Example Season 2 Episode 04", "Example Temporada 2 Episódio 04"} {
			if !slices.Contains(searches, want) {
				t.Errorf("missing named season search: %s", want)
			}
		}
	}
	for _, title := range []string{"Example Season 2 Episode 04", "Example Temporada 2 Episódio 04", "Example Season 2 - 04", "Example S02E04 Season 2", "Example S02E04 Episode 16", "Example S02E04v2"} {
		if !rssItemMatchesRequest(title, query) || !minimalSourceMatches(title, query) {
			t.Errorf("confirmed named season rejected: %s", title)
		}
	}
	for _, title := range []string{"Example Season 1 Episode 04", "Example Season 2 Episode 05", "Example S02E04 S03E04", "Example S02E04 S02E05", "Example S02E04 Season 3", "Example S02E04 Episode 05", "Example S02E04 Episódio 05", "Example S02E05v2"} {
		if rssItemMatchesRequest(title, query) {
			t.Errorf("conflicting numbering accepted: %s", title)
		}
	}
}

func TestRelatedTitleSearchCombinesAliasesWithConfirmedNumbering(t *testing.T) {
	query := PlaybackPrepareRequest{
		Title: "Quanzhi Gaoshou 2nd Season", Season: 1, Episode: 4, SeasonUnverified: true,
		RelatedTitles: []string{"Quanzhi Gaoshou", "Quan Zhi Gao Shou", "The King's Avatar", "The Kings Avatar"},
		MappedSeason:  2, MappedEpisode: 4, AbsoluteEpisode: 16,
	}
	for _, title := range []string{"Quanzhi Gaoshou S02E04", "Quan Zhi Gao Shou S02E04", "The King's Avatar - 16", "The Kings Avatar - 16"} {
		if !rssItemMatchesRequest(title, query) || !minimalSourceMatches(title, query) {
			t.Errorf("confirmed work and episode rejected: %s", title)
		}
	}
	for _, title := range []string{"Quanzhi Gaoshou - 04", "The Kings Avatar S01E04", "Quan Zhi Gao Shou - 17"} {
		if rssItemMatchesRequest(title, query) {
			t.Errorf("ambiguous or wrong episode accepted: %s", title)
		}
	}
}

func TestNumberedWorkTitleIsNotMistakenForAnEpisodeRange(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Quanzhi Gaoshou 2", RelatedTitles: []string{"Quanzhi Gaoshou"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	for _, title := range []string{"Quanzhi Gaoshou 2 - 04", "Quanzhi Gaoshou 2 - 04 [1080p]"} {
		if !rssItemMatchesRequest(title, query) || !minimalSourceMatches(title, query) {
			t.Errorf("work-specific title and local episode rejected: %s", title)
		}
	}
	if rssItemMatchesRequest("Quanzhi Gaoshou - 04", query) {
		t.Fatal("previous work accepted with ambiguous local number")
	}
}

func TestConfiguredSourcesFindNumberedWorkAndLocalEpisode(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Quanzhi Gaoshou 2", RelatedTitles: []string{"Quanzhi Gaoshou"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		term := r.URL.Query().Get("q")
		match := term == "Quanzhi Gaoshou 2 - 04" || term == "Quanzhi Gaoshou 2 04"
		if r.URL.Path == "/feed" {
			if match {
				fmt.Fprint(w, `<rss><channel><item><title>Quanzhi Gaoshou 2 - 04</title><link>magnet:?xt=urn:btih:0123456789012345678901234567890123456789</link></item></channel></rss>`)
			} else {
				fmt.Fprint(w, `<rss><channel></channel></rss>`)
			}
			return
		}
		if match {
			fmt.Fprint(w, `{"results":[{"title":"Quanzhi Gaoshou 2 - 04","link":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789"}]}`)
		} else {
			fmt.Fprint(w, `{"results":[]}`)
		}
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	for _, kind := range []string{"addon", "feed"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var results []ProviderSearchResult
			if kind == "feed" {
				results = searchRSSProvider(ctx, ProviderServer{ID: "fixture", ManifestURL: server.URL + "/feed?q={query}"}, query)
			} else {
				results = searchMinimalProvider(ctx, server.URL+"/addon", "fixture", query)
			}
			if len(results) != 1 {
				t.Fatalf("work-specific local episode not found: %+v", results)
			}
		})
	}
}

func TestSpacedRomanizationUsesVerifiedRelatedNumbering(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Quanzhi Gaoshou 2", RelatedTitles: []string{"Quanzhi Gaoshou"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	for _, queries := range [][]string{providerTextQueries(query), buildRSSSearchQueries(query)} {
		if !slices.Contains(queries, "Quan Zhi Gao Shou 16") {
			t.Fatalf("missing spaced search candidate: %v", queries)
		}
	}
	if spacedPinyinVariant("Quanzhi Gaoshou") != "Quan Zhi Gao Shou" {
		t.Fatalf("unexpected split: %q", spacedPinyinVariant("Quanzhi Gaoshou"))
	}
	for _, title := range []string{"Quan Zhi Gao Shou S02E04", "Quan Zhi Gao Shou - 16"} {
		if !rssItemMatchesRequest(title, query) || !minimalSourceMatches(title, query) {
			t.Errorf("verified spaced title rejected: %s", title)
		}
	}
	for _, title := range []string{"Quan Zhi Gao Shou - 04", "Quan Zhi Gao Shou S01E04", "Quan Zhi Gao Shou - 17", "Quan Zhi Gao Shou Extra - 16", "Quan Zhi Gao Shou Quanzhi Gaoshou 2 - 04"} {
		if rssItemMatchesRequest(title, query) {
			t.Errorf("ambiguous or different title accepted: %s", title)
		}
	}
}

func TestConfiguredSourcesFindSpacedRomanization(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Quanzhi Gaoshou 2", RelatedTitles: []string{"Quanzhi Gaoshou"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		match := r.URL.Query().Get("q") == "Quan Zhi Gao Shou 16"
		if r.URL.Path == "/feed" {
			if match {
				fmt.Fprint(w, `<rss><channel><item><title>Quan Zhi Gao Shou - 16</title><link>magnet:?xt=urn:btih:0123456789012345678901234567890123456789</link></item></channel></rss>`)
			} else {
				fmt.Fprint(w, `<rss><channel></channel></rss>`)
			}
			return
		}
		if match {
			fmt.Fprint(w, `{"results":[{"title":"Quan Zhi Gao Shou - 16","link":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789"}]}`)
		} else {
			fmt.Fprint(w, `{"results":[]}`)
		}
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	for _, kind := range []string{"addon", "feed"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var results []ProviderSearchResult
			if kind == "feed" {
				results = searchRSSProvider(ctx, ProviderServer{ID: "fixture", ManifestURL: server.URL + "/feed?q={query}"}, query)
			} else {
				results = searchMinimalProvider(ctx, server.URL+"/addon", "fixture", query)
			}
			if len(results) != 1 {
				t.Fatalf("spaced title not found through %s: %+v", kind, results)
			}
		})
	}
}

func TestMovieSearchRejectsExplicitSeriesEpisode(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example", Format: "MOVIE", EpisodeCount: 1, Season: 1, Episode: 1}
	if !rssItemMatchesRequest("[Group] Example (2024) [1080p]", query) {
		t.Fatal("matching movie rejected")
	}
	for _, title := range []string{"[Group] Example S01E01 [1080p]", "[Group] Example - 02 [1080p]"} {
		if rssItemMatchesRequest(title, query) {
			t.Fatalf("series episode accepted as a movie: %s", title)
		}
	}
}

func TestRSSSingleEpisodeUnknownFormatStandalonePilot(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example Work", Episode: 1, Season: 1, EpisodeCount: 1, Format: "UNKNOWN"}
	if !rssItemMatchesRequest("[Group] Example Work (2026) [1080P] (Pilot Movie)", query) {
		t.Fatal("expected the unnumbered standalone pilot to match a single-episode work")
	}
	if !rssItemMatchesRequest("[Group] Example Work (2026) [v2, YTB.WEB-DL 1080P AVC, Opus][D236CE32] (日本語 (パイロットフィルム); Pilot Movie)", query) {
		t.Fatal("expected a standalone pilot with nested alternate titles to match")
	}
	if rssItemMatchesRequest("[Group] Another Work (2026) [1080P] (Pilot Movie)", query) {
		t.Fatal("a standalone pilot must still match the requested title")
	}
	if rssItemMatchesRequest("[Group] Example Work - 02 [1080P] (Pilot Movie)", query) {
		t.Fatal("an explicitly different episode must be rejected")
	}
	query.EpisodeCount = 12
	if rssItemMatchesRequest("[Group] Example Work (2026) [1080P] (Pilot Movie)", query) {
		t.Fatal("a pilot must not satisfy the first episode of a multi-episode work")
	}
}

func TestRSSItemMatchesRequestRejectsSubtitlesAndWrongEpisodes(t *testing.T) {
	bleach := PlaybackPrepareRequest{
		Title:        "Bleach",
		TitleRomaji:  "Bleach",
		TitleEnglish: "Bleach",
		Episode:      1,
		Season:       1,
	}

	if !rssItemMatchesRequest("[HorribleSubs] Bleach - 01 [720p].mkv", bleach) {
		t.Fatalf("expected Bleach Ep 1 to match")
	}
	if !rssItemMatchesRequest("Bleach S01E01 1080p Dual Audio.mkv", bleach) {
		t.Fatalf("expected Bleach S01E01 to match")
	}
	if rssItemMatchesRequest("[SubsPlease] Bleach - Thousand-Year Blood War - 01 (1080p).mkv", bleach) {
		t.Fatalf("expected Bleach TYBW Ep 1 to be REJECTED for base Bleach")
	}
	if rssItemMatchesRequest("[Erai-raws] Bleach - Sennen Kessen-hen - 01 [1080p].mkv", bleach) {
		t.Fatalf("expected Bleach Sennen Kessen-hen Ep 1 to be REJECTED for base Bleach")
	}
	if rssItemMatchesRequest("[HorribleSubs] Bleach - 02 [720p].mkv", bleach) {
		t.Fatalf("expected Bleach Ep 2 to be REJECTED when Ep 1 requested")
	}

	monster := PlaybackPrepareRequest{
		Title:        "Monster",
		TitleRomaji:  "Monster",
		TitleEnglish: "Monster",
		Episode:      1,
		Season:       1,
	}

	if !rssItemMatchesRequest("[Judas] Monster - 01 [1080p][HEVC].mkv", monster) {
		t.Fatalf("expected Monster Ep 1 to match")
	}
	if rssItemMatchesRequest("[SubsPlease] Monster Musume - 01 (1080p).mkv", monster) {
		t.Fatalf("expected Monster Musume Ep 1 to be REJECTED for Monster")
	}
	if rssItemMatchesRequest("[SubsPlease] Monster Girl Doctor - 01 (1080p).mkv", monster) {
		t.Fatalf("expected Monster Girl Doctor Ep 1 to be REJECTED for Monster")
	}
}

func TestRSSMatchesDiacriticVariantsWithoutAcceptingAdditionalTitleWords(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Tōkyō Example", Season: 1, Episode: 3}
	if !rssItemMatchesRequest("[Group] Tokyo Example - 03 [1080p]", query) {
		t.Fatal("equivalent title without diacritics rejected")
	}
	if rssItemMatchesRequest("[Group] Tokyo Example Sequel - 03 [1080p]", query) {
		t.Fatal("different work accepted after normalization")
	}
}

func TestRSSItemMatchesRealWorldOVAAndPipeParenTitles(t *testing.T) {
	nagachichiEp1 := PlaybackPrepareRequest{
		Title:        "Nagachichi Nagai-san The Animation",
		TitleRomaji:  "Nagachichi Nagai-san THE ANIMATION",
		TitleEnglish: "Nagachichi Nagai-san The Animation",
		TitleNative:  "ながちち永井さん THE ANIMATION",
		Aliases:      []string{"Nagachichi Nagai-san Diet Struggle Day"},
		Format:       "OVA",
		Episode:      1,
		Season:       1,
	}

	ep1Titles := []string{
		"[HentaiHub] Nagachichi Nagai-san The Animation EP01 1080p PP WEB-DL AAC2.0 H.264 | Nagachichi Nagai-san THE ANIMATION - 01 [Raw]",
		"[AmateurSubs] Nagachichi Nagai-san 01-03 (English subs) [WEBRip 1080p HEVC AAC] (ながちち永井さん THE ANIMATION)",
		"[AmateurSubs] Nagachichi Nagai-san - 01 (English subs) [DVDRip 576p HEVC AC3] (ながちち永井さん THE ANIMATION)",
		"[ピンクパイナップル]ながちち永井さん THE ANIMATION Vol.1",
	}
	for _, title := range ep1Titles {
		if !rssItemMatchesRequest(title, nagachichiEp1) {
			t.Fatalf("expected Ep 1 match for %q", title)
		}
	}

	rejectedForEp1 := []string{
		"[HentaiHub] Nagachichi Nagai-san The Animation EP02 1080p PP WEB-DL AAC2.0 H.264 | Nagachichi Nagai-san THE ANIMATION - 02 [Raw]",
		"[Emotion] Nagachichi Nagai-san The Animation - 03 (ながちち永井さん THE ANIMATION Vol.3 いくいくご奉仕バニー新年会) - English Softsubs",
		"ROYD-165【破壊版】超乳神尻ムチムチ極みボディお姉さんの気持ち良すぎる甘い罠 永井マリア",
	}
	for _, title := range rejectedForEp1 {
		if rssItemMatchesRequest(title, nagachichiEp1) {
			t.Fatalf("expected REJECTION for Ep 1: %q", title)
		}
	}

	nagachichiEp3 := nagachichiEp1
	nagachichiEp3.Episode = 3
	if !rssItemMatchesRequest("[Emotion] Nagachichi Nagai-san The Animation - 03 (ながちち永井さん THE ANIMATION Vol.3 いくいくご奉仕バニー新年会) - English Softsubs", nagachichiEp3) {
		t.Fatalf("expected Ep 3 match for Emotion release")
	}
	if !rssItemMatchesRequest("[AmateurSubs] Nagachichi Nagai-san 01-03 (English subs) [WEBRip 1080p HEVC AAC] (ながちち永井さん THE ANIMATION)", nagachichiEp3) {
		t.Fatalf("expected Ep 3 match inside 01-03 batch")
	}

	nagachichiEp4 := nagachichiEp1
	nagachichiEp4.Episode = 4
	if rssItemMatchesRequest("[AmateurSubs] Nagachichi Nagai-san 01-03 (English subs) [WEBRip 1080p HEVC AAC] (ながちち永井さん THE ANIMATION)", nagachichiEp4) {
		t.Fatalf("expected Ep 4 to be REJECTED for 01-03 batch")
	}
}

func TestRSSItemMatchesBracketEpisodePipeAndParenAliases(t *testing.T) {
	mouseCursor := PlaybackPrepareRequest{
		Title:       "Mouse Cursor de Genjitsu o Sousa Dekiru You ni Natta no de, Onnanoko o Ippai Click Shima~su",
		TitleRomaji: "Mouse Cursor de Genjitsu o Sousa Dekiru You ni Natta no de, Onnanoko o Ippai Click Shima~su",
		Episode:     7,
		Season:      1,
	}
	if !rssItemMatchesRequest("[桜都字幕组] 因为鼠标光标似乎可以操控现实，所以我要疯狂点击女孩子 / Mouse Cursor de Genjitsu o Sousa Dekiru You ni Natta no de, Onnanoko o Ippai Click Shima~su [07][1080P][简繁内封]", mouseCursor) {
		t.Fatalf("expected bracketed [07] bilingual release to match")
	}

	goblin := PlaybackPrepareRequest{
		Title:        "Tensei Goblin dakedo Shitsumon Aru?",
		TitleRomaji:  "Tensei Goblin dakedo Shitsumon Aru?",
		TitleEnglish: "So What's Wrong with Getting Reborn as a Goblin?",
		Episode:      10,
		Season:       1,
	}
	if !rssItemMatchesRequest("[Judas] Tensei Goblin dakedo Shitsumon Aru? (So What's Wrong with Getting Reborn as a Goblin?) - S01E10 [1080p][HEVC x265 10bit][Multi-Subs] (Weekly)", goblin) {
		t.Fatalf("expected Judas parenthetical alias + (Weekly) release to match")
	}
	if !rssItemMatchesRequest("[Unfucked] So What's Wrong with Getting Reborn as a Goblin? - S01E10 (1080p CR WEB-DL AVC AAC 2.0) [Multi-Subs] | Tensei Goblin dakedo Shitsumon Aru?", goblin) {
		t.Fatalf("expected Unfucked pipe-separated release to match")
	}

	snowWidow := PlaybackPrepareRequest{
		Title:        "Hitozukiai ga Nigate na Miboujin no Yukionna-san to Noroi no Yubiwa",
		TitleRomaji:  "Hitozukiai ga Nigate na Miboujin no Yukionna-san to Noroi no Yubiwa",
		TitleEnglish: "The Lonely Snow Widow and the Cursed Ring",
		Episode:      8,
		Season:       1,
	}
	if !rssItemMatchesRequest("[HentaiHub] The Lonely Snow Widow and the Cursed Ring S01E08 720p UNCENSORED OV WEB-DL AAC2.0 H.264 (Hitozukiai ga Nigate na Miboujin no Yukionna-san to Noroi no Yubiwa, English-Sub)", snowWidow) {
		t.Fatalf("expected HentaiHub S01E08 release to match")
	}
}

func TestRSSItemMagnetExtractsMikananiInfoHashFromURL(t *testing.T) {
	item := rssItem{
		Title: "[LoliHouse] Bleach [27-50 合集]",
		Link:  "https://mikanani.me/Home/Episode/9a2fb177e30dd4018dd404e86ab126932fe51941",
	}
	item.Enclosure.URL = "https://mikanani.me/Download/20261108/9a2fb177e30dd4018dd404e86ab126932fe51941.torrent"
	magnet := rssItemMagnet(item)
	if !strings.HasPrefix(magnet, "magnet:?xt=urn:btih:9a2fb177e30dd4018dd404e86ab126932fe51941") {
		t.Fatalf("expected magnet built from Mikanani URL hash, got %q", magnet)
	}
}
