package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRSSRankingDoesNotFavorSpecificReleaseGroups(t *testing.T) {
	first := rssTitleVarietyBonus("[Group One] Example - 03 (Multi-Audio, Multi-Subs)")
	second := rssTitleVarietyBonus("[Varyg] Example - 03 (Multi-Audio, Multi-Subs)")
	if first != second {
		t.Fatalf("equivalent audio/subtitle hints scored differently by release group: %d vs %d", first, second)
	}
}

func TestPreferredMagnetsAreLimitedToCurrentCandidates(t *testing.T) {
	first := "magnet:?xt=urn:btih:1111111111111111111111111111111111111111"
	second := "magnet:?xt=urn:btih:2222222222222222222222222222222222222222"
	withTracker := second + "&tr=https%3A%2F%2Ftracker.example"

	got := preferredMagnetsFromCandidates([]string{first, second}, []string{withTracker})

	if !reflect.DeepEqual(got, []string{second}) {
		t.Fatalf("preferred sources outside the current inventory: %v", got)
	}
}

func TestMergeMagnetProvenanceRetainsAllContributingAddons(t *testing.T) {
	existing := magnetProvenance{AddonIDs: []string{"first"}, Titles: []string{"Title A"}, MaxSeeders: 12}
	incoming := magnetProvenance{AddonIDs: []string{"first", "second"}, Titles: []string{"Title B"}, MaxSeeders: 40}

	got := mergeMagnetProvenance(existing, incoming)

	if !reflect.DeepEqual(got.AddonIDs, []string{"first", "second"}) || !reflect.DeepEqual(got.Titles, []string{"Title A", "Title B"}) || got.MaxSeeders != 40 {
		t.Fatalf("lost provider provenance: %+v", got)
	}
}

func TestProviderSearchTiersPrioritizeRSSFeedsOverAddons(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{
		{ID: "addon-first", ManifestURL: "https://torrentio.example/manifest.json", Enabled: true, TimeoutMS: 5000},
		{ID: "rss-second", ManifestURL: "https://nyaa.si/?page=rss&q={query}", Enabled: true, TimeoutMS: 5000},
	}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()

	got := parallelProviderSearchWithGrace(
		PlaybackPrepareRequest{AuthorizedAddonIDs: []string{"addon-first", "rss-second"}},
		nil,
		120*time.Millisecond,
		func(_ PlaybackPrepareRequest, _ context.Context, servers []ProviderServer) []string {
			if servers[0].ID == "rss-second" {
				// Simulate RSS taking slightly longer than the graceDelay while addon returns immediately.
				time.Sleep(180 * time.Millisecond)
				return []string{"rss-multi-result"}
			}
			return []string{"addon-junk-result"}
		},
	)
	want := []string{"rss-multi-result", "addon-junk-result"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tier order or grace protection broken: got=%v want=%v", got, want)
	}
}

func TestPooledMagnetsBackfillDNAndStremioAudioHintDoesNotMisclassifyDual(t *testing.T) {
	hash := strings.Repeat("6d", 20)
	results := []ProviderSearchResult{
		{Magnet: "magnet:?xt=urn:btih:" + hash + "&so=0"},
		{Magnet: "magnet:?xt=urn:btih:" + hash + "&dn=" + url.QueryEscape("[ToonsHub] Overgeared S01E02 1080p CR WEB-DL MULTi.mkv")},
	}
	magnets := pooledMagnets(results)
	if len(magnets) != 1 {
		t.Fatalf("expected 1 merged magnet, got %d", len(magnets))
	}
	uri, err := url.Parse(magnets[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(uri.Query().Get("dn"), "ToonsHub") {
		t.Fatalf("expected backfilled dn from RSS, got %q", uri.Query().Get("dn"))
	}

	if hint := inferStremioAudioHint("Torrentio 1080p", "[Judas] Overgeared - S01E02 [Dual-Audio][Multi-Subs]\n👤 410 💾 377 MB 💬 🇵🇹"); hint != "dual" {
		t.Fatalf("Dual-Audio with subtitle flag misclassified as %q, want dual", hint)
	}
	if hint := inferStremioAudioHint("Torrentio 1080p", "Overgeared.S01E02.1080p.CR.WEB-DL.MULTi.AAC2.0.H.264.MSubs-ToonsHub.mkv"); hint != "multi" {
		t.Fatalf("ToonsHub MULTi classified as %q, want multi", hint)
	}
	if hint := inferStremioAudioHint("Torrentio 1080p", "Overgeared S01E02 MULTi AD 1080p Tsundere-Raws (VF, FRENCH, VOSTFR)"); hint == "multi" || hint == "por" {
		t.Fatalf("French-only MULTi misclassified as %q", hint)
	}
}

func TestRSSAndDiscoveryPrioritizeGlobalMultiOverDualAndFrenchMulti(t *testing.T) {
	toonsMulti := "[ToonsHub] Overgeared S01E02 1080p CR WEB-DL MULTi AAC2.0 H.264 (Multi-Audio, Multi-Subs)"
	varygMulti := "Overgeared S01E02 1080p CR WEB-DL MULTi AAC2.0 H.264-VARYG (Multi-Audio, Multi-Subs)"
	judasDual := "[Judas] Tempal: Item no Chikara (Overgeared) - S01E02 [1080p][HEVC][Dual-Audio][Multi-Subs]"
	frenchMulti := "Overgeared S01E02 MULTi AD 1080p CR WEB-DL Tsundere-Raws (VF, FRENCH, SUBFRENCH, VOSTFR)"
	subsPlease := "[SubsPlease] Tempal - Item no Chikara - 02 (1080p) [38DA9158].mkv"

	if rssTitleVarietyBonus(toonsMulti)+154 <= rssTitleVarietyBonus(judasDual)+410 {
		t.Fatalf("ToonsHub MULTi should outrank Judas Dual-Audio")
	}
	if rssTitleVarietyBonus(varygMulti)+38 <= rssTitleVarietyBonus(subsPlease)+338 {
		t.Fatalf("VARYG MULTi should outrank SubsPlease")
	}
	if rssTitleVarietyBonus(frenchMulti) >= rssTitleVarietyBonus(judasDual) {
		t.Fatalf("French-only MULTi should not outrank global Dual-Audio/MULTi")
	}

	var magnets []string
	for i := 0; i < 15; i++ {
		h := strings.Repeat("a", 38) + string([]byte{'0' + byte(i/10), '0' + byte(i%10)})
		magnets = append(magnets, "magnet:?xt=urn:btih:"+h+"&dn="+url.QueryEscape(judasDual))
	}
	multiHash := strings.Repeat("b", 40)
	multiMag := "magnet:?xt=urn:btih:" + multiHash + "&dn=" + url.QueryEscape(toonsMulti)
	magnets = append(magnets, multiMag)

	priority := selectPriorityMagnets(magnets, 12)
	if !containsString(priority, multiMag) {
		t.Fatalf("expected ToonsHub MULTi inside priorityMagnets[:12], got %v", priority)
	}
}

func TestDiscoveryHistoryUsesAllAvailablePreferredSourcesWithoutRestoringStaleSelection(t *testing.T) {
	var candidates []string
	for _, digit := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		candidates = append(candidates, "magnet:?xt=urn:btih:"+strings.Repeat(digit, 40)+"&so=2")
	}
	preferred := append([]string(nil), candidates[1:]...)
	preferred[0] = strings.Replace(preferred[0], "so=2", "so=1", 1)
	preferred = append(preferred, "magnet:?xt=urn:btih:"+strings.Repeat("8", 40))
	ordered := orderDiscoveryByHistory(candidates, preferred)
	if len(ordered) != len(candidates) {
		t.Fatalf("history lost or invented candidates: %v", ordered)
	}
	for i := range preferred[:6] {
		if ordered[i] != candidates[i+1] {
			t.Fatalf("history order or current selection lost: %v", ordered)
		}
	}
	if ordered[len(ordered)-1] != candidates[0] {
		t.Fatalf("unpreferred candidate lost: %v", ordered)
	}
}

func TestNormalizeBenchmarkKeyRejects40CharFilenames(t *testing.T) {
	filename40 := "Overgeared.S01E02.XviD-AFG[EZTVx.to].avi"
	if len(filename40) != 40 {
		t.Fatalf("fixture must be 40 chars, got %d", len(filename40))
	}
	if got := normalizeBenchmarkKey(filename40); got != "" {
		t.Fatalf("40-char filename accepted as infoHash: %q", got)
	}
	validHash := "6DEC663D1FA83D8DED1C83694D085EE7B3FC6FCD"
	if got := normalizeBenchmarkKey(validHash); got != strings.ToLower(validHash) {
		t.Fatalf("valid hex infoHash rejected: %q", got)
	}
}

func TestDynamicSiteLanguagesSubtitleGenerationAndBaseSelection(t *testing.T) {
	swarmMu.Lock()
	oldLangs := currentSiteLanguages
	currentSiteLanguages = []SiteLanguageSpec{
		{Code: "pt-BR", Label: "PT-BR", TranslatedTitle: "Português (Traduzida)"},
		{Code: "ro-RO", Label: "RO-RO", TranslatedTitle: "Română (Auto)"},
		{Code: "sv-SE", Label: "SV-SE", TranslatedTitle: "Svenska (Auto)"},
	}
	swarmMu.Unlock()
	defer func() {
		swarmMu.Lock()
		currentSiteLanguages = oldLangs
		swarmMu.Unlock()
	}()

	tracks := []SubtitleTrack{
		{ID: "sub-forced", Language: "por", Title: "Portuguese (Forced / Signs & Songs)", Ready: true},
		{ID: "sub-eng-full", Language: "eng", Title: "English (Full)", Ready: true, Primary: true},
	}

	swarmMu.Lock()
	out := appendSiteTranslatedSubtitlesLocked(tracks)
	swarmMu.Unlock()

	found := map[string]SubtitleTrack{}
	for _, tr := range out {
		if strings.HasPrefix(tr.ID, "translated-") {
			found[tr.Language] = tr
		}
	}
	for _, wantLang := range []string{"por", "ron", "swe"} {
		tr, ok := found[wantLang]
		if !ok {
			t.Fatalf("missing dynamic translated track for %q in %+v", wantLang, out)
		}
		if !strings.HasSuffix(tr.ID, ":sub-eng-full") {
			t.Fatalf("expected full English base track, got %q (must skip Forced track)", tr.ID)
		}
	}
}

func TestTranslateBatchWithMicrosoftEdgeAndTagMasking(t *testing.T) {
	var authCalls atomic.Int32
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := authCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		if n == 1 {
			_, _ = w.Write([]byte("tok1"))
		} else {
			_, _ = w.Write([]byte("tok2"))
		}
	}))
	defer authSrv.Close()

	var trCalls atomic.Int32
	trSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := trCalls.Add(1)
		if n == 1 {
			// Force one 401 to verify automatic JWT refresh retry.
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok2" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var reqItems []struct {
			Text string `json:"Text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqItems); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		resp := make([]map[string]any, len(reqItems))
		for i, item := range reqItems {
			resp[i] = map[string]any{
				"translations": []map[string]string{{"text": "PT:" + item.Text}},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer trSrv.Close()

	subTranslateMSEdgeTokenMu.Lock()
	subTranslateMSEdgeToken = ""
	subTranslateMSEdgeTokenExp = time.Time{}
	subTranslateMSEdgeTokenMu.Unlock()

	prevPool := subTranslateTestPool
	prevClient := subTranslateClient
	subTranslateClient = trSrv.Client()
	subTranslateTestPool = []*subtitleTranslatorProvider{
		{Name: "microsoft-edge-test", Kind: "microsoft_edge", Tier: 1, Endpoint: trSrv.URL, AuthEndpoint: authSrv.URL},
	}
	subTranslateMu.Lock()
	subTranslateMem = map[string]string{}
	subTranslateCueMem = map[string]string{}
	subTranslateMu.Unlock()
	defer func() {
		subTranslateTestPool = prevPool
		subTranslateClient = prevClient
	}()

	vtt := "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n{\\an8}{\\c&HFFFFFF&}<i>Hello hero</i>\n\n00:00:04.000 --> 00:00:06.000\nReady to fight"
	got, _, err := translateWebVTT(context.Background(), vtt, "pt-BR")
	if err != nil {
		t.Fatalf("Microsoft Edge translation failed: %v", err)
	}
	if !strings.Contains(got, "{\\an8}<i>PT:Hello hero</i>") {
		t.Fatalf("expected leading {\\an8} and <i> preserved without {\\c...}, got:\n%s", got)
	}
	if !strings.Contains(got, "PT:Ready to fight") {
		t.Fatalf("expected second cue translated, got:\n%s", got)
	}
	if authCalls.Load() != 2 || trCalls.Load() != 2 {
		t.Fatalf("expected 1 retry after 401, got auth=%d tr=%d", authCalls.Load(), trCalls.Load())
	}
}
