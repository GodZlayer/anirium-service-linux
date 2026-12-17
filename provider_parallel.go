package main

import (
	"context"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const providerResponseGrace = 1800 * time.Millisecond

type exhaustiveProviderSearchKey struct{}

func exhaustiveProviderSearch(ctx context.Context) bool {
	value, _ := ctx.Value(exhaustiveProviderSearchKey{}).(bool)
	return value
}

func providerTimeout(server ProviderServer) time.Duration {
	if server.TimeoutMS <= 0 {
		return 30 * time.Second
	}
	if server.TimeoutMS < 100 {
		return 100 * time.Millisecond
	}
	if server.TimeoutMS > 30000 {
		return 30 * time.Second
	}
	return time.Duration(server.TimeoutMS) * time.Millisecond
}

// Limit active network workers without dropping authorized providers. Preserve
// configured order so repeated searches do not reorder subtitle alternatives.
func parallelProviderSearch[T any](query PlaybackPrepareRequest, parents []context.Context, search func(PlaybackPrepareRequest, context.Context, []ProviderServer) []T) []T {
	return parallelProviderSearchWithGrace(query, parents, providerResponseGrace, search)
}

func isTier0UserServer(server ProviderServer, query PlaybackPrepareRequest) bool {
	if containsString(query.WorkPlaybackProfile.PreferredAddonIDs, server.ID) {
		return true
	}
	for _, t0 := range query.AccountPlaybackProfile.Tier0Addons {
		if t0.AddonID == server.ID {
			return true
		}
	}
	return false
}

func isTier1FeedServer(server ProviderServer, snapshots *providerSnapshotStore) bool {
	if isRSSProviderURL(server.ManifestURL) {
		return true
	}
	if snapshots != nil {
		snapshots.mu.Lock()
		snap, ok := snapshots.entries[server.ID]
		snapshots.mu.Unlock()
		if ok && containsString(snap.Manifest.Capabilities, "rss-search") {
			return true
		}
	}
	return false
}

func parallelProviderSearchWithGrace[T any](query PlaybackPrepareRequest, parents []context.Context, graceDelay time.Duration, search func(PlaybackPrepareRequest, context.Context, []ProviderServer) []T) []T {
	parent := context.Background()
	if len(parents) > 0 {
		parent = parents[0]
	}
	searchCtx, cancelSearch := context.WithCancel(parent)
	defer cancelSearch()

	providerMu.RLock()
	servers := append([]ProviderServer(nil), providerServers...)
	providerMu.RUnlock()
	servers = mergeAccountProviderServers(servers, query.AccountProviderServers)

	tier0Servers := make([]ProviderServer, 0, len(servers))
	tier1Servers := make([]ProviderServer, 0, len(servers))
	tier2Servers := make([]ProviderServer, 0, len(servers))
	for _, server := range servers {
		if !server.Enabled || !containsString(query.AuthorizedAddonIDs, server.ID) {
			continue
		}
		if isTier0UserServer(server, query) {
			tier0Servers = append(tier0Servers, server)
		} else if isTier1FeedServer(server, query.ManifestSnapshots) {
			tier1Servers = append(tier1Servers, server)
		} else {
			tier2Servers = append(tier2Servers, server)
		}
	}
	sort.SliceStable(tier0Servers, func(i, j int) bool {
		left, right := tier0Servers[i], tier0Servers[j]
		leftPreferred := containsString(query.WorkPlaybackProfile.PreferredAddonIDs, left.ID)
		rightPreferred := containsString(query.WorkPlaybackProfile.PreferredAddonIDs, right.ID)
		if leftPreferred != rightPreferred {
			return leftPreferred
		}
		score := func(id string) int {
			for _, entry := range query.AccountPlaybackProfile.Tier0Addons {
				if entry.AddonID == id {
					return entry.Score
				}
			}
			return 0
		}
		return score(left.ID) > score(right.ID)
	})
	orderedServers := make([]ProviderServer, 0, len(tier0Servers)+len(tier1Servers)+len(tier2Servers))
	orderedServers = append(orderedServers, tier0Servers...)
	orderedServers = append(orderedServers, tier1Servers...)
	orderedServers = append(orderedServers, tier2Servers...)
	nTier1 := len(tier0Servers) + len(tier1Servers)

	results := make([][]T, len(orderedServers))
	var resultsMu sync.Mutex
	slots := make(chan struct{}, 12)
	var workers sync.WaitGroup
	tier1HasResultCh := make(chan struct{}, 1)
	tier2HasResultCh := make(chan struct{}, 1)
	activeWorkers := len(orderedServers)
	workers.Add(len(orderedServers))
	go func() {
		for index, server := range orderedServers {
			isTier1 := index < nTier1
			select {
			case slots <- struct{}{}:
			case <-searchCtx.Done():
				for remaining := index; remaining < len(orderedServers); remaining++ {
					workers.Done()
				}
				return
			}
			go func(index int, server ProviderServer, isTier1 bool) {
				defer workers.Done()
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(searchCtx, providerTimeout(server))
				defer cancel()
				found := search(query, ctx, []ProviderServer{server})
				if len(found) > 0 {
					resultsMu.Lock()
					results[index] = found
					resultsMu.Unlock()
					if isTier1 {
						select {
						case tier1HasResultCh <- struct{}{}:
						default:
						}
					} else {
						select {
						case tier2HasResultCh <- struct{}{}:
						default:
						}
					}
				}
			}(index, server, isTier1)
		}
	}()
	doneCh := make(chan struct{})
	go func() {
		workers.Wait()
		close(doneCh)
	}()
	useGrace := graceDelay > 0 && activeWorkers > 1 && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && !exhaustiveProviderSearch(parent)
	if useGrace {
		var graceTimer *time.Timer
		var graceC <-chan time.Time
		startGrace := func() {
			if graceTimer == nil {
				graceTimer = time.NewTimer(graceDelay)
				graceC = graceTimer.C
			}
		}
	waitLoop:
		for {
			select {
			case <-doneCh:
				break waitLoop
			case <-tier1HasResultCh:
				startGrace()
			case <-tier2HasResultCh:
				startGrace()
			case <-graceC:
				cancelSearch()
				break waitLoop
			case <-parent.Done():
				cancelSearch()
				break waitLoop
			}
		}
		if graceTimer != nil {
			graceTimer.Stop()
		}
		<-doneCh
	} else {
		<-doneCh
	}

	resultsMu.Lock()
	flattened := []T{}
	for _, result := range results {
		flattened = append(flattened, result...)
	}
	resultsMu.Unlock()
	return flattened
}

func searchProviderServers(query PlaybackPrepareRequest, parents ...context.Context) []ProviderSearchResult {
	setCurrentSkipTarget(query.MALID, query.Episode)
	return parallelProviderSearchWithGrace(query, parents, 4500*time.Millisecond, func(request PlaybackPrepareRequest, ctx context.Context, servers []ProviderServer) []ProviderSearchResult {
		return validatedProviderResults(searchProviderServersSubset(request, ctx, servers), request)
	})
}

func validatedProviderResults(results []ProviderSearchResult, query PlaybackPrepareRequest) []ProviderSearchResult {
	filtered := make([]ProviderSearchResult, 0, len(results))
	for _, r := range results {
		if _, valid := normalizedMagnetHash(r.Magnet); !valid && !isDirectHTTPSMediaURL(r.Magnet) {
			continue
		}
		if r.NeedsTitleMatch {
			if strings.TrimSpace(r.Title) == "" || !rssItemMatchesRequest(r.Title, query) {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	return filtered
}

func searchSubtitleProviders(query PlaybackPrepareRequest, parents ...context.Context) []ProviderSubtitle {
	results := parallelProviderSearchWithGrace(query, parents, 3500*time.Millisecond, searchSubtitleProvidersSubset)
	unique := []ProviderSubtitle{}
	seen := map[string]bool{}
	for _, result := range results {
		if !seen[result.URL] {
			seen[result.URL] = true
			unique = append(unique, result)
		}
	}
	return unique
}
