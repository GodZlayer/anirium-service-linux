package main

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestProviderPriorityStartsBeforeQueuedLowerTiers(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = nil
	for i := 0; i < 16; i++ {
		providerServers = append(providerServers, ProviderServer{ID: fmt.Sprintf("ordinary-%d", i), Enabled: true})
	}
	providerServers = append(providerServers, ProviderServer{ID: "preferred", Enabled: true})
	servers := append([]ProviderServer(nil), providerServers...)
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	ids := make([]string, 0, len(servers))
	for _, server := range servers {
		ids = append(ids, server.ID)
	}
	started := make(chan string, len(servers))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	go func() {
		parallelProviderSearchWithGrace(PlaybackPrepareRequest{AuthorizedAddonIDs: ids, WorkPlaybackProfile: WorkPlaybackProfile{PreferredAddonIDs: []string{"preferred"}}}, []context.Context{ctx}, 0, func(_ PlaybackPrepareRequest, workerCtx context.Context, selected []ProviderServer) []string {
			started <- selected[0].ID
			<-workerCtx.Done()
			return nil
		})
		close(finished)
	}()

	found := false
	for i := 0; i < 12; i++ {
		select {
		case id := <-started:
			found = found || id == "preferred"
		case <-time.After(2 * time.Second):
			t.Fatal("workers did not start")
		}
	}
	cancel()
	<-finished
	if !found {
		t.Fatal("preferred source was queued behind lower-tier sources")
	}
}

func TestTierZeroKeepsPreviouslySuccessfulSlowSourcesAndOrdersByScore(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{{ID: "ordinary", Enabled: true}, {ID: "slow", Enabled: true}, {ID: "fast", Enabled: true}}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	query := PlaybackPrepareRequest{
		AuthorizedAddonIDs: []string{"ordinary", "slow", "fast"},
		AccountPlaybackProfile: AccountPlaybackProfile{Tier0Addons: []AccountTier0Addon{
			{AddonID: "slow", Score: 60, Samples: 1}, {AddonID: "fast", Score: 90, Samples: 1},
		}},
	}

	got := parallelProviderSearchWithGrace(query, nil, 0, func(_ PlaybackPrepareRequest, _ context.Context, servers []ProviderServer) []string {
		return []string{servers[0].ID}
	})

	if !reflect.DeepEqual(got, []string{"fast", "slow", "ordinary"}) {
		t.Fatalf("history sources not prioritized by their observed scores: %v", got)
	}
}

func TestProviderTimeoutIsBounded(t *testing.T) {
	for _, test := range []struct {
		value int
		want  time.Duration
	}{
		{0, 30 * time.Second}, {-1, 30 * time.Second}, {1, 100 * time.Millisecond},
		{250, 250 * time.Millisecond}, {30001, 30 * time.Second},
	} {
		if got := providerTimeout(ProviderServer{TimeoutMS: test.value}); got != test.want {
			t.Fatalf("timeout %d: got %v want %v", test.value, got, test.want)
		}
	}
}

func TestConfiguredProviderTimeoutCancelsWorker(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{{ID: "fixture", Enabled: true, TimeoutMS: 100}}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	started := time.Now()
	result := parallelProviderSearch(PlaybackPrepareRequest{AuthorizedAddonIDs: []string{"fixture"}}, nil, func(_ PlaybackPrepareRequest, ctx context.Context, _ []ProviderServer) []string {
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded {
			t.Errorf("unexpected cancellation: %v", ctx.Err())
		}
		return nil
	})
	if len(result) != 0 || time.Since(started) > 2*time.Second {
		t.Fatal("configured deadline ignored")
	}
}

func TestProviderWorkersAreConcurrentAuthorizedAndOrdered(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{{ID: "first", Enabled: true}, {ID: "second", Enabled: true}, {ID: "unapproved", Enabled: true}, {ID: "disabled", Enabled: false}}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	started := make(chan string, 4)
	release := make(chan struct{})
	defer close(release)
	finished := make(chan []string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		finished <- parallelProviderSearch(PlaybackPrepareRequest{AuthorizedAddonIDs: []string{"first", "second", "disabled"}}, []context.Context{ctx}, func(_ PlaybackPrepareRequest, ctx context.Context, servers []ProviderServer) []string {
			started <- servers[0].ID
			select {
			case <-release:
			case <-ctx.Done():
			}
			return []string{servers[0].ID}
		})
	}()
	for i := 0; i < 2; i++ {
		select {
		case id := <-started:
			if id != "first" && id != "second" {
				t.Fatalf("unauthorized provider %s", id)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("providers ran sequentially")
		}
	}
	cancel()
	select {
	case got := <-finished:
		if !reflect.DeepEqual(got, []string{"first", "second"}) {
			t.Fatalf("unstable provider order: %v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("workers did not finish")
	}
}

func TestParallelProviderSearchWithGraceReturnsEarly(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{
		{ID: "fast", Enabled: true, TimeoutMS: 5000},
		{ID: "offline", Enabled: true, TimeoutMS: 5000},
	}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()

	started := time.Now()
	got := parallelProviderSearchWithGrace(
		PlaybackPrepareRequest{AuthorizedAddonIDs: []string{"fast", "offline"}},
		nil,
		150*time.Millisecond,
		func(_ PlaybackPrepareRequest, ctx context.Context, servers []ProviderServer) []string {
			if servers[0].ID == "fast" {
				return []string{"magnet-fast"}
			}
			<-ctx.Done()
			return nil
		},
	)
	elapsed := time.Since(started)
	if !reflect.DeepEqual(got, []string{"magnet-fast"}) {
		t.Fatalf("unexpected results: %v", got)
	}
	if elapsed > 1*time.Second {
		t.Fatalf("graceDelay did not return early: took %v", elapsed)
	}
}

func TestSlowPreferredProviderDoesNotBlockReadyAlternative(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{{ID: "preferred", Enabled: true}, {ID: "ready", Enabled: true}}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	query := PlaybackPrepareRequest{
		AuthorizedAddonIDs:     []string{"preferred", "ready"},
		AccountPlaybackProfile: AccountPlaybackProfile{Tier0Addons: []AccountTier0Addon{{AddonID: "preferred", Score: 10}}},
	}
	started := time.Now()
	results := parallelProviderSearchWithGrace(query, nil, 100*time.Millisecond, func(_ PlaybackPrepareRequest, ctx context.Context, servers []ProviderServer) []string {
		if servers[0].ID == "preferred" {
			<-ctx.Done()
			return nil
		}
		return []string{"ready"}
	})
	if !reflect.DeepEqual(results, []string{"ready"}) || time.Since(started) > time.Second {
		t.Fatalf("slow preferred source blocked ready alternative: results=%v elapsed=%s", results, time.Since(started))
	}
}

func TestExhaustiveProviderSearchKeepsSlowerResults(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{{ID: "fast", Enabled: true}, {ID: "slow", Enabled: true}}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	ctx := context.WithValue(context.Background(), exhaustiveProviderSearchKey{}, true)

	got := parallelProviderSearchWithGrace(PlaybackPrepareRequest{AuthorizedAddonIDs: []string{"fast", "slow"}}, []context.Context{ctx}, 30*time.Millisecond, func(_ PlaybackPrepareRequest, ctx context.Context, servers []ProviderServer) []string {
		if servers[0].ID == "slow" {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return nil
			}
		}
		return []string{servers[0].ID}
	})

	if !reflect.DeepEqual(got, []string{"fast", "slow"}) {
		t.Fatalf("slower authorized results were lost: %v", got)
	}
}

func TestInvalidFastProviderDoesNotCancelValidSlowProvider(t *testing.T) {
	providerMu.Lock()
	old := providerServers
	providerServers = []ProviderServer{{ID: "invalid", Enabled: true}, {ID: "valid", Enabled: true}}
	providerMu.Unlock()
	defer func() { providerMu.Lock(); providerServers = old; providerMu.Unlock() }()
	query := PlaybackPrepareRequest{Title: "Example", Season: 1, Episode: 3, AuthorizedAddonIDs: []string{"invalid", "valid"}}

	got := parallelProviderSearchWithGrace(query, nil, 30*time.Millisecond, func(request PlaybackPrepareRequest, ctx context.Context, servers []ProviderServer) []ProviderSearchResult {
		if servers[0].ID == "invalid" {
			return validatedProviderResults([]ProviderSearchResult{{Title: "Different - 03", Magnet: "magnet:?xt=urn:btih:1111111111111111111111111111111111111111", NeedsTitleMatch: true}}, request)
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return nil
		}
		return validatedProviderResults([]ProviderSearchResult{{Title: "Example - 03", Magnet: "magnet:?xt=urn:btih:2222222222222222222222222222222222222222", NeedsTitleMatch: true}}, request)
	})

	if len(got) != 1 || got[0].Title != "Example - 03" {
		t.Fatalf("valid slower source lost: %+v", got)
	}
}
