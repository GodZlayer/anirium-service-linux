package main

import (
	"net/url"
	"strconv"
	"strings"
)

func canonicalFileSelection(value string) string {
	index, err := strconv.Atoi(value)
	if err == nil && index >= 0 {
		return strconv.Itoa(index)
	}
	return value
}

func mergeMagnetProvenance(existing, incoming magnetProvenance) magnetProvenance {
	for _, addonID := range incoming.AddonIDs {
		if addonID != "" && !containsString(existing.AddonIDs, addonID) {
			existing.AddonIDs = append(existing.AddonIDs, addonID)
		}
	}
	for _, title := range incoming.Titles {
		if title != "" && !containsString(existing.Titles, title) {
			existing.Titles = append(existing.Titles, title)
		}
	}
	if incoming.MaxSeeders > existing.MaxSeeders {
		existing.MaxSeeders = incoming.MaxSeeders
	}
	return existing
}

// Canonicalize identity from the magnet itself, never the provider's claimed
// hash. Merge tracker announcements across duplicate results in stable order.
func pooledMagnets(results []ProviderSearchResult) []string {
	hashes := []string{}
	values := map[string]url.Values{}
	announcements := map[string]map[string]map[string]bool{}
	conflicts := map[string]bool{}
	for _, result := range results {
		hash, valid := normalizedMagnetHash(result.Magnet)
		if !valid {
			continue
		}
		uri, err := url.Parse(result.Magnet)
		if err != nil {
			continue
		}
		query := uri.Query()
		if _, exists := values[hash]; !exists {
			hashes = append(hashes, hash)
			values[hash] = url.Values{"xt": []string{"urn:btih:" + hash}}
			if name := query.Get("dn"); name != "" {
				values[hash].Set("dn", name)
			} else if fallback := cleanStremioMagnetDN(result.Title, ""); fallback != "" {
				values[hash].Set("dn", fallback)
			}
			if selected := canonicalFileSelection(query.Get("so")); selected != "" {
				values[hash].Set("so", selected)
			}
			announcements[hash] = map[string]map[string]bool{}
		} else if values[hash].Get("dn") == "" {
			if name := query.Get("dn"); name != "" {
				values[hash].Set("dn", name)
			} else if fallback := cleanStremioMagnetDN(result.Title, ""); fallback != "" {
				values[hash].Set("dn", fallback)
			}
		}
		if selected := canonicalFileSelection(query.Get("so")); selected != "" {
			if previous := values[hash].Get("so"); previous != "" && previous != selected {
				conflicts[hash] = true
			}
			values[hash].Set("so", selected)
		}
		// Trackers, web seeds and explicit peers are independent discovery
		// hints. Deduplicating the hash must not discard any provider's hints.
		for _, key := range []string{"tr", "ws", "x.pe"} {
			if announcements[hash][key] == nil {
				announcements[hash][key] = map[string]bool{}
			}
			for _, hint := range query[key] {
				if hint != "" && !announcements[hash][key][hint] {
					values[hash].Add(key, hint)
					announcements[hash][key][hint] = true
				}
			}
		}
	}
	magnets := make([]string, 0, len(hashes))
	for _, hash := range hashes {
		if conflicts[hash] {
			continue
		}
		magnets = append(magnets, "magnet:?"+values[hash].Encode())
	}
	return magnets
}

func audioHintRank(hint string) int {
	switch hint {
	case "por":
		return 4
	case "multi":
		return 3
	case "dual":
		return 2
	case "jpn":
		return 1
	default:
		return 0
	}
}

func pooledPlaybackSources(results []ProviderSearchResult) ([]string, map[string]string) {
	magnets, hints, _ := pooledPlaybackSourcesWithProvenance(results)
	return magnets, hints
}

// Reconcile later provider results with the selections already used by the
// current playback. A duplicate torrent can describe a different file.
func reconcilePlaybackSearch(existing []string, later []ProviderSearchResult) ([]string, map[string]string, map[string]magnetProvenance, []string) {
	combined := make([]ProviderSearchResult, 0, len(existing)+len(later))
	for _, source := range existing {
		combined = append(combined, ProviderSearchResult{Magnet: source})
	}
	combined = append(combined, later...)
	accepted, _, _ := pooledPlaybackSourcesWithProvenance(combined)
	acceptedKeys := make(map[string]bool, len(accepted))
	for _, source := range accepted {
		acceptedKeys[magnetStorageKey(source)] = true
	}
	filtered := make([]ProviderSearchResult, 0, len(later))
	var conflicts []string
	for _, result := range later {
		key := magnetStorageKey(result.Magnet)
		if key != "" && acceptedKeys[key] {
			filtered = append(filtered, result)
		} else if hash, valid := normalizedMagnetHash(result.Magnet); valid && !containsString(conflicts, hash) {
			conflicts = append(conflicts, hash)
		}
	}
	sources, hints, provenance := pooledPlaybackSourcesWithProvenance(filtered)
	return sources, hints, provenance, conflicts
}

// A previously unused conflicting torrent can still be inspected as a batch.
// Removing provider file selections makes normal episode-file matching decide
// which files are eligible; a torrent already playing must not be switched.
func inspectableConflictingMagnets(existing []string, later []ProviderSearchResult, conflicts []string) []string {
	occupied := make(map[string]bool, len(existing))
	for _, source := range existing {
		occupied[magnetStorageKey(source)] = true
	}
	conflicting := make(map[string]bool, len(conflicts))
	for _, hash := range conflicts {
		conflicting[hash] = true
	}
	var candidates []ProviderSearchResult
	for _, result := range later {
		hash, valid := normalizedMagnetHash(result.Magnet)
		if !valid || !conflicting[hash] || occupied[hash] {
			continue
		}
		uri, err := url.Parse(result.Magnet)
		if err != nil {
			continue
		}
		query := uri.Query()
		query.Del("so")
		uri.RawQuery = query.Encode()
		result.Magnet = uri.String()
		candidates = append(candidates, result)
	}
	return pooledMagnets(candidates)
}

func initialPlaybackSearch(results []ProviderSearchResult) ([]string, map[string]string, map[string]magnetProvenance, []string) {
	sources, hints, provenance, conflicts := reconcilePlaybackSearch(nil, results)
	sources = append(sources, inspectableConflictingMagnets(nil, results, conflicts)...)
	return sources, hints, provenance, conflicts
}

func splitCachedPlaybackSources(cached, preferred []string) (verified, alternatives []string) {
	trusted := make(map[string]map[string]bool, len(preferred))
	for _, magnet := range preferred {
		hash, ok := normalizedMagnetHash(magnet)
		uri, err := url.Parse(magnet)
		if !ok || err != nil {
			continue
		}
		if trusted[hash] == nil {
			trusted[hash] = map[string]bool{}
		}
		trusted[hash][canonicalFileSelection(uri.Query().Get("so"))] = true
	}
	for _, magnet := range cached {
		hash, ok := normalizedMagnetHash(magnet)
		uri, err := url.Parse(magnet)
		if ok && err == nil && trusted[hash][canonicalFileSelection(uri.Query().Get("so"))] {
			verified = append(verified, magnet)
		} else {
			alternatives = append(alternatives, magnet)
		}
	}
	return verified, alternatives
}

// Previously unplayed cache entries must undergo episode-file inspection
// before an old provider selection can influence the player.
func inspectUnverifiedCachedMagnets(magnets []string) []string {
	results := make([]ProviderSearchResult, 0, len(magnets))
	for _, magnet := range magnets {
		if _, ok := normalizedMagnetHash(magnet); !ok {
			continue
		}
		uri, err := url.Parse(magnet)
		if err != nil {
			continue
		}
		query := uri.Query()
		query.Del("so")
		uri.RawQuery = query.Encode()
		results = append(results, ProviderSearchResult{Magnet: uri.String()})
	}
	return pooledMagnets(results)
}

func existingTorrentDiscoveryHints(existing, later []string) []string {
	active := make(map[string]bool, len(existing))
	for _, source := range existing {
		if hash, ok := normalizedMagnetHash(source); ok {
			active[hash] = true
		}
	}
	var matches []string
	for _, source := range later {
		if hash, ok := normalizedMagnetHash(source); ok && active[hash] {
			matches = append(matches, source)
		}
	}
	return matches
}

func pooledPlaybackSourcesWithProvenance(results []ProviderSearchResult) ([]string, map[string]string, map[string]magnetProvenance) {
	magnets := pooledMagnets(results)
	acceptedHashes := make(map[string]bool, len(magnets))
	for _, magnet := range magnets {
		if hash, valid := normalizedMagnetHash(magnet); valid {
			acceptedHashes[hash] = true
		}
	}
	hints := map[string]string{}
	hashHints := map[string]string{}
	provenance := map[string]magnetProvenance{}
	for _, result := range results {
		if hash, valid := normalizedMagnetHash(result.Magnet); valid && acceptedHashes[hash] {
			p := provenance[hash]
			if result.Provider != "" && !containsString(p.AddonIDs, result.Provider) {
				p.AddonIDs = append(p.AddonIDs, result.Provider)
			}
			if title := strings.TrimSpace(result.Title); title != "" && !containsString(p.Titles, title) {
				p.Titles = append(p.Titles, title)
			}
			if result.Seeders > p.MaxSeeders {
				p.MaxSeeders = result.Seeders
			}
			provenance[hash] = p
			if result.AudioLangHint != "" && audioHintRank(result.AudioLangHint) > audioHintRank(hashHints[hash]) {
				hashHints[hash] = result.AudioLangHint
			}
		}
	}
	for _, magnet := range magnets {
		if hash, valid := normalizedMagnetHash(magnet); valid && hashHints[hash] != "" {
			hints[magnet] = hashHints[hash]
		}
	}
	seenDirect := map[string]bool{}
	for _, result := range results {
		if !isDirectHTTPSMediaURL(result.Magnet) {
			continue
		}
		raw := result.Magnet
		if seenDirect[raw] {
			continue
		}
		seenDirect[raw] = true
		magnets = append(magnets, raw)
		if result.AudioLangHint != "" {
			hints[raw] = result.AudioLangHint
		}
	}
	return magnets, hints, provenance
}

func onlyTorrentMagnets(sources []string) []string {
	out := make([]string, 0, len(sources))
	for _, s := range sources {
		if _, ok := normalizedMagnetHash(s); ok {
			out = append(out, s)
		}
	}
	return out
}
