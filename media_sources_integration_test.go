package main

import (
	"context"
	"fmt"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealTorrentMetadataExpandsMatchingEpisodeVersions(t *testing.T) {
	dataDir := t.TempDir()
	batch := filepath.Join(dataDir, "batch")
	if err := os.Mkdir(batch, 0700); err != nil {
		t.Fatal(err)
	}
	lengths := map[string]int{"Show S01E03 720p.mkv": 71, "Show S01E03 1080p.mp4": 113, "Show S01E04.mkv": 251, "Show S01E03 Episode 04.mkv": 100, "Season 2/Show - 03.mkv": 150,
		"Quanzhi Gaoshou - 04.mkv": 90, "Quanzhi Gaoshou 2 - 04.mkv": 110}
	for name, length := range lengths {
		path := filepath.Join(batch, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Repeat("x", length)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(batch); err != nil {
		t.Fatal(err)
	}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: encoded}
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = dataDir
	cfg.NoDHT = true
	cfg.DisableTrackers = true
	cfg.DisablePEX = true
	cfg.DisableTCP = true
	cfg.DisableUTP = true
	cfg.NoDefaultPortForwarding = true
	cfg.ListenPort = 0
	client, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tor, err := client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	swarmMu.Lock()
	oldClient, oldGeneration, oldLinks := torrentClient, playbackGeneration, activeLinks
	torrentClient = client
	playbackGeneration = 77
	swarmMu.Unlock()
	mediaSourceMu.Lock()
	oldSources := mediaSources
	mediaSources = map[string]mediaSource{}
	mediaSourceMu.Unlock()
	defer func() {
		swarmMu.Lock()
		torrentClient = oldClient
		playbackGeneration = oldGeneration
		activeLinks = oldLinks
		swarmMu.Unlock()
		mediaSourceMu.Lock()
		mediaSources = oldSources
		mediaSourceMu.Unlock()
	}()
	ctx := context.WithValue(context.Background(), episodeContextKey{}, episodeContext{Episode: 3, Season: 1})
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s", mi.HashInfoBytes().HexString())
	ids := expandMediaSources(ctx, []string{magnet}, 77)
	if len(ids) != 2 {
		t.Fatalf("real torrent lost versions: %v", ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		file, err := selectSourceVideo(ctx, tor.Files(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(file.DisplayPath(), "S01E03") {
			t.Fatal("wrong episode selected")
		}
		seen[file.DisplayPath()] = true
		if resolveMediaSource(id).Magnet != magnet {
			t.Fatal("torrent identity changed")
		}
		if got := resolveMediaSource(id).FileBytes; got != file.Length() || got != int64(lengths[filepath.Base(file.DisplayPath())]) {
			t.Fatalf("source weight is not the selected file's actual length: %d", got)
		}
	}
	if len(seen) != 2 {
		t.Fatal("two internal sources selected the same file")
	}

	// Desktop starts accepting requests before its torrent client is ready.
	ready := make(chan struct{})
	torrentReadyMu.Lock()
	previousReady := torrentReadyCh
	torrentReadyCh = ready
	torrentReadyMu.Unlock()
	defer func() {
		torrentReadyMu.Lock()
		torrentReadyCh = previousReady
		torrentReadyMu.Unlock()
	}()
	swarmMu.Lock()
	torrentClient = nil
	swarmMu.Unlock()
	directSeen := make(chan struct{}, 1)
	completed := make(chan []string, 1)
	go func() {
		completed <- expandMediaSources(ctx, []string{"https://example.invalid/episode.mp4", magnet}, 77, func(id string) {
			if resolveMediaSource(id).DirectURL != "" {
				directSeen <- struct{}{}
			}
		})
	}()
	select {
	case <-directSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("direct source was blocked by torrent initialization")
	}
	select {
	case <-completed:
		t.Fatal("torrent discovery completed before client initialization")
	default:
	}
	swarmMu.Lock()
	torrentClient = client
	swarmMu.Unlock()
	close(ready)
	select {
	case got := <-completed:
		found := 0
		for _, id := range got {
			if resolveMediaSource(id).Magnet == magnet {
				found++
			}
		}
		if found != 2 {
			t.Fatalf("torrent sources lost while client initialized: %v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("torrent discovery did not resume after client initialization")
	}
	conflicting := []ProviderSearchResult{{Magnet: magnet + "&so=0"}, {Magnet: magnet + "&so=2"}}
	_, _, _, conflicts := reconcilePlaybackSearch(nil, conflicting)
	inspection := inspectableConflictingMagnets(nil, conflicting, conflicts)
	inspected := expandMediaSources(ctx, inspection, 77)
	recovered := 0
	for _, id := range inspected {
		if len(inspection) != 1 || resolveMediaSource(id).Magnet != inspection[0] {
			continue
		}
		file, err := selectSourceVideo(ctx, tor.Files(), id)
		if err != nil || !strings.Contains(file.DisplayPath(), "S01E03") {
			t.Fatalf("inspection selected a different episode: %v %v", file, err)
		}
		recovered++
	}
	if recovered != 2 {
		t.Fatalf("torrent inspection did not recover the matching versions: %v", inspected)
	}
	wrongIndex := -1
	for index, file := range tor.Files() {
		if strings.Contains(file.DisplayPath(), "S01E04") {
			wrongIndex = index
		}
	}
	if wrongIndex < 0 {
		t.Fatal("fixture has no wrong-episode file")
	}
	cachedAlternative := inspectUnverifiedCachedMagnets([]string{fmt.Sprintf("%s&so=%d", magnet, wrongIndex)})
	inspected = expandMediaSources(ctx, cachedAlternative, 77)
	inspectedCount := 0
	for _, id := range inspected {
		source := resolveMediaSource(id)
		if len(cachedAlternative) != 1 || source.Magnet != cachedAlternative[0] {
			continue
		}
		inspectedCount++
		if source.ExplicitSelection || !strings.Contains(source.FilePath, "S01E03") {
			t.Fatalf("unverified cached file selection influenced the player: %+v", source)
		}
	}
	if inspectedCount != 2 {
		t.Fatalf("unverified history did not inspect episode files: %v", inspected)
	}
	conflictingIndex := -1
	for index, file := range tor.Files() {
		if strings.Contains(file.DisplayPath(), "S01E03 Episode 04") {
			conflictingIndex = index
		}
	}
	if conflictingIndex < 0 {
		t.Fatal("fixture has no contradictory filename")
	}
	conflictingMagnet := fmt.Sprintf("%s&so=%d", magnet, conflictingIndex)
	for _, id := range expandMediaSources(ctx, []string{conflictingMagnet}, 77) {
		if source := resolveMediaSource(id); source.Magnet == conflictingMagnet {
			t.Fatalf("provider-selected file with contradictory numbering accepted: %+v", source)
		}
	}
	wrongFolderIndex := -1
	for index, file := range tor.Files() {
		if strings.Contains(file.DisplayPath(), "Season 2") {
			wrongFolderIndex = index
		}
	}
	if wrongFolderIndex < 0 {
		t.Fatal("fixture has no different-season directory")
	}
	wrongFolderMagnet := fmt.Sprintf("%s&so=%d", magnet, wrongFolderIndex)
	for _, id := range expandMediaSources(ctx, []string{wrongFolderMagnet}, 77) {
		if source := resolveMediaSource(id); source.Magnet == wrongFolderMagnet {
			t.Fatalf("provider-selected file in different season accepted: %+v", source)
		}
	}
	wanted := episodeContext{Season: 1, Episode: 4, AbsoluteEpisode: 16, MappedSeason: 2, MappedEpisode: 4, SeasonUnverified: true,
		CurrentTitles: []string{"Quanzhi Gaoshou 2"}, RelatedTitles: []string{"Quanzhi Gaoshou"}}
	tkaCtx := context.WithValue(context.Background(), episodeContextKey{}, wanted)
	matches := matchingTorrentVideos(tkaCtx, tor.Files())
	if len(matches) != 1 || !strings.Contains(matches[0].DisplayPath(), "Quanzhi Gaoshou 2 - 04") {
		t.Fatalf("episode selection mixed the previous work with the continuation: %v", matches)
	}
	previousIndex := -1
	for index, file := range tor.Files() {
		if strings.Contains(file.DisplayPath(), "Quanzhi Gaoshou - 04") {
			previousIndex = index
		}
	}
	if previousIndex < 0 {
		t.Fatal("fixture has no previous-work episode")
	}
	previousMagnet := fmt.Sprintf("%s&so=%d", magnet, previousIndex)
	for _, id := range expandMediaSources(tkaCtx, []string{previousMagnet}, 77) {
		if source := resolveMediaSource(id); source.Magnet == previousMagnet {
			t.Fatalf("explicit selection of the previous work was accepted: %+v", source)
		}
	}
}

func TestTorrentMetadataRestoresOnlySelectionFreeQuarantinedHistory(t *testing.T) {
	dataDir := t.TempDir()
	batch := filepath.Join(dataDir, "batch")
	if err := os.Mkdir(batch, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Show S01E02.mkv", "Show S01E03.mkv"} {
		if err := os.WriteFile(filepath.Join(batch, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(batch); err != nil {
		t.Fatal(err)
	}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: encoded}
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir, cfg.ListenPort = dataDir, 0
	cfg.NoDHT, cfg.DisableTrackers, cfg.DisablePEX = true, true, true
	cfg.DisableTCP, cfg.DisableUTP, cfg.NoDefaultPortForwarding = true, true, true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.AddTorrent(&mi); err != nil {
		t.Fatal(err)
	}
	storageDir := t.TempDir()
	storage := &episodeStorageManager{entries: map[string]*episodeIndexEntry{}}
	storage.init(storageDir)
	oldStorage := globalEpisodeStorage
	globalEpisodeStorage = storage
	swarmMu.Lock()
	oldClient, oldGeneration, oldLinks := torrentClient, playbackGeneration, activeLinks
	torrentClient, playbackGeneration = client, 78
	swarmMu.Unlock()
	mediaSourceMu.Lock()
	oldSources := mediaSources
	mediaSources = map[string]mediaSource{}
	mediaSourceMu.Unlock()
	defer func() {
		globalEpisodeStorage = oldStorage
		swarmMu.Lock()
		torrentClient, playbackGeneration, activeLinks = oldClient, oldGeneration, oldLinks
		swarmMu.Unlock()
		mediaSourceMu.Lock()
		mediaSources = oldSources
		mediaSourceMu.Unlock()
	}()
	key := "account-scoped-episode"
	hash := mi.HashInfoBytes().HexString()
	magnet := "magnet:?xt=urn:btih:" + hash
	old := magnet + "&so=0"
	storage.recordMagnets(key, "Show", "work", 1, 3, "episode", []string{old})
	storage.quarantineEpisodeHashes(key, []string{hash})
	ctx := context.WithValue(context.Background(), episodeContextKey{}, episodeContext{Episode: 3, Season: 1})
	ctx = context.WithValue(ctx, episodeCacheContextKey{}, key)
	if ids := expandMediaSources(ctx, []string{magnet}, 78); len(ids) != 1 {
		t.Fatalf("expected one episode file: %v", ids)
	}
	storage.recordPreferredMagnet(key, old, "Show S01E02.mkv")
	reloaded := &episodeStorageManager{entries: map[string]*episodeIndexEntry{}}
	reloaded.init(storageDir)
	ordered, _, _, ok := reloaded.orderedMagnetsForEpisode(key)
	if !ok || len(ordered) != 1 || ordered[0] != magnet {
		t.Fatalf("metadata-verified batch not recovered safely: %v", ordered)
	}
}
