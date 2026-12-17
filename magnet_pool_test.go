package main

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/anacrolix/torrent"
)

func TestDuplicateMagnetsPreserveAllUniqueTrackers(t *testing.T) {
	hash := strings.Repeat("ab", 20)
	results := []ProviderSearchResult{
		{InfoHash: "untrusted", Magnet: "magnet:?xt=urn:btih:" + hash + "&tr=" + url.QueryEscape("udp://tracker-one.invalid:80/announce")},
		{InfoHash: "different-claim", Magnet: "magnet:?xt=urn:btih:" + strings.ToUpper(hash) + "&tr=" + url.QueryEscape("udp://tracker-one.invalid:80/announce") + "&tr=" + url.QueryEscape("https://tracker-two.invalid/announce")},
		{Magnet: "not-a-magnet"},
	}
	magnets := pooledMagnets(results)
	if len(magnets) != 1 {
		t.Fatalf("pool: %v", magnets)
	}
	uri, err := url.Parse(magnets[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(uri.Query()["tr"], []string{"udp://tracker-one.invalid:80/announce", "https://tracker-two.invalid/announce"}) {
		t.Fatalf("lost or duplicate trackers: %v", uri.Query()["tr"])
	}
	if actual, valid := normalizedMagnetHash(magnets[0]); !valid || actual != hash {
		t.Fatal("canonical identity lost")
	}
}

func TestDuplicateMagnetsPreservePeerAndWebSeedDiscovery(t *testing.T) {
	hash := strings.Repeat("cd", 20)
	results := []ProviderSearchResult{
		{Magnet: "magnet:?xt=urn:btih:" + hash + "&x.pe=127.0.0.1:5000&ws=https://seed.invalid/a"},
		{Magnet: "magnet:?xt=urn:btih:" + hash + "&x.pe=127.0.0.1:5000&x.pe=127.0.0.1:5001&ws=https://seed.invalid/b"},
	}
	pool := pooledMagnets(results)
	if len(pool) != 1 {
		t.Fatal("duplicate torrent not consolidated")
	}
	uri, _ := url.Parse(pool[0])
	if !reflect.DeepEqual(uri.Query()["x.pe"], []string{"127.0.0.1:5000", "127.0.0.1:5001"}) || !reflect.DeepEqual(uri.Query()["ws"], []string{"https://seed.invalid/a", "https://seed.invalid/b"}) {
		t.Fatalf("discovery hints lost: %v", uri.Query())
	}
	spec, err := torrent.TorrentSpecFromMagnetUri(pool[0])
	if err != nil || !reflect.DeepEqual(spec.PeerAddrs, uri.Query()["x.pe"]) || !reflect.DeepEqual(spec.Webseeds, uri.Query()["ws"]) {
		t.Fatalf("torrent engine did not receive discovery hints: %+v %v", spec, err)
	}
}

func TestLateSearchRejectsConflictingSelectionsAcrossSearches(t *testing.T) {
	first := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	other := "magnet:?xt=urn:btih:" + strings.Repeat("cd", 20)
	existing := []string{first + "&so=1"}
	later := []ProviderSearchResult{
		{Magnet: first + "&so=2", Provider: "conflicting", AudioLangHint: "por"},
		{Magnet: other + "&so=3", Provider: "independent", AudioLangHint: "jpn"},
	}
	sources, hints, provenance, conflicts := reconcilePlaybackSearch(existing, later)
	if len(conflicts) != 1 || conflicts[0] != strings.Repeat("ab", 20) {
		t.Fatalf("conflict not reported: %v", conflicts)
	}
	if len(sources) != 1 || magnetStorageKey(sources[0]) != magnetStorageKey(other) {
		t.Fatalf("unexpected late sources: %v", sources)
	}
	if len(hints) != 1 || hints[sources[0]] != "jpn" || len(provenance) != 1 {
		t.Fatalf("conflicting source influenced late metadata: hints=%v provenance=%v", hints, provenance)
	}
	if _, ok := provenance[strings.Repeat("ab", 20)]; ok {
		t.Fatal("conflicting provider was attributed to the active selection")
	}

	later[0].Magnet = first + "&so=1"
	sources, _, provenance, conflicts = reconcilePlaybackSearch(existing, later)
	if len(conflicts) != 0 {
		t.Fatalf("matching selections reported as conflict: %v", conflicts)
	}
	if len(sources) != 2 || len(provenance[strings.Repeat("ab", 20)].AddonIDs) != 1 {
		t.Fatalf("matching duplicate was lost: sources=%v provenance=%v", sources, provenance)
	}
}

func TestConflictingInitialSelectionsDoNotExposeProviderProvenance(t *testing.T) {
	conflicting := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	valid := "magnet:?xt=urn:btih:" + strings.Repeat("cd", 20)
	sources, hints, provenance := pooledPlaybackSourcesWithProvenance([]ProviderSearchResult{
		{Magnet: conflicting + "&so=1", Provider: "one", AudioLangHint: "por"},
		{Magnet: conflicting + "&so=2", Provider: "two", AudioLangHint: "jpn"},
		{Magnet: valid + "&so=3", Provider: "valid", AudioLangHint: "jpn"},
	})
	if len(sources) != 1 || magnetStorageKey(sources[0]) != strings.Repeat("cd", 20) {
		t.Fatalf("unexpected sources: %v", sources)
	}
	if len(hints) != 1 || len(provenance) != 1 || len(provenance[strings.Repeat("cd", 20)].AddonIDs) != 1 {
		t.Fatalf("rejected source exposed metadata: hints=%v provenance=%v", hints, provenance)
	}
}

func TestConflictingLateTorrentCanBeInspectedWithoutSwitchingPlayingSource(t *testing.T) {
	base := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	results := []ProviderSearchResult{{Magnet: base + "&so=1&tr=udp%3A%2F%2Fone.invalid"}, {Magnet: base + "&so=2&tr=udp%3A%2F%2Ftwo.invalid"}}
	_, _, _, conflicts := reconcilePlaybackSearch(nil, results)
	inspectable := inspectableConflictingMagnets(nil, results, conflicts)
	if len(inspectable) != 1 {
		t.Fatalf("conflicting torrent cannot be inspected: %v", inspectable)
	}
	uri, err := url.Parse(inspectable[0])
	if err != nil || uri.Query().Has("so") || len(uri.Query()["tr"]) != 2 {
		t.Fatalf("selection was retained or discovery hints lost: %v %v", uri, err)
	}
	if got := inspectableConflictingMagnets([]string{base + "&so=1"}, results, conflicts); len(got) != 0 {
		t.Fatalf("existing playback could be replaced: %v", got)
	}
}

func TestInitialSearchKeepsConflictingTorrentForFileInspection(t *testing.T) {
	base := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	results := []ProviderSearchResult{
		{Magnet: base + "&so=1", Provider: "first", AudioLangHint: "por"},
		{Magnet: base + "&so=2", Provider: "second", AudioLangHint: "jpn"},
	}
	sources, hints, provenance, conflicts := initialPlaybackSearch(results)
	if len(sources) != 1 || len(conflicts) != 1 || len(hints) != 0 || len(provenance) != 0 {
		t.Fatalf("conflicting torrent inspection setup: %v %v %v %v", sources, hints, provenance, conflicts)
	}
	uri, err := url.Parse(sources[0])
	if err != nil || uri.Query().Has("so") {
		t.Fatalf("unverified file selection was retained: %v %v", uri, err)
	}
}

func TestUnverifiedCacheRefreshesAndPreservesAlternatives(t *testing.T) {
	base := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	cached, alternatives := splitCachedPlaybackSources([]string{base + "&so=1"}, nil)
	if len(cached) != 0 || len(alternatives) != 1 {
		t.Fatalf("unverified cache should trigger a fresh search: %v %v", cached, alternatives)
	}
	results := []ProviderSearchResult{{Magnet: base + "&so=2"}, {Magnet: "https://example.invalid/episode.mp4"}}
	for _, alternative := range alternatives {
		results = append(results, ProviderSearchResult{Magnet: alternative})
	}
	sources, _, _, conflicts := initialPlaybackSearch(results)
	if len(conflicts) != 1 || len(sources) != 2 {
		t.Fatalf("fresh sources and cached alternative were not reconciled: %v %v", sources, conflicts)
	}
	verified, alternatives := splitCachedPlaybackSources([]string{base}, []string{base})
	if len(verified) != 1 || len(alternatives) != 0 {
		t.Fatalf("confirmed history should remain eligible for tier zero: %v %v", verified, alternatives)
	}
}

func TestPreferredHistoryDoesNotPromoteOtherCachedSelections(t *testing.T) {
	preferred := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20) + "&so=2"
	other := "magnet:?xt=urn:btih:" + strings.Repeat("cd", 20) + "&so=5"
	verified, alternatives := splitCachedPlaybackSources([]string{preferred, other}, []string{preferred})
	if len(verified) != 1 || verified[0] != preferred || len(alternatives) != 1 || alternatives[0] != other {
		t.Fatalf("unplayed source promoted by another source's history: verified=%v alternatives=%v", verified, alternatives)
	}
	inspectable := inspectUnverifiedCachedMagnets(alternatives)
	if len(inspectable) != 1 {
		t.Fatalf("alternative was lost: %v", inspectable)
	}
	uri, err := url.Parse(inspectable[0])
	if err != nil || uri.Query().Has("so") {
		t.Fatalf("unverified selection was retained: %v %v", uri, err)
	}
	changedSelection := strings.Replace(preferred, "so=2", "so=3", 1)
	if verified, _ := splitCachedPlaybackSources([]string{changedSelection}, []string{preferred}); len(verified) != 0 {
		t.Fatal("different selected file inherited verification from the same torrent")
	}
}

func TestEquivalentFileIndicesDoNotTriggerConflict(t *testing.T) {
	base := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	existing := []string{base + "&so=01"}
	later := []ProviderSearchResult{{Magnet: base + "&so=1", Provider: "addon"}}
	sources, _, provenance, conflicts := reconcilePlaybackSearch(existing, later)
	if len(conflicts) != 0 || len(sources) != 1 || len(provenance) != 1 {
		t.Fatalf("equivalent indices treated as conflicting: sources=%v provenance=%v conflicts=%v", sources, provenance, conflicts)
	}
	uri, err := url.Parse(sources[0])
	if err != nil || uri.Query().Get("so") != "1" {
		t.Fatalf("file index was not canonicalized: %v %v", uri, err)
	}
}

func TestLateDuplicateSuppliesDiscoveryHintsOnlyForMatchingSelection(t *testing.T) {
	base := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)
	other := "magnet:?xt=urn:btih:" + strings.Repeat("cd", 20)
	existing := []string{base + "&so=1"}
	fresh := []ProviderSearchResult{
		{Magnet: base + "&so=1&tr=udp%3A%2F%2Ftracker.invalid&x.pe=127.0.0.1%3A5000"},
		{Magnet: other + "&so=3"},
	}
	sources, _, _, _ := reconcilePlaybackSearch(existing, fresh)
	hints := existingTorrentDiscoveryHints(existing, sources)
	if len(hints) != 1 {
		t.Fatalf("duplicate torrent hints were not selected: %v", hints)
	}
	uri, err := url.Parse(hints[0])
	if err != nil || uri.Query().Get("tr") == "" || uri.Query().Get("x.pe") == "" {
		t.Fatalf("tracker or peer lost: %v %v", uri, err)
	}
	fresh[0].Magnet = base + "&so=2&tr=udp%3A%2F%2Ftracker.invalid"
	sources, _, _, _ = reconcilePlaybackSearch(existing, fresh)
	if hints = existingTorrentDiscoveryHints(existing, sources); len(hints) != 0 {
		t.Fatalf("conflicting selection supplied hints: %v", hints)
	}
}
