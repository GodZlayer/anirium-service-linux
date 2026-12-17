package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// A subprocess isolates the production playback globals. Core/provider are
// fixtures; media preparation and torrent transfer use production implementations.
func TestServiceEndToEndThirtySecondJointBuffer(t *testing.T) {
	t.Setenv("ANIRIUM_E2E_LONG_BUFFER", "1")
	t.Setenv("ANIRIUM_CONTINUOUS_BUFFER", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceDiscoversLatePeerInBackground(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceRejectsLateResultsAfterAddonRemoval(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	t.Setenv("ANIRIUM_TEST_REMOVE_BACKGROUND_ADDON", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceRejectsLateResultsAfterEpisodeSwitch(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	t.Setenv("ANIRIUM_TEST_SWITCH_BACKGROUND_EPISODE", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceAddsLateAudioWithoutReplacingExistingTrack(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	t.Setenv("ANIRIUM_TEST_LATE_AUDIO", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceRejectsLateIncompatibleAudio(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	t.Setenv("ANIRIUM_TEST_LATE_AUDIO", "1")
	t.Setenv("ANIRIUM_TEST_INCOMPATIBLE_AUDIO", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceRecoversAudioAfterProbeTimeout(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	t.Setenv("ANIRIUM_TEST_LATE_AUDIO", "1")
	t.Setenv("ANIRIUM_TEST_AUDIO_RETRY", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestPackagedServiceReopensVerifiedHistoryAndRejectsRemovedAddon(t *testing.T) {
	executable, err := filepath.Abs("anirium-service.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Skip("packaged service executable unavailable")
	}
	t.Setenv("ANIRIUM_PACKAGED_SERVICE", executable)
	t.Setenv("ANIRIUM_TEST_REAL_BACKGROUND", "1")
	t.Setenv("ANIRIUM_TEST_REOPEN_HISTORY", "1")
	TestServiceEndToEndAuthorizedPeerPlayback(t)
}

func TestServiceEndToEndAuthorizedPeerPlayback(t *testing.T) {
	if os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		defer cancel()
		command := mediaCommandContext(ctx, os.Args[0], "-test.run=^TestServiceEndToEndAuthorizedPeerPlayback$", "-test.timeout=120s", "-test.v")
		command.Env = append(os.Environ(), "ANIRIUM_E2E_CHILD=1")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated integration: %v\n%s", err, output)
		}
		t.Log(string(output))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	root := t.TempDir()
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=s=854x480:r=24", "-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000"}
	for _, lang := range []string{"por", "eng"} {
		path := filepath.Join(root, lang+".srt")
		if err := os.WriteFile(path, []byte("1\n00:00:00,000 --> 00:00:01,000\n"+lang+" early\n\n2\n00:00:05,000 --> 00:00:06,000\n"+lang+" late\n"), 0600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "-i", path)
	}
	input := filepath.Join(root, "Show - 03.mkv")
	longBuffer := os.Getenv("ANIRIUM_E2E_LONG_BUFFER") == "1"
	fixtureDuration := "8"
	if longBuffer {
		fixtureDuration = "64"
	}
	args = append(args, "-t", fixtureDuration, "-map", "0:v", "-map", "1:a", "-map", "2:s", "-map", "3:s", "-c:v", "libx264", "-threads:v", "2", "-c:a", "aac", "-c:s", "srt", "-metadata:s:a:0", "language=jpn", "-metadata:s:s:0", "language=por", "-metadata:s:s:1", "language=eng", input)
	if out, err := mediaCommandContext(ctx, mediaTool("ffmpeg"), args...).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(input); err != nil {
		t.Fatal(err)
	}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: encoded}
	makeClient := func(dir string, seed bool) *torrent.Client {
		cfg := torrent.NewDefaultClientConfig()
		cfg.DataDir = dir
		cfg.Seed = seed
		cfg.NoDHT = true
		cfg.DisableTrackers = true
		cfg.DisablePEX = true
		cfg.DisableUTP = true
		cfg.DisableIPv6 = true
		cfg.NoDefaultPortForwarding = true
		cfg.ListenPort = 0
		cfg.ListenHost = func(string) string { return "127.0.0.1" }
		cfg.DropMutuallyCompletePeers = false
		client, closeClient, err := newManagedTorrentClient(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(closeClient)
		return client
	}
	seed := makeClient(root, true)
	seeded, err := seed.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	seeded.VerifyData()
	select {
	case <-seeded.Complete().On():
	case <-ctx.Done():
		t.Fatal("seeder verification timeout")
	}
	leecher := makeClient(t.TempDir(), false)
	torrentClient = leecher
	t.Cleanup(stopPlaybackWorkers)
	magnet := "magnet:?xt=urn:btih:" + mi.HashInfoBytes().HexString()
	packagedExecutable := os.Getenv("ANIRIUM_PACKAGED_SERVICE")
	realBackground := os.Getenv("ANIRIUM_TEST_REAL_BACKGROUND") == "1"
	reopenHistory := os.Getenv("ANIRIUM_TEST_REOPEN_HISTORY") == "1"
	lateAudio := os.Getenv("ANIRIUM_TEST_LATE_AUDIO") == "1"
	incompatibleAudio := os.Getenv("ANIRIUM_TEST_INCOMPATIBLE_AUDIO") == "1"
	retryAudio := os.Getenv("ANIRIUM_TEST_AUDIO_RETRY") == "1"
	removeBackgroundAddon := os.Getenv("ANIRIUM_TEST_REMOVE_BACKGROUND_ADDON") == "1"
	switchBackgroundEpisode := os.Getenv("ANIRIUM_TEST_SWITCH_BACKGROUND_EPISODE") == "1"
	backgroundStarted := make(chan struct{})
	releaseBackground := make(chan struct{})
	backgroundReturned := make(chan struct{})
	var backgroundOnce atomic.Bool
	releaseLateAudio := make(chan struct{})
	var addonRemoved atomic.Bool
	var removalValidated atomic.Bool
	var peerGate chan struct{}
	if packagedExecutable != "" {
		proxy, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		peerGate = make(chan struct{})
		go func() {
			select {
			case <-peerGate:
			case <-ctx.Done():
				return
			}
			for {
				incoming, err := proxy.Accept()
				if err != nil {
					return
				}
				go func() {
					defer incoming.Close()
					outgoing, err := net.DialTimeout("tcp4", seed.ListenAddrs()[0].String(), 5*time.Second)
					if err != nil {
						return
					}
					defer outgoing.Close()
					stop := context.AfterFunc(ctx, func() { incoming.Close(); outgoing.Close() })
					defer stop()
					go func() { io.Copy(outgoing, incoming); outgoing.Close() }()
					io.Copy(incoming, outgoing)
				}()
			}
		}()
		if !realBackground || lateAudio || reopenHistory {
			magnet += "&x.pe=" + url.QueryEscape(proxy.Addr().String())
		}
	}
	lateMagnet := ""
	var lateSeed *torrent.Torrent
	if lateAudio {
		latePath := filepath.Join(root, "Show - 03 late.mkv")
		lateArgs := []string{"-hide_banner", "-loglevel", "error", "-i", input, "-map", "0", "-c", "copy", "-metadata:s:a:0", "language=por"}
		if incompatibleAudio {
			lateArgs = append(lateArgs, "-t", "2")
		}
		lateArgs = append(lateArgs, latePath)
		if out, err := mediaCommandContext(ctx, mediaTool("ffmpeg"), lateArgs...).CombinedOutput(); err != nil {
			t.Fatalf("late audio fixture: %v %s", err, out)
		}
		lateInfo := metainfo.Info{PieceLength: 16 << 10}
		if err := lateInfo.BuildFromFilePath(latePath); err != nil {
			t.Fatal(err)
		}
		lateBytes, err := bencode.Marshal(lateInfo)
		if err != nil {
			t.Fatal(err)
		}
		lateMeta := metainfo.MetaInfo{InfoBytes: lateBytes}
		lateSeed, err = seed.AddTorrent(&lateMeta)
		if err != nil {
			t.Fatal(err)
		}
		lateSeed.VerifyData()
		select {
		case <-lateSeed.Complete().On():
		case <-ctx.Done():
			t.Fatal("late seeder verification timed out")
		}
		if retryAudio {
			lateSeed.DisallowDataUpload()
		}
		lateMagnet = "magnet:?xt=urn:btih:" + lateMeta.HashInfoBytes().HexString() + "&x.pe=" + url.QueryEscape(seed.ListenAddrs()[0].String())
	}
	var searches atomic.Int32
	var nextEpisode atomic.Bool
	var providerOffline atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/manifest" {
			if realBackground {
				json.NewEncoder(w).Encode(ProviderManifest{ID: "fixture.provider", Capabilities: []string{"magnet.search"}, Endpoints: map[string]string{"search": "/search"}})
				return
			}
			json.NewEncoder(w).Encode(ProviderManifest{ID: "fixture.provider", Capabilities: []string{"magnet.search"}, Endpoints: map[string]string{"search": "/search"}, Search: MinimalProviderSearch{Parameter: "q", Response: "results", Fields: []string{"title", "link", "seeders", "leechers"}}})
			return
		}
		if r.URL.Path != "/search" || (!realBackground && (len(r.URL.Query()) != 1 || r.URL.Query().Get("q") == "")) {
			http.Error(w, "invalid minimal query", 400)
			return
		}
		searchNumber := searches.Add(1)
		if providerOffline.Load() {
			json.NewEncoder(w).Encode(map[string]any{"sources": []ProviderSearchResult{}})
			return
		}
		title := "Show - 03"
		if nextEpisode.Load() {
			title = "Show - 04"
			if switchBackgroundEpisode {
				json.NewEncoder(w).Encode(map[string]any{"sources": []ProviderSearchResult{}})
				return
			}
		}
		if realBackground {
			resultMagnet := magnet
			if searchNumber > 1 {
				if lateAudio {
					select {
					case <-releaseLateAudio:
					case <-ctx.Done():
						return
					}
					resultMagnet = lateMagnet
				} else {
					if (removeBackgroundAddon || switchBackgroundEpisode) && backgroundOnce.CompareAndSwap(false, true) {
						close(backgroundStarted)
						select {
						case <-releaseBackground:
						case <-ctx.Done():
							return
						}
						defer close(backgroundReturned)
					}
					resultMagnet += "&x.pe=" + url.QueryEscape(seed.ListenAddrs()[0].String())
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"sources": []ProviderSearchResult{{Title: title, Magnet: resultMagnet}}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"results": []MinimalProviderResult{{Title: title, Link: magnet}, {Title: title, Link: magnet}}})
	}))
	defer provider.Close()
	t.Setenv("ANIRIUM_PROVIDER_LOCAL_ORIGINS", provider.URL)
	var plus atomic.Bool
	var revoked atomic.Bool
	config, _ := json.Marshal(map[string]any{"id": "fixture.provider", "capabilities": []string{"provider.server"}, "manifestUrl": provider.URL + "/manifest"})
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if revoked.Load() {
			http.Error(w, "revoked session", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("X-Anirium-Device") != "fixture-device" {
			http.Error(w, "unauthorized", 401)
			return
		}
		if r.URL.Path == "/api/service/playback/context" {
			var payload struct {
				WorkID    string `json:"workId"`
				EpisodeID string `json:"episodeId"`
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.WorkID != fixtureCatalogWork || (payload.EpisodeID != fixtureCatalogEpisode && payload.EpisodeID != fixtureCatalogSeason) {
				http.Error(w, "invalid identity", http.StatusNotFound)
				return
			}
			episode := 3
			if payload.EpisodeID == fixtureCatalogSeason {
				episode = 4
			}
			json.NewEncoder(w).Encode(corePlaybackContext{Schema: 1, WorkID: fixtureCatalogWork, EpisodeID: payload.EpisodeID, AccountID: "fixture-account", PlayerSessionID: "fixture-player", Title: "Show", Episode: episode, Season: 1, Format: "TV", EpisodeCount: 12})
			return
		}
		if r.URL.Path != "/api/service/session/validate" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		level := 1
		if plus.Load() {
			level = 2
		}
		auth := serviceAuthorization{Status: "authorized", Level: level, AccountID: "fixture-account", PlayerSessionID: "fixture-player", AuthorizedAddonIDs: []string{"fixture.provider"}, InstalledAddons: []accountAddon{{ID: "fixture.provider", Config: config}}}
		if addonRemoved.Load() {
			auth.AuthorizedAddonIDs, auth.InstalledAddons = nil, nil
			removalValidated.Store(true)
		}
		json.NewEncoder(w).Encode(auth)
	}))
	defer core.Close()
	t.Setenv("ANIRIUM_CORE_URL", core.URL)
	server := httptest.NewServer(newServiceHTTPHandler(0))
	defer server.Close()
	serviceURL := server.URL
	storageBase := ""
	isolatedCache := ""
	if packagedExecutable != "" {
		storageBase = t.TempDir()
		isolatedCache = filepath.Join(storageBase, "local-app-data")
		if err := os.MkdirAll(isolatedCache, 0700); err != nil {
			t.Fatal(err)
		}
		command := mediaCommandContext(ctx, packagedExecutable, "--headless", "--port=0", "--data-dir="+filepath.Join(storageBase, "packaged-torrent-data"), "--no-peer-discovery")
		command.Env = append(os.Environ(), "LOCALAPPDATA="+isolatedCache)
		if realBackground {
			filtered := command.Env[:0]
			for _, entry := range command.Env {
				if !strings.HasPrefix(strings.ToUpper(entry), "ANIRIUM_E2E_CHILD=") {
					filtered = append(filtered, entry)
				}
			}
			command.Env = filtered
		}
		stdout, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		command.Stderr = os.Stderr
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { command.Process.Kill(); command.Wait() }()
		started := make(chan int, 1)
		go func() {
			var status struct{ Port int }
			if json.NewDecoder(stdout).Decode(&status) == nil {
				started <- status.Port
			} else {
				started <- 0
			}
		}()
		select {
		case port := <-started:
			if port == 0 {
				t.Fatal("packaged Service did not initialize")
			}
			serviceURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		case <-ctx.Done():
			t.Fatal("packaged Service startup timeout")
		}
	}
	request := func(method, path, body string) *http.Response {
		req, err := http.NewRequestWithContext(ctx, method, serviceURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer fixture-token")
		req.Header.Set("X-Anirium-Device", "fixture-device")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	payload := `{"workId":"` + fixtureCatalogWork + `","episodeId":"` + fixtureCatalogEpisode + `","token":"fixture-token","deviceId":"fixture-device"}`
	rejected := request("POST", "/playback/prepare", payload)
	var rejection struct {
		Status string
		Reason string
	}
	json.NewDecoder(rejected.Body).Decode(&rejection)
	rejected.Body.Close()
	if rejected.StatusCode != http.StatusForbidden || rejection.Reason != "plus_required" || searches.Load() != 0 {
		t.Fatal("non-Plus account started provider lookup")
	}
	plus.Store(true)
	prepared := request("POST", "/playback/prepare", payload)
	var result struct {
		Status         string
		Sources        int
		PlaybackTicket string
	}
	if err := json.NewDecoder(prepared.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	prepared.Body.Close()
	if prepared.StatusCode != 200 || result.Status != "preparing" || result.Sources != 1 || result.PlaybackTicket == "" {
		t.Fatalf("prepare: %d %+v", prepared.StatusCode, result)
	}
	if reopenHistory {
		if _, err := os.Stat(filepath.Join(isolatedCache, "Anirium", "logs", "service.log")); err != nil {
			t.Fatalf("packaged service did not use its isolated log store: %v", err)
		}
	}
	if switchBackgroundEpisode {
		select {
		case <-backgroundStarted:
		case <-ctx.Done():
			t.Fatal("background provider search never started")
		}
		nextEpisode.Store(true)
		second := request(http.MethodPost, "/playback/prepare", `{"workId":"`+fixtureCatalogWork+`","episodeId":"`+fixtureCatalogSeason+`","token":"fixture-token","deviceId":"fixture-device"}`)
		var nextResult struct{ Status string }
		decodeErr := json.NewDecoder(second.Body).Decode(&nextResult)
		second.Body.Close()
		if decodeErr != nil || second.StatusCode != http.StatusOK || nextResult.Status != "no-sources" {
			t.Fatalf("empty new episode preparation: status=%d result=%+v err=%v", second.StatusCode, nextResult, decodeErr)
		}
		if peerGate != nil {
			close(peerGate)
		}
		close(releaseBackground)
		select {
		case <-backgroundReturned:
		case <-ctx.Done():
			t.Fatal("delayed provider response did not return")
		}
		oldMedia := request(http.MethodGet, "/subtitles?trackId=old&start=0&playbackTicket="+result.PlaybackTicket, "")
		oldMedia.Body.Close()
		if oldMedia.StatusCode != http.StatusUnauthorized {
			t.Fatalf("old episode grant survived empty episode switch: status=%d", oldMedia.StatusCode)
		}
		select {
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("session ended before delayed response could be checked")
		}
		stats := seed.ConnStats()
		if stats.BytesWrittenData.Int64() != 0 {
			t.Fatal("late source from the previous episode transferred data")
		}
		return
	}
	if removeBackgroundAddon {
		select {
		case <-backgroundStarted:
		case <-ctx.Done():
			t.Fatal("background provider search never started")
		}
		addonRemoved.Store(true)
		close(releaseBackground)
		for !removalValidated.Load() {
			select {
			case <-ctx.Done():
				t.Fatal("background authorization was not rechecked")
			case <-time.After(25 * time.Millisecond):
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("session ended before checking rejected source")
		case <-time.After(500 * time.Millisecond):
		}
		stats := seed.ConnStats()
		if stats.BytesWrittenData.Int64() != 0 {
			t.Fatal("removed addon's peer was used")
		}
		response := request("GET", "/manifest", "")
		var manifest MixManifest
		json.NewDecoder(response.Body).Decode(&manifest)
		response.Body.Close()
		for _, variant := range manifest.Variants {
			if variant.Status == "ready" {
				t.Fatal("removed addon's source started playback")
			}
		}
		return
	}
	// Initially no peer is available: the manifest must not invent ready media.
	pending := request("GET", "/manifest", "")
	var initial MixManifest
	json.NewDecoder(pending.Body).Decode(&initial)
	pending.Body.Close()
	for _, variant := range initial.Variants {
		if variant.Status == "ready" {
			t.Fatal("ready media before peer availability")
		}
	}
	beforeTransfer := leecher.ConnStats()
	if beforeTransfer.BytesReadData.Int64() != 0 {
		t.Fatal("unexpected transfer before local peer introduced")
	}
	if peerGate != nil {
		close(peerGate)
	} else {
		peerMagnet := magnet + "&x.pe=" + url.QueryEscape(seed.ListenAddrs()[0].String())
		if _, err := leecher.AddMagnet(peerMagnet); err != nil {
			t.Fatal(err)
		}
	}
	var manifest MixManifest
	sessionStarted := false
	for {
		response := request("GET", "/manifest", "")
		err := json.NewDecoder(response.Body).Decode(&manifest)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if manifest.ContinuousBuffer && !sessionStarted && len(manifest.Qualities) > 0 && len(manifest.AudioChoices) > 0 {
			for _, variant := range manifest.Variants {
				if variant.Status == "ready" {
					t.Fatal("session encoded video before a playback choice")
				}
			}
			for _, track := range manifest.AudioTracks {
				if track.Status == "ready" {
					t.Fatal("session encoded audio before a playback choice")
				}
			}
			command, _ := json.Marshal(playbackSessionCommand{Action: "seek", Quality: manifest.Qualities[0], Audio: manifest.AudioChoices[0], Playing: true})
			response := request("POST", "/playback/session?playbackTicket="+url.QueryEscape(result.PlaybackTicket), string(command))
			response.Body.Close()
			if response.StatusCode != http.StatusAccepted {
				t.Fatalf("initial session command: %d", response.StatusCode)
			}
			sessionStarted = true
		}
		if len(manifest.Variants) > 0 && manifest.Variants[0].Status == "ready" && len(manifest.AudioTracks) == 1 && manifest.AudioTracks[0].Status == "ready" && ((!realBackground && len(manifest.SubtitleTracks) == 2) || (realBackground && len(manifest.SubtitleTracks) >= 2)) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("media never ready: %+v", manifest)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if len(manifest.Audios) != 1 || manifest.Audios[0] != "jpn" || len(manifest.Qualities) != 1 || manifest.Qualities[0] != "480p" {
		t.Fatalf("inventory: %+v", manifest)
	}
	if realBackground {
		if lateAudio {
			originalID := manifest.AudioTracks[0].ID
			close(releaseLateAudio)
			if retryAudio {
				for len(lateSeed.PeerConns()) == 0 {
					select {
					case <-ctx.Done():
						t.Fatal("late source was not contacted")
					case <-time.After(100 * time.Millisecond):
					}
				}
				select {
				case <-time.After(20 * time.Second):
				case <-ctx.Done():
					t.Fatal("session ended while simulating the probe timeout")
				}
				stats := lateSeed.Stats()
				if stats.BytesWrittenData.Int64() != 0 {
					t.Fatal("late seeder uploaded while unavailable")
				}
				lateSeed.AllowDataUpload()
			}
			for {
				response := request("GET", "/manifest", "")
				var updated MixManifest
				json.NewDecoder(response.Body).Decode(&updated)
				response.Body.Close()
				if incompatibleAudio && !updated.InventoryScanning {
					lateStats := lateSeed.Stats()
					if lateStats.BytesWrittenData.Int64() == 0 {
						t.Fatal("incompatible source was not transferred and inspected")
					}
					if containsString(updated.AudioChoices, "por") || len(updated.AudioTracks) == 0 || updated.AudioTracks[0].ID != originalID {
						t.Fatalf("incompatible audio affected active playback: %+v", updated.AudioChoices)
					}
					return
				}
				if !incompatibleAudio && len(updated.AudioChoices) >= 2 && containsString(updated.AudioChoices, "por") {
					if len(updated.AudioTracks) == 0 || updated.AudioTracks[0].ID != originalID || updated.AudioChoices[0] != "jpn" {
						t.Fatalf("original audio changed after late discovery: %+v", updated.AudioChoices)
					}
					return
				}
				select {
				case <-ctx.Done():
					t.Fatalf("late audio never appeared: %+v", updated)
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		seedStats := seed.ConnStats()
		if searches.Load() < 2 || seedStats.BytesWrittenData.Int64() == 0 {
			t.Fatalf("late provider search or peer transfer was not observed: searches=%d", searches.Load())
		}
		return
	}
	if longBuffer && !manifest.ContinuousBuffer {
		t.Fatal("continuous buffer capability missing")
	}
	ticket := url.QueryEscape(result.PlaybackTicket)
	for _, track := range manifest.SubtitleTracks {
		for {
			response := request("GET", "/subtitles?trackId="+url.QueryEscape(track.ID)+"&start=4&playbackTicket="+ticket, "")
			data, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err == nil && response.StatusCode == http.StatusAccepted {
				select {
				case <-ctx.Done():
					t.Fatal("subtitle preparation did not finish within session deadline")
				case <-time.After(100 * time.Millisecond):
					continue
				}
			}
			if err != nil || response.StatusCode != 200 || !strings.Contains(string(data), "00:01.000 --> 00:02.000\n"+track.Language+" late") || strings.Contains(string(data), "early") {
				t.Fatalf("subtitle: %d %s %v", response.StatusCode, data, err)
			}
			break
		}
	}
	playlist := serviceURL + manifest.Variants[0].PlaylistURL + "?playbackTicket=" + ticket
	for _, stream := range []string{"0:v:0", "0:a:0"} {
		if out, err := mediaCommandContext(ctx, mediaTool("ffmpeg"), "-hide_banner", "-loglevel", "error", "-i", playlist, "-map", stream, "-t", "1", "-f", "null", "-").CombinedOutput(); err != nil {
			t.Fatalf("decode %s: %v %s", stream, err, out)
		}
	}
	seekPath := "/playback/window?quality=480p&position=4&playbackTicket=" + ticket
	seekResponse := request("POST", seekPath, "")
	seekResponse.Body.Close()
	if seekResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("seek: %d", seekResponse.StatusCode)
	}
	var window playbackWindow
	for {
		response := request("GET", seekPath, "")
		err := json.NewDecoder(response.Body).Decode(&window)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if window.Status == "ready" && window.PlaylistURL != "" && len(window.AudioTracks) == 1 && window.AudioTracks[0].Status == "ready" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("seek not ready: %+v", window)
		case <-time.After(100 * time.Millisecond):
		}
	}
	minimumWindowDuration := 4.0
	maximumWindowDuration := 4.0
	if longBuffer {
		// A seek into the initial cached 24-second window can reuse its
		// remaining 20 seconds; continuous playback must then extend it.
		minimumWindowDuration = 20
		maximumWindowDuration = 24
	}
	if window.Start != 4 || window.DeliveredDuration < minimumWindowDuration-0.1 || window.DeliveredDuration > maximumWindowDuration+0.2 {
		t.Fatalf("wrong seek timeline: %+v", window)
	}
	if manifest.SubtitleBundleVersion != 1 {
		t.Fatal("subtitle bundle capability missing")
	}
	bundleResponse := request("GET", "/playback/subtitles?playbackTicket="+ticket, "")
	var bundle subtitleBundleSnapshot
	decodeBundleErr := json.NewDecoder(bundleResponse.Body).Decode(&bundle)
	bundleResponse.Body.Close()
	if decodeBundleErr != nil || bundleResponse.StatusCode != 200 || bundle.Version != 1 || bundle.Source != window.SubtitleSource || len(bundle.Tracks) != 2 {
		t.Fatalf("joint subtitle gate did not publish the window with its tracks: %+v %v", bundle, decodeBundleErr)
	}
	for _, track := range bundle.Tracks {
		if track.Status != "ready" || len(track.Parts) == 0 || track.Parts[0].Start != 0 {
			t.Fatalf("text batch not ready on first window: %+v", track)
		}
	}
	for _, stream := range []string{"0:v:0", "0:a:0"} {
		windowPlaylist := serviceURL + window.PlaylistURL + "?playbackTicket=" + ticket
		if out, err := mediaCommandContext(ctx, mediaTool("ffmpeg"), "-hide_banner", "-loglevel", "error", "-i", windowPlaylist, "-map", stream, "-t", "1", "-f", "null", "-").CombinedOutput(); err != nil {
			t.Fatalf("seek decode %s: %v %s", stream, err, out)
		}
	}
	bufferPath := "/playback/buffer?position=4&audio=jpn&subtitle=" + url.QueryEscape(manifest.SubtitleTracks[0].ID) + "&playbackTicket=" + ticket
	var reserve preparedPlaybackBuffer
	for {
		// Read-only observation: preparation must advance without Player POSTs.
		bufferResponse := request(http.MethodGet, bufferPath, "")
		bufferErr := json.NewDecoder(bufferResponse.Body).Decode(&reserve)
		bufferResponse.Body.Close()
		if bufferErr != nil || bufferResponse.StatusCode != 200 {
			t.Fatalf("buffer response: status%d err%v", bufferResponse.StatusCode, bufferErr)
		}
		if reserve.Verdict.Ready && (!longBuffer || reserve.Verdict.CommonAhead >= 59.9) {
			break
		}
		if !longBuffer {
			t.Fatalf("episode-tail buffer not ready: %+v", reserve)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("30s buffer never ready: %+v", reserve)
		case <-time.After(100 * time.Millisecond):
		}
	}
	expectedTarget := 4.0
	if longBuffer {
		expectedTarget = 30
	}
	if reserve.Verdict.TargetSeconds < expectedTarget-0.1 || reserve.Verdict.TargetSeconds > expectedTarget+0.2 || !reserve.Coverage.AudioRequired || !reserve.Coverage.SubtitleRequired || reserve.Coverage.SubtitleAhead < expectedTarget || reserve.Coverage.VideoAhead < expectedTarget || reserve.Coverage.AudioAhead < expectedTarget {
		t.Fatalf("joint prepared buffer: %+v", reserve)
	}
	continuousURL := serviceURL + reserve.PlaylistURL + "?playbackTicket=" + ticket
	if longBuffer {
		command, _ := json.Marshal(playbackSessionCommand{Action: "progress", Timeline: strings.Replace(reserve.PlaylistURL, "continuous-master.m3u8", "master.m3u8", 1), Position: 4, Audio: "jpn", Subtitle: manifest.SubtitleTracks[0].ID, Playing: true})
		response := request(http.MethodPost, "/playback/session?playbackTicket="+ticket, string(command))
		var observed struct {
			Session     playbackSessionState   `json:"session"`
			BufferState preparedPlaybackBuffer `json:"bufferState"`
		}
		err := json.NewDecoder(response.Body).Decode(&observed)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusAccepted || observed.Session.Position != 4 || !observed.Session.Playing || !observed.BufferState.Verdict.Ready || observed.BufferState.Verdict.CommonAhead < 59.9 {
			t.Fatalf("unified session progress did not preserve complete media: status%d err%v", response.StatusCode, err)
		}
	}
	t.Logf("prepared reserve: target=%.3f common=%.3f video=%.3f audio=%.3f subtitle=%.3f", reserve.Verdict.TargetSeconds, reserve.Verdict.CommonAhead, reserve.Coverage.VideoAhead, reserve.Coverage.AudioAhead, reserve.Coverage.SubtitleAhead)
	decodeDuration := "1"
	if longBuffer {
		decodeDuration = "60"
	}
	for _, stream := range []string{"0:v:0", "0:a:0"} {
		if out, err := mediaCommandContext(ctx, mediaTool("ffmpeg"), "-hide_banner", "-loglevel", "error", "-live_start_index", "0", "-i", continuousURL, "-map", stream, "-t", decodeDuration, "-f", "null", "-").CombinedOutput(); err != nil {
			t.Fatalf("continuous decode%s: %v %s", stream, err, out)
		}
	}
	afterTransfer := leecher.ConnStats()
	seedTransfer := seed.ConnStats()
	if (packagedExecutable == "" && afterTransfer.BytesReadData.Int64() == 0) || (packagedExecutable != "" && seedTransfer.BytesWrittenData.Int64() == 0) {
		t.Fatal("no real torrent data transferred")
	}
	if reopenHistory {
		for {
			var entries []episodeIndexEntry
			raw, err := os.ReadFile(filepath.Join(storageBase, "episodes", "index.json"))
			if err == nil && json.Unmarshal(raw, &entries) == nil {
				ready := false
				for _, entry := range entries {
					if entry.EpisodeID == fixtureCatalogEpisode && len(entry.PreferredMagnets) > 0 {
						ready = true
					}
				}
				if ready {
					break
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal("played episode was not recorded in history")
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	// Switching episodes must keep the service available while old media retires.
	nextEpisode.Store(true)
	secondPayload := `{"workId":"` + fixtureCatalogWork + `","episodeId":"` + fixtureCatalogSeason + `","token":"fixture-token","deviceId":"fixture-device"}`
	second := request("POST", "/playback/prepare", secondPayload)
	var nextResult struct {
		Status         string
		PlaybackTicket string
	}
	decodeSecondErr := json.NewDecoder(second.Body).Decode(&nextResult)
	second.Body.Close()
	if decodeSecondErr != nil || second.StatusCode != http.StatusOK || nextResult.Status != "preparing" || nextResult.PlaybackTicket == "" {
		t.Fatalf("second episode prepare: status=%d result=%+v err=%v", second.StatusCode, nextResult, decodeSecondErr)
	}
	health := request("GET", "/health", "")
	health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("service unavailable after switching episode: %d", health.StatusCode)
	}
	for _, path := range []string{
		window.PlaylistURL + "?playbackTicket=" + ticket,
		"/subtitles?trackId=" + url.QueryEscape(manifest.SubtitleTracks[0].ID) + "&start=4&playbackTicket=" + ticket,
	} {
		response := request(http.MethodGet, path, "")
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusUnauthorized || strings.Contains(string(body), "#EXTM3U") || strings.Contains(string(body), "WEBVTT") {
			t.Fatalf("previous episode media survived the switch at %s: status=%d err=%v", strings.Split(path, "?")[0], response.StatusCode, err)
		}
	}
	if reopenHistory {
		nextEpisode.Store(false)
		providerOffline.Store(true)
		response := request(http.MethodPost, "/playback/prepare", payload)
		var reopened struct {
			Status  string
			Sources int
		}
		err := json.NewDecoder(response.Body).Decode(&reopened)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || reopened.Status != "preparing" || reopened.Sources < 1 {
			t.Fatalf("verified history was not reused while provider was offline: status=%d response=%+v err=%v", response.StatusCode, reopened, err)
		}
		addonRemoved.Store(true)
		response = request(http.MethodPost, "/playback/prepare", payload)
		var afterRemoval struct {
			Status  string
			Sources int
		}
		err = json.NewDecoder(response.Body).Decode(&afterRemoval)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || afterRemoval.Status != "no-sources" || afterRemoval.Sources != 0 {
			t.Fatalf("removed addon's cached source was reused: status=%d response=%+v err=%v", response.StatusCode, afterRemoval, err)
		}
	}
	// Previously prepared media and cached subtitles must not outlive Core authorization.
	revoked.Store(true)
	searchesBeforeRevocation := searches.Load()
	for _, path := range []string{
		"/manifest",
		manifest.Variants[0].PlaylistURL + "?playbackTicket=" + ticket,
		window.PlaylistURL + "?playbackTicket=" + ticket,
		seekPath,
		bufferPath,
		reserve.PlaylistURL + "?playbackTicket=" + ticket,
		"/subtitles?trackId=" + url.QueryEscape(manifest.SubtitleTracks[0].ID) + "&start=4&playbackTicket=" + ticket,
	} {
		response := request(http.MethodGet, path, "")
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusUnauthorized || strings.Contains(string(data), "#EXTM3U") || strings.Contains(string(data), "WEBVTT") {
			t.Fatalf("revoked playback exposed media at %s: status=%d err=%v", strings.Split(path, "?")[0], response.StatusCode, err)
		}
	}
	if searches.Load() != searchesBeforeRevocation {
		t.Fatal("revoked requests started provider lookup")
	}
	fmt.Println("authorized prepare -> minimal provider -> unavailable/available peer -> HLS video/audio + por/eng subtitle windows + seek -> revoked cached media rejected: PASS")
}
