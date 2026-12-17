package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type streamMappingTransport func(*http.Request) (*http.Response, error)

func (f streamMappingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStremioKitsuIdentityRequiresExplicitMatchingWorkAndEpisode(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	body := `{"mappings":{"mal_id":21881,"kitsu_id":8174},"episodes":{"16":{"episode":"16"}}}`
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.ani.zip" || r.URL.Query().Get("mal_id") != "21881" {
			t.Fatal("unexpected identity destination")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	var manifest ProviderManifest
	json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu"]}]}`), &manifest)
	query := PlaybackPrepareRequest{MALID: 21881, Episode: 16}
	if got := streamIdentity(context.Background(), manifest, query); got.ID != "kitsu:8174:16" {
		t.Fatalf("identity: %+v", got)
	}
	body = `{"mappings":{"mal_id":999,"kitsu_id":8174},"episodes":{"16":{"episode":"16"}}}`
	if streamIdentity(context.Background(), manifest, query).ID != "" {
		t.Fatal("contradicting MAL mapping accepted")
	}
	body = `{"mappings":{"mal_id":21881,"kitsu_id":8174},"episodes":{}}`
	if streamIdentity(context.Background(), manifest, query).ID != "" {
		t.Fatal("unknown episode invented")
	}
}

func TestStremioDoesNotInferKitsuEpisodeWhenNumberingEvidenceConflicts(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	var calls atomic.Int32
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		body := `{"mappings":{"mal_id":123,"kitsu_id":456},"episodes":{"4":{"episode":"4"}}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	var manifest ProviderManifest
	if err := json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu:"]}]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	query := PlaybackPrepareRequest{MALID: 123, Episode: 4, NumberingConflict: true}
	if identities := streamIdentities(context.Background(), manifest, query); len(identities) != 0 || calls.Load() != 0 {
		t.Fatalf("conflicting mapping bypassed quarantine: identities=%v calls=%d", identities, calls.Load())
	}
	query.KitsuID = 456
	if identities := streamIdentities(context.Background(), manifest, query); len(identities) != 0 || calls.Load() != 0 {
		t.Fatalf("conflicting episode used direct Kitsu mapping: identities=%v calls=%d", identities, calls.Load())
	}
	manifest = ProviderManifest{}
	if err := json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["mal:"]}]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	if identities := streamIdentities(context.Background(), manifest, query); len(identities) != 1 || identities[0].ID != "mal:123:4" || calls.Load() != 0 {
		t.Fatalf("verified work-local identity was lost: identities=%v calls=%d", identities, calls.Load())
	}
}

func TestStremioUsesWorkLocalEpisodeWhenAbsoluteNumberDiffers(t *testing.T) {
	var paths atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream/anime/kitsu:41358:4.json" {
			paths.Add(1)
			fmt.Fprint(w, `{"streams":[{"infoHash":"0123456789012345678901234567890123456789"}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer provider.Close()
	allowLocalProviderForTest(t, provider.URL)
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.ani.zip" && r.URL.Query().Get("mal_id") == "37932" {
			body := `{"mappings":{"mal_id":37932,"kitsu_id":41358},"episodes":{"4":{"episode":"4"}}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	var manifest ProviderManifest
	if err := json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu:"]}]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	query := PlaybackPrepareRequest{MALID: 37932, Episode: 4, AbsoluteEpisode: 16, MappedSeason: 2, MappedEpisode: 4}
	results := searchStremioStreams(context.Background(), ProviderServer{ID: "fixture", ManifestURL: provider.URL + "/manifest.json"}, manifest, query)
	if len(results) != 1 || paths.Load() != 1 {
		t.Fatalf("work-local episode was not sent to addon: results=%d paths=%d", len(results), paths.Load())
	}
}

func TestStremioRejectsExplicitlyContradictoryStreamLabels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"streams":[
			{"infoHash":"1111111111111111111111111111111111111111","title":"Quanzhi Gaoshou - 04"},
			{"infoHash":"2222222222222222222222222222222222222222","title":"Quanzhi Gaoshou 2 S02E05"},
			{"infoHash":"3333333333333333333333333333333333333333","title":"Quanzhi Gaoshou 2 S02E04 Season 3"},
			{"infoHash":"4444444444444444444444444444444444444444","title":"Quanzhi Gaoshou 2 - 04"},
			{"infoHash":"5555555555555555555555555555555555555555","title":"1080p WEB-DL"},
			{"infoHash":"6666666666666666666666666666666666666666","title":"Quanzhi Gaoshou - 16"}
		]}`)
	}))
	defer server.Close()
	allowLocalProviderForTest(t, server.URL)
	var manifest ProviderManifest
	if err := json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["mal:"]}]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	query := PlaybackPrepareRequest{MALID: 37932, Title: "Quanzhi Gaoshou 2", RelatedTitles: []string{"Quanzhi Gaoshou"}, Season: 1, Episode: 4, SeasonUnverified: true, MappedSeason: 2, MappedEpisode: 4, AbsoluteEpisode: 16}
	results := searchStremioStreams(context.Background(), ProviderServer{ID: "fixture", ManifestURL: server.URL + "/manifest.json"}, manifest, query)
	hashes := map[string]bool{}
	for _, result := range results {
		hashes[result.InfoHash] = true
	}
	for _, hash := range []string{strings.Repeat("4", 40), strings.Repeat("5", 40), strings.Repeat("6", 40)} {
		if !hashes[hash] {
			t.Errorf("compatible or neutral stream rejected: %s", hash)
		}
	}
	for _, hash := range []string{strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)} {
		if hashes[hash] {
			t.Errorf("contradictory stream accepted: %s", hash)
		}
	}
}

func TestStremioFileIndexSurvivesPoolAndConflictsAreNotGuessed(t *testing.T) {
	base := "magnet:?xt=urn:btih:0123456789012345678901234567890123456789"
	if got := pooledMagnets([]ProviderSearchResult{{Magnet: base}, {Magnet: base + "&so=2"}}); len(got) != 1 || !strings.Contains(got[0], "so=2") {
		t.Fatal("later explicit selection discarded")
	}
	if got := pooledMagnets([]ProviderSearchResult{{Magnet: base + "&so=1"}, {Magnet: base + "&so=2"}}); len(got) != 0 {
		t.Fatal("conflicting episode file selected")
	}
}

func TestStremioStreamAccountReferenceUsesConfiguredPathAndExactIdentity(t *testing.T) {
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "AniriumIntegration/2.3" {
			t.Errorf("provider client did not identify Anirium")
		}
		switch r.URL.Path {
		case "/config/manifest.json":
			fmt.Fprint(w, `{"id":"fixture.stremio","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["mal:"]}]}`)
		case "/config/stream/anime/mal:21881:16.json":
			calls.Add(1)
			fmt.Fprint(w, `{"streams":[{"infoHash":"0123456789012345678901234567890123456789","fileIdx":2,"title":"exact episode"},{"infoHash":"invalid"},{"infoHash":"0123456789012345678901234567890123456789","fileIdx":-1}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	allowLocalProviderForTest(t, remote.URL)
	endpoint := remote.URL + "/config/manifest.json"
	server := ProviderServer{ID: remoteManifestReferenceID(endpoint), Kind: "remote-manifest", ManifestURL: endpoint, Enabled: true}
	query := PlaybackPrepareRequest{MALID: 21881, Episode: 16, Season: 1, AuthorizedAddonIDs: []string{server.ID}}
	results := searchProviderServersSubset(query, context.Background(), []ProviderServer{server})
	if len(results) != 1 || calls.Load() != 1 {
		t.Fatalf("stream adapter skipped/repeated: %d calls=%d", len(results), calls.Load())
	}
	magnets := pooledMagnets(results)
	uri, _ := url.Parse(magnets[0])
	if uri.Query().Get("so") != "2" {
		t.Fatal("explicit file index lost")
	}
	query.AuthorizedAddonIDs = nil
	if len(searchProviderServersSubset(query, context.Background(), []ProviderServer{server})) != 0 || calls.Load() != 1 {
		t.Fatal("uninstalled addon executed")
	}
}

func TestStremioCombinesResultsForVerifiedIdentities(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream/anime/kitsu:42:3.json":
			fmt.Fprint(w, `{"streams":[{"infoHash":"0123456789012345678901234567890123456789"}]}`)
		case "/stream/series/tt123:2:3.json":
			fmt.Fprint(w, `{"streams":[{"infoHash":"abcdefabcdefabcdefabcdefabcdefabcdefabcd"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	allowLocalProviderForTest(t, remote.URL)
	var manifest ProviderManifest
	if err := json.Unmarshal([]byte(`{"id":"fixture","types":["anime","series"],"resources":["stream"],"idPrefixes":["kitsu:","tt"]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	query := PlaybackPrepareRequest{KitsuID: 42, VideoID: "tt123:2:3", MediaType: "series", Episode: 3}

	results := searchStremioStreams(context.Background(), ProviderServer{ID: "fixture", ManifestURL: remote.URL + "/manifest.json"}, manifest, query)

	if len(pooledMagnets(results)) != 2 {
		t.Fatalf("verified identities did not contribute both sources: %+v", results)
	}
}

func TestStremioSlowIdentityDoesNotBlockAvailableSource(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "kitsu:") {
			fmt.Fprint(w, `{"streams":[{"infoHash":"0123456789012345678901234567890123456789"}]}`)
			return
		}
		<-r.Context().Done()
	}))
	defer remote.Close()
	allowLocalProviderForTest(t, remote.URL)
	var manifest ProviderManifest
	if err := json.Unmarshal([]byte(`{"id":"fixture","types":["anime","series"],"resources":["stream"],"idPrefixes":["kitsu:","tt"]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()

	results := searchStremioStreams(ctx, ProviderServer{ID: "fixture", ManifestURL: remote.URL + "/manifest.json"}, manifest, PlaybackPrepareRequest{KitsuID: 42, VideoID: "tt123:2:3", MediaType: "series", Episode: 3})

	if len(results) != 1 || time.Since(started) >= 4*time.Second {
		t.Fatalf("slow identity blocked ready source after %v: %+v", time.Since(started), results)
	}
}

func TestStremioStreamManifestFiltersRemainIndependentOfNativeCapabilities(t *testing.T) {
	var manifest ProviderManifest
	json.Unmarshal([]byte(`{"id":"fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu:"]}]}`), &manifest)
	if !hasStremioStreams(manifest) || supportsStremioResource(manifest, "stream", "anime", "mal:1:1") || supportsStremioSubtitleResource(manifest, "series", "tt1:1:1") {
		t.Fatal("resource scope changed")
	}
}

func TestPlayerPrepareMetadataContractAcceptedButUnknownFieldsRejected(t *testing.T) {
	input, err := decodePlaybackPrepare(strings.NewReader(`{"title":"Work","season":1,"episode":1,"malId":21881,"episodeCount":24,"format":"TV","token":"fixture","deviceId":"fixture"}`))
	if err != nil || input.MALID != 21881 || input.EpisodeCount != 24 {
		t.Fatalf("current player contract rejected: %v", err)
	}
	if _, err := decodePlaybackPrepare(strings.NewReader(`{"title":"Work","season":1,"episode":1,"providerServers":[]}`)); err == nil {
		t.Fatal("player can inject providers")
	}
}

func TestStremioStreamFallsBackToVerifiedIMDbIdentityWhenKitsuMissing(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.ani.zip" || r.URL.Query().Get("mal_id") != "63045" {
			t.Fatalf("unexpected identity lookup host=%s query=%s", r.URL.Host, r.URL.RawQuery)
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"mappings":{"mal_id":63045,"kitsu_id":null},"episodes":{}}`)),
			Header:     make(http.Header),
		}, nil
	})}

	var resolveCalls atomic.Int32
	snapshots := newProviderSnapshotStore()
	snapshots.resolveIdentity = func(_ context.Context, req PlaybackPrepareRequest) PlaybackPrepareRequest {
		resolveCalls.Add(1)
		req.VideoID = "tt41054228:1:4"
		req.MediaType = "series"
		req.Season = 1
		return req
	}

	var ttAndKitsuManifest ProviderManifest
	_ = json.Unmarshal([]byte(`{"id":"com.stremio.torrentio.addon","types":["movie","series","anime"],"resources":["stream"],"idPrefixes":["tt","kitsu"]}`), &ttAndKitsuManifest)

	var kitsuOnlyManifest ProviderManifest
	_ = json.Unmarshal([]byte(`{"id":"fixture.kitsu.only","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu:"]}]}`), &kitsuOnlyManifest)

	query := PlaybackPrepareRequest{
		MALID:             63045,
		Episode:           4,
		EpisodeCount:      4,
		Format:            "ONA",
		ManifestSnapshots: snapshots,
	}

	if got := streamIdentity(context.Background(), kitsuOnlyManifest, query); got.ID != "" || resolveCalls.Load() != 0 {
		t.Fatalf("kitsu-only manifest should return empty without resolving IMDb: got=%+v calls=%d", got, resolveCalls.Load())
	}

	got1 := streamIdentity(context.Background(), ttAndKitsuManifest, query)
	got2 := streamIdentity(context.Background(), ttAndKitsuManifest, query)
	if got1.Media != "series" || got1.ID != "tt41054228:1:4" || got2 != got1 {
		t.Fatalf("expected verified IMDb fallback tt41054228:1:4, got %+v / %+v", got1, got2)
	}
	if resolveCalls.Load() != 1 {
		t.Fatalf("expected single-flight episodeIdentity lookup (1 call), got %d", resolveCalls.Load())
	}
}

func TestStremioFallbackFromEmptyMALToKitsuDirectHTTPSStream(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			fmt.Fprint(w, `{"id":"fenixflix.fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["mal","kitsu"]}]}`)
		case "/stream/anime/mal:59741:1.json":
			fmt.Fprint(w, `{"streams":[]}`)
		case "/stream/anime/kitsu:49183:1.json":
			fmt.Fprint(w, `{"streams":[{"name":"🇧🇷 Dublado\n🔥 Natsu","title":"1080p","url":"https://cdn.example.com/dublados/419771.mp4"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	t.Setenv("ANIRIUM_PROVIDER_LOCAL_ORIGINS", remote.URL)

	var manifest ProviderManifest
	if err := json.Unmarshal([]byte(`{"id":"fenixflix.fixture","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["mal","kitsu"]}]}`), &manifest); err != nil {
		t.Fatal(err)
	}
	server := ProviderServer{ID: "fenixflix.fixture", ManifestURL: remote.URL + "/manifest.json", Enabled: true}
	query := PlaybackPrepareRequest{MALID: 59741, KitsuID: 49183, Episode: 1, TitleRomaji: "Tsuihou sareta Tensei Juukishi"}
	results := searchStremioStreams(context.Background(), server, manifest, query)
	if len(results) != 1 {
		t.Fatalf("expected 1 direct HTTPS stream after kitsu fallback, got %+v", results)
	}
	if results[0].Magnet != "https://cdn.example.com/dublados/419771.mp4" {
		t.Fatalf("unexpected direct stream URL: %+v", results[0])
	}
	if results[0].AudioLangHint != "por" {
		t.Fatalf("expected AudioLangHint=por, got %q", results[0].AudioLangHint)
	}
	if results[0].NeedsTitleMatch {
		t.Fatal("stremio stream should not require RSS title matching")
	}
	sources, hints := pooledPlaybackSources(results)
	if len(sources) != 1 || sources[0] != results[0].Magnet || hints[sources[0]] != "por" {
		t.Fatalf("pooledPlaybackSources lost direct URL or hint: sources=%v hints=%v", sources, hints)
	}
	if persisted := onlyTorrentMagnets(sources); len(persisted) != 0 {
		t.Fatalf("onlyTorrentMagnets should exclude direct HTTPS URLs: %v", persisted)
	}
}

func TestSearchProviderServersPreservesStremioDirectStreamWithoutRomajiTitle(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			fmt.Fprint(w, `{"id":"fenixflix.test","types":["anime"],"resources":[{"name":"stream","types":["anime"],"idPrefixes":["kitsu"]}]}`)
		case "/stream/anime/kitsu:49183:1.json":
			fmt.Fprint(w, `{"streams":[{"name":"🇧🇷 Dublado\n🔥 Natsu","title":"🇧🇷 Dublado\n🔥 Natsu","url":"https://cdn.example.com/dublados/419771.mp4"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	t.Setenv("ANIRIUM_PROVIDER_LOCAL_ORIGINS", remote.URL)

	query := PlaybackPrepareRequest{
		MALID:              59741,
		KitsuID:            49183,
		Episode:            1,
		TitleRomaji:        "Tsuihou sareta Tensei Juukishi",
		AuthorizedAddonIDs: []string{"fenixflix.test"},
		AccountProviderServers: []ProviderServer{
			{ID: "fenixflix.test", ManifestURL: remote.URL + "/manifest.json", Enabled: true, TimeoutMS: 5000},
		},
	}
	results := searchProviderServers(query, context.Background())
	if len(results) != 1 || results[0].Magnet != "https://cdn.example.com/dublados/419771.mp4" {
		t.Fatalf("expected Stremio direct stream to survive searchProviderServers, got %+v", results)
	}
}
