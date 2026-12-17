package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAbsoluteEpisodeRequiresMatchingWorkAndEpisode(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	body := `{"mappings":{"mal_id":21881},"episodes":{"3":{"episode":"3","absoluteEpisodeNumber":15}}}`
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 21881, Episode: 3, Season: 2}
	if got := enrichAbsoluteEpisode(context.Background(), query); got.AbsoluteEpisode != 15 || got.Episode != 3 {
		t.Fatalf("verified absolute number not retained: %+v", got)
	}
	for _, invalid := range []string{
		`{"mappings":{"mal_id":999},"episodes":{"3":{"episode":"3","absoluteEpisodeNumber":15}}}`,
		`{"mappings":{"mal_id":21881},"episodes":{"3":{"episode":"4","absoluteEpisodeNumber":15}}}`,
		`{"mappings":{"mal_id":21881},"episodes":{"3":{"episode":"3","absoluteEpisodeNumber":0}}}`,
	} {
		body = invalid
		if got := enrichAbsoluteEpisode(context.Background(), query); got.AbsoluteEpisode != 0 {
			t.Fatalf("unverified absolute number accepted: %+v", got)
		}
	}
}

func TestMappedIMDbEpisodeUsesPublishedSeasonNotFranchiseOrder(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	mapping := `{"mappings":{"mal_id":21881,"imdb_id":"tt2250192","thetvdb_id":259640},"episodes":{"1":{"episode":"1","seasonNumber":2,"episodeNumber":1,"tvdbShowId":259640}}}`
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		body := mapping
		if r.URL.Host == "v3-cinemeta.strem.io" {
			body = `{"meta":{"id":"tt2250192","type":"series","videos":[{"id":"tt2250192:2:1","season":2,"episode":1}]}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 21881, Episode: 1, Season: 1, EpisodeCount: 24}
	mapped := mappedIMDbEpisode(context.Background(), query)
	if mapped.VideoID != "tt2250192:2:1" || mapped.Season != 1 {
		t.Fatal("mapping missing or local episode numbering changed")
	}
	mapping = strings.Replace(mapping, `"tvdbShowId":259640`, `"tvdbShowId":999`, 1)
	if mappedIMDbEpisode(context.Background(), query).VideoID != "" {
		t.Fatal("conflicting episode mapping accepted")
	}
}

func TestEpisodeNumberingRetainsOnlyVerifiedSeasonalPair(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	body := `{"mappings":{"mal_id":123,"thetvdb_id":456},"episodes":{"4":{"episode":"4","absoluteEpisodeNumber":50,"seasonNumber":2,"episodeNumber":16,"tvdbShowId":456}}}`
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 123, Episode: 4, Season: 1}
	got := enrichAbsoluteEpisode(context.Background(), query)
	if got.Episode != 4 || got.AbsoluteEpisode != 50 || got.MappedSeason != 2 || got.MappedEpisode != 16 {
		t.Fatalf("verified numbering lost: %+v", got)
	}
	body = strings.Replace(body, `"tvdbShowId":456`, `"tvdbShowId":999`, 1)
	got = enrichAbsoluteEpisode(context.Background(), query)
	if got.MappedSeason != 0 || got.MappedEpisode != 0 {
		t.Fatalf("conflicting seasonal mapping accepted: %+v", got)
	}
}

func TestNumberingConflictDoesNotUseFreshMappingToBypassQuarantine(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	called := false
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(*http.Request) (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 123, Episode: 4, Season: 1, EpisodeCount: 12, NumberingConflict: true}
	if got := enrichAbsoluteEpisode(context.Background(), query); got.AbsoluteEpisode != 0 || got.MappedSeason != 0 {
		t.Fatalf("quarantined numbering was restored: %+v", got)
	}
	if got := resolveSubtitleEpisodeIdentity(context.Background(), query); got.VideoID != "" || called {
		t.Fatal("quarantined numbering was queried or assigned an external episode")
	}
}

func TestCompleteStoredNumberingDoesNotWaitForNetwork(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	called := false
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(*http.Request) (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 123, Episode: 4, Season: 1, AbsoluteEpisode: 16, MappedSeason: 2, MappedEpisode: 4}
	got := enrichAbsoluteEpisode(context.Background(), query)
	if called || got.AbsoluteEpisode != 16 || got.MappedSeason != 2 || got.MappedEpisode != 4 {
		t.Fatal("complete stored numbering did not remain available offline")
	}
}

func TestVirtualEpisodeRequiresMatchingExternalWorkAndEpisode(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	body := `{"mappings":{"mal_id":37932,"thetvdb_id":326270},"episodes":{"4":{"episode":"4","absoluteEpisodeNumber":16,"seasonNumber":2,"episodeNumber":4,"tvdbShowId":326270}}}`
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	query := PlaybackPrepareRequest{MALID: 37932, Episode: 4, Season: 1, VirtualEpisode: true}
	got := enrichAbsoluteEpisode(context.Background(), query)
	if !got.VirtualEpisodeVerified || got.AbsoluteEpisode != 16 || got.MappedSeason != 2 || got.MappedEpisode != 4 {
		t.Fatalf("matching virtual episode was not verified: %+v", got)
	}
	for _, invalid := range []string{
		strings.Replace(body, `"mal_id":37932`, `"mal_id":999`, 1),
		strings.Replace(body, `"episode":"4"`, `"episode":"5"`, 1),
		`{"mappings":{"mal_id":37932},"episodes":{}}`,
	} {
		body = invalid
		if got := enrichAbsoluteEpisode(context.Background(), query); got.VirtualEpisodeVerified {
			t.Fatal("unverified virtual episode was accepted")
		}
	}
}
