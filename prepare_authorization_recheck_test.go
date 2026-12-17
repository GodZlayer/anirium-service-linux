package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestVirtualEpisodeWithoutVerifiedMappingNeverStartsProviderSearch(t *testing.T) {
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	var externalCalls atomic.Int32
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(*http.Request) (*http.Response, error) {
		externalCalls.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"mappings":{"mal_id":999},"episodes":{"4":{"episode":"4"}}}`)), Header: make(http.Header)}, nil
	})}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/service/session/validate" {
			fmt.Fprint(w, `{"status":"authorized","level":2,"accountId":"account-01","playerSessionId":"player-01"}`)
			return
		}
		fmt.Fprintf(w, `{"schema":1,"workId":%q,"episodeId":"","accountId":"account-01","playerSessionId":"player-01","title":"Example","episode":4,"season":1,"format":"TV","episodeCount":12,"virtualEpisode":true,"references":[{"provider":"mal","namespace":"anime:work","id":"37932"}]}`, fixtureCatalogWork)
	}))
	defer core.Close()
	t.Setenv("ANIRIUM_CORE_URL", core.URL)
	response := httptest.NewRecorder()
	body := `{"workId":"` + fixtureCatalogWork + `","episode":4,"season":1,"token":"token","deviceId":"device"}`
	newServiceHTTPHandler(0).ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/playback/prepare", strings.NewReader(body)))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "episode_identity_unverified") || externalCalls.Load() != 1 {
		t.Fatalf("unverified virtual episode reached search: status=%d calls=%d body=%s", response.Code, externalCalls.Load(), response.Body.String())
	}
}

func TestVirtualEpisodeFindsRelatedTitleWithVerifiedAbsoluteNumber(t *testing.T) {
	if !mediaToolsAvailable() {
		t.Skip("ffmpeg/ffprobe unavailable")
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest" {
			fmt.Fprint(w, `{"id":"provider-01","capabilities":["magnet.search"],"endpoints":{"search":"/search"}}`)
			return
		}
		fmt.Fprint(w, `{"sources":[{"title":"Quanzhi Gaoshou - 16","magnet":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789"}]}`)
	}))
	defer provider.Close()
	allowLocalProviderForTest(t, provider.URL)
	previous := providerHTTPClient
	defer func() { providerHTTPClient = previous }()
	providerHTTPClient = &http.Client{Transport: streamMappingTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return http.DefaultTransport.RoundTrip(r)
		}
		body := `{}`
		if r.URL.Host == "api.ani.zip" {
			body = `{"mappings":{"mal_id":37932,"thetvdb_id":326270},"episodes":{"4":{"episode":"4","absoluteEpisodeNumber":16,"seasonNumber":2,"episodeNumber":4,"tvdbShowId":326270}}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/service/session/validate" {
			fmt.Fprintf(w, `{"status":"authorized","level":2,"accountId":"account-01","playerSessionId":"player-01","authorizedAddonIds":["provider-01"],"installedAddons":[{"id":"provider-01","config":{"id":"provider-01","capabilities":["magnet.search"],"manifestUrl":%q}}]}`, provider.URL+"/manifest")
			return
		}
		fmt.Fprintf(w, `{"schema":1,"workId":%q,"episodeId":"","accountId":"account-01","playerSessionId":"player-01","title":"Quanzhi Gaoshou 2","relatedTitles":["Quanzhi Gaoshou"],"episode":4,"season":2,"format":"ONA","episodeCount":12,"virtualEpisode":true,"references":[{"provider":"mal","namespace":"anime:work","id":"37932"}]}`, fixtureCatalogWork)
	}))
	defer core.Close()
	t.Setenv("ANIRIUM_CORE_URL", core.URL)
	t.Cleanup(func() {
		stopPlaybackWorkers()
		swarmMu.Lock()
		resetPlaybackLocked()
		swarmMu.Unlock()
	})
	response := httptest.NewRecorder()
	body := `{"workId":"` + fixtureCatalogWork + `","episode":4,"season":1,"token":"token","deviceId":"device"}`
	newServiceHTTPHandler(0).ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/playback/prepare", strings.NewReader(body)))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"preparing"`) || !strings.Contains(response.Body.String(), `"sources":1`) {
		t.Fatalf("verified virtual episode did not find its related-title source: %d %s", response.Code, response.Body.String())
	}
}

// The real POST /playback/prepare handler must re-validate token/device with
// Core after provider search and before generation/grant/torrent starts.
func TestPrepareAuthRecheckGate(t *testing.T) {
	if !mediaToolsAvailable() {
		t.Skip("ffmpeg/ffprobe ausentes: prepare retorna antes do recheck; skip reportado")
	}
	cases := []struct {
		name       string
		coreStatus int
		coreBody   string
		wantStatus int
		wantReason string
	}{
		{"session revoked", 401, `{"reason":"session_revoked"}`, 401, "session_revoked"},
		{"token expired", 401, `{"reason":"token_expired"}`, 401, "token_expired"},
		{"plus required", 403, `{"reason":"plus_required"}`, 403, "plus_required"},
		{"core offline", 503, `{}`, 503, "core_unavailable"},
		{"account mismatch", 200, `{"status":"authorized","level":2,"accountId":"account-02","playerSessionId":"player-01"}`, 403, "account_mismatch"},
		{"session mismatch", 200, `{"status":"authorized","level":2,"accountId":"account-01","playerSessionId":"player-02"}`, 403, "session_mismatch"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var searches atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/manifest":
					fmt.Fprint(w, `{"id":"provider-01","capabilities":["magnet.search"],"endpoints":{"search":"/search-01"}}`)
				case "/search-01":
					searches.Add(1)
					fmt.Fprint(w, `{"sources":[{"magnet":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789","infoHash":"0123456789012345678901234567890123456789"}]}`)
				default:
					w.WriteHeader(404)
				}
			}))
			defer provider.Close()
			allowLocalProviderForTest(t, provider.URL)
			var coreCalls atomic.Int32
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/service/playback/context" {
					writeFixtureCatalogContext(w, "account-01", "player-01", "Title-01", 1)
					return
				}
				if coreCalls.Add(1) == 1 {
					fmt.Fprintf(w, `{"status":"authorized","level":2,"accountId":"account-01","playerSessionId":"player-01","authorizedAddonIds":["provider-01"],"installedAddons":[{"id":"provider-01","config":{"id":"provider-01","capabilities":["magnet.search"],"manifestUrl":%q}}]}`, provider.URL+"/manifest")
					return
				}
				w.WriteHeader(test.coreStatus)
				fmt.Fprint(w, test.coreBody)
			}))
			defer core.Close()
			t.Setenv("ANIRIUM_CORE_URL", core.URL)
			swarmMu.RLock()
			generationBefore := playbackGeneration
			playbackContextBefore := playbackContext
			swarmMu.RUnlock()
			grantMu.Lock()
			grantsBefore := len(grants)
			grantMu.Unlock()
			handler := newServiceHTTPHandler(0)
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/playback/prepare", strings.NewReader(
				`{"token":"token-01","deviceId":"device-01","workId":"`+fixtureCatalogWork+`","episodeId":"`+fixtureCatalogEpisode+`"}`))
			handler.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", response.Code, test.wantStatus, response.Body.String())
			}
			if reason := decodeRejectionBody(t, response); reason != test.wantReason {
				t.Fatalf("reason = %q, want %q (%s)", reason, test.wantReason, response.Body.String())
			}
			if searches.Load() != 1 {
				t.Fatalf("provider consulted %d vezes, want 1", searches.Load())
			}
			if coreCalls.Load() != 2 {
				t.Fatalf("core calls = %d, want 2 (validate + recheck)", coreCalls.Load())
			}
			swarmMu.RLock()
			generationAfter := playbackGeneration
			playbackContextAfter := playbackContext
			swarmMu.RUnlock()
			if generationAfter != generationBefore || playbackContextAfter != playbackContextBefore {
				t.Fatal("geração/contexto de playback iniciado apesar da rejeição")
			}
			grantMu.Lock()
			grantsAfter := len(grants)
			grantMu.Unlock()
			if grantsAfter != grantsBefore {
				t.Fatalf("grant iniciado: %d -> %d", grantsBefore, grantsAfter)
			}
		})
	}
}

func TestCatalogPrepareRejectsChangedProviderAuthorization(t *testing.T) {
	if !mediaToolsAvailable() {
		t.Skip("ffmpeg/ffprobe unavailable")
	}
	var searches atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest" {
			fmt.Fprint(w, `{"id":"provider-01","capabilities":["magnet.search"],"endpoints":{"search":"/search"}}`)
			return
		}
		searches.Add(1)
		fmt.Fprint(w, `{"sources":[{"title":"Example - 01","magnet":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789"}]}`)
	}))
	defer provider.Close()
	allowLocalProviderForTest(t, provider.URL)
	var coreCalls atomic.Int32
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/service/playback/context" {
			writeFixtureCatalogContext(w, "account-01", "player-01", "Example", 1)
			return
		}
		if coreCalls.Add(1) == 1 {
			fmt.Fprintf(w, `{"status":"authorized","level":2,"accountId":"account-01","playerSessionId":"player-01","authorizedAddonIds":["provider-01"],"installedAddons":[{"id":"provider-01","config":{"id":"provider-01","capabilities":["magnet.search"],"manifestUrl":%q}}]}`, provider.URL+"/manifest")
			return
		}
		fmt.Fprint(w, `{"status":"authorized","level":2,"accountId":"account-01","playerSessionId":"player-01"}`)
	}))
	defer core.Close()
	t.Setenv("ANIRIUM_CORE_URL", core.URL)
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/playback/prepare", strings.NewReader(`{"token":"token","deviceId":"device","workId":"`+fixtureCatalogWork+`","episodeId":"`+fixtureCatalogEpisode+`"}`))
	newServiceHTTPHandler(0).ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || decodeRejectionBody(t, response) != "provider_authorization_changed" {
		t.Fatalf("changed provider authorization accepted: %d %s", response.Code, response.Body.String())
	}
	if searches.Load() != 1 || coreCalls.Load() != 2 {
		t.Fatalf("prepare did not perform discovery and recheck: searches=%d core=%d", searches.Load(), coreCalls.Load())
	}
}
