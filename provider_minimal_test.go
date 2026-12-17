package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceOwnsProviderTextQueries(t *testing.T) {
	queries := providerTextQueries(PlaybackPrepareRequest{Title: "Native", TitleRomaji: "Native", TitleEnglish: "English", Season: 2, Episode: 3})
	if len(queries) != 8 || queries[0] != "Native S02E03" || queries[1] != "English S02E03" {
		t.Fatalf("queries: %v", queries)
	}
	if providerTextQueries(PlaybackPrepareRequest{Title: "Native", Episode: 0, Season: 1}) != nil {
		t.Fatal("invalid episode accepted")
	}
}

func TestMinimalSearchRetainsMagnetWhenOtherQueriesTimeout(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"results":[{"title":"Example - 03 [1080p]","link":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789"}]}`)
			return
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	results := searchMinimalProvider(ctx, server.URL+"/search", "fixture", PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 3})

	if len(results) != 1 {
		t.Fatalf("completed magnet lost after deadline: %+v", results)
	}
}

func TestMinimalSearchReturnsReadySourceWhenOtherQueriesStall(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"results":[{"title":"Example - 03 [1080p]","link":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789"}]}`)
			return
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()

	results := searchMinimalProvider(ctx, server.URL+"/search", "fixture", PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 3})

	if len(results) != 1 || time.Since(started) >= 4*time.Second {
		t.Fatalf("stalled queries blocked ready result after %v: %+v", time.Since(started), results)
	}
}

func TestProviderTextQueriesIncludeAllTitlesAndAbsoluteEpisode(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Primary", Aliases: []string{"First Alias", "Second Alias", "Third Alias", "Fourth Alias"}, Season: 2, Episode: 3, AbsoluteEpisode: 15}
	queries := providerTextQueries(query)

	for _, want := range []string{"Fourth Alias S02E03", "Fourth Alias - 15", "Primary 15"} {
		if !slices.Contains(queries, want) {
			t.Errorf("missing query %q", want)
		}
	}
	if queries[4] != "Fourth Alias S02E03" {
		t.Fatalf("aliases not prioritized fairly: %v", queries)
	}
}

func TestSearchQueriesIncludeGenericSpacingAndApostropheVariants(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "The King's Avatar", TitleRomaji: "Quanzhi Gaoshou", Episode: 4, Season: 2}
	queries := providerTextQueries(query)
	for _, want := range []string{"The Kings Avatar S02E04", "QuanzhiGaoshou S02E04"} {
		if !slices.Contains(queries, want) {
			t.Errorf("missing generic title variant %q", want)
		}
	}
	rssQueries := buildRSSSearchQueries(query)
	for _, want := range []string{"The Kings Avatar 04", "QuanzhiGaoshou 04"} {
		if !slices.Contains(rssQueries, want) {
			t.Errorf("missing feed title variant %q", want)
		}
	}
}

func TestTitleEnrichmentAddsVerifiedSynonymsWhenExistingTitlesPresent(t *testing.T) {
	previousClient := providerHTTPClient
	malTitleCacheMu.Lock()
	previousCache := malTitleCache
	malTitleCache = map[int]malTitleMetadata{}
	malTitleCacheMu.Unlock()
	defer func() {
		providerHTTPClient = previousClient
		malTitleCacheMu.Lock()
		malTitleCache = previousCache
		malTitleCacheMu.Unlock()
	}()
	body := `{"data":{"Media":{"idMal":123,"title":{"romaji":"Quanzhi Gaoshou","english":"The King's Avatar","native":"全职高手"},"synonyms":["Quan Zhi Gao Shou"]}}}`
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 123, Title: "Quanzhi Gaoshou", TitleEnglish: "The King's Avatar", TitleNative: "全职高手", Aliases: []string{"Existing alias"}}
	got := enrichPlaybackTitlesFromMAL(context.Background(), query)
	if !slices.Contains(got.Aliases, "Quan Zhi Gao Shou") {
		t.Fatalf("verified synonym omitted: %v", got.Aliases)
	}
	body = strings.Replace(body, `"idMal":123`, `"idMal":456`, 1)
	query.MALID = 124
	if got := enrichPlaybackTitlesFromMAL(context.Background(), query); slices.Contains(got.Aliases, "Quan Zhi Gao Shou") {
		t.Fatal("synonyms from a different work were accepted")
	}
}

func TestTitleLookupsRunConcurrentlyAndKeepRelatedResultsOnActiveFailure(t *testing.T) {
	previousClient := providerHTTPClient
	malTitleCacheMu.Lock()
	previousCache := malTitleCache
	malTitleCache = map[int]malTitleMetadata{}
	malTitleCacheMu.Unlock()
	defer func() {
		providerHTTPClient = previousClient
		malTitleCacheMu.Lock()
		malTitleCache = previousCache
		malTitleCacheMu.Unlock()
	}()
	var calls atomic.Int32
	bothStarted := make(chan struct{})
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		var request struct {
			Variables struct {
				MALID int `json:"idMal"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		if calls.Add(1) == 2 {
			close(bothStarted)
		}
		select {
		case <-bothStarted:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if request.Variables.MALID == 123 {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		}
		body := `{"data":{"Media":{"idMal":456,"title":{"romaji":"Verified Base"},"synonyms":[]}}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	got := enrichPlaybackTitlesFromMAL(ctx, PlaybackPrepareRequest{MALID: 123, RelatedMALIDs: []int{456}, Title: "Current"})
	if calls.Load() != 2 || !slices.Contains(got.RelatedTitles, "Verified Base") || got.Title != "Current" {
		t.Fatalf("lookups were not concurrent or discarded the valid result: calls=%d query=%+v", calls.Load(), got)
	}
}

func TestRelatedWorkSynonymsRemainSeparateAndRequireVerifiedNumbering(t *testing.T) {
	previousClient := providerHTTPClient
	malTitleCacheMu.Lock()
	previousCache := malTitleCache
	malTitleCache = map[int]malTitleMetadata{}
	malTitleCacheMu.Unlock()
	defer func() {
		providerHTTPClient = previousClient
		malTitleCacheMu.Lock()
		malTitleCache = previousCache
		malTitleCacheMu.Unlock()
	}()
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		var request struct {
			Variables struct {
				MALID int `json:"idMal"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		body := `{"data":{"Media":{"idMal":123,"title":{"romaji":"Current 2"},"synonyms":[]}}}`
		if request.Variables.MALID == 456 {
			body = `{"data":{"Media":{"idMal":456,"title":{"romaji":"Original"},"synonyms":["Verified Base Alias"]}}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	query := enrichPlaybackTitlesFromMAL(context.Background(), PlaybackPrepareRequest{MALID: 123, RelatedMALIDs: []int{456, 789}, Title: "Current 2", Episode: 4, Season: 2, SeasonUnverified: true, AbsoluteEpisode: 16})
	if !slices.Contains(query.RelatedTitles, "Verified Base Alias") || slices.Contains(query.Aliases, "Verified Base Alias") {
		t.Fatalf("related synonym classified incorrectly: %+v", query)
	}
	if slices.Contains(query.RelatedTitles, "Current 2") {
		t.Fatal("accepted titles from a mismatched MAL identity")
	}
	if !rssItemMatchesRequest("Verified Base Alias - 16", query) || rssItemMatchesRequest("Verified Base Alias - 04", query) {
		t.Fatal("related synonym did not require verified episode numbering")
	}
}

func TestMinimalSourceMatchesAbsoluteEpisode(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example", Season: 2, Episode: 3, AbsoluteEpisode: 15}
	for _, title := range []string{"Example - 15 [1080p]", "Example [13-24]"} {
		if !minimalSourceMatches(title, query) {
			t.Errorf("absolute episode rejected: %s", title)
		}
	}
	if minimalSourceMatches("Example - 16 [1080p]", query) {
		t.Fatal("different absolute episode accepted")
	}
}

func TestVerifiedSeasonalNumberingIsSearchedAndValidated(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 4, MappedSeason: 2, MappedEpisode: 16, AbsoluteEpisode: 50}
	if !slices.Contains(providerTextQueries(query), "Example S02E16") {
		t.Fatal("verified seasonal numbering missing from searches")
	}
	for _, title := range []string{"Example S02E16", "Example Season 2 [13-20]", "Example - 50"} {
		if !minimalSourceMatches(title, query) || !rssItemMatchesRequest(title, query) {
			t.Errorf("verified numbering rejected: %s", title)
		}
	}
	for _, title := range []string{"Example S02E04", "Example S01E16", "Example S02E50"} {
		if rssItemMatchesRequest(title, query) {
			t.Errorf("mixed numbering systems accepted: %s", title)
		}
	}
}

func TestUnverifiedSeasonIsNotUsedAsConfirmedEpisodePair(t *testing.T) {
	query := PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 4, SeasonUnverified: true}
	if slices.Contains(providerTextQueries(query), "Example S01E04") || rssItemMatchesRequest("Example S01E04", query) || minimalSourceMatches("Example S01E04", query) {
		t.Fatal("unverified season was treated as a confirmed episode pair")
	}
	if !rssItemMatchesRequest("Example - 04", query) {
		t.Fatal("known local episode was discarded")
	}
	query.MappedSeason, query.MappedEpisode = 1, 4
	if !slices.Contains(providerTextQueries(query), "Example S01E04") || !rssItemMatchesRequest("Example S01E04", query) {
		t.Fatal("confirmed seasonal pair was not restored")
	}
}

func TestMinimalProviderValidatesBeforeDeduplicationAndPreservesDiscoveryHints(t *testing.T) {
	base := "magnet:?xt=urn:btih:1111111111111111111111111111111111111111"
	first := base + "&tr=" + url.QueryEscape("https://one.invalid/announce")
	second := base + "&tr=" + url.QueryEscape("https://two.invalid/announce")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"results": []MinimalProviderResult{
			{Title: "Example Sequel - 03", Link: first},
			{Title: "Example - 03", Link: first},
			{Title: "Example - 03", Link: second},
		}})
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	query := PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 3}
	results := validatedProviderResults(searchMinimalProvider(context.Background(), server.URL, "fixture", query), query)
	if len(results) != 1 {
		t.Fatalf("valid result or duplicate discovery hints lost: %+v", results)
	}
	merged := pooledMagnets(results)
	if len(merged) != 1 {
		t.Fatalf("expected one torrent: %v", merged)
	}
	parsed, err := url.Parse(merged[0])
	if err != nil || len(parsed.Query()["tr"]) != 2 {
		t.Fatalf("trackers lost from duplicate torrent: %v %v", merged, err)
	}
}

func TestMinimalProviderContractKeepsUnknownCounts(t *testing.T) {
	var data struct {
		Results []MinimalProviderResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(`{"results":[{"title":"Raw [1080p]","link":"magnet:?xt=urn:btih:abc","seeders":null,"leechers":0}]}`), &data); err != nil {
		t.Fatal(err)
	}
	if data.Results[0].Seeders != nil || data.Results[0].Leechers == nil || *data.Results[0].Leechers != 0 {
		t.Fatal("unknown and zero counts conflated")
	}
	contract := MinimalProviderSearch{Parameter: "q", Response: "results", Fields: []string{"title", "link", "seeders", "leechers"}}
	if !contract.supported() {
		t.Fatal("minimal contract rejected")
	}
	contract.Parameter = "title"
	if contract.supported() {
		t.Fatal("legacy contract accepted as minimal")
	}
	if !reflect.DeepEqual(data.Results[0].Title, "Raw [1080p]") {
		t.Fatal("provider title interpreted prematurely")
	}
}
