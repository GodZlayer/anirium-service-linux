package main

import (
	"context"
	"fmt"
	"sync"

	"github.com/anacrolix/torrent"
)

// torrentOpMu serializes torrent.Client AddMagnet/Drop calls without holding
// swarmMu across blocking anacrolix/torrent internal locks.
var torrentOpMu sync.Mutex

// Serialize opening against torrent dropping without holding swarmMu across
// client.AddMagnet.
func addPlaybackTorrent(ctx context.Context, client *torrent.Client, magnet string) (*torrent.Torrent, error) {
	if !waitTorrentClientReady(ctx) {
		return nil, ctx.Err()
	}
	if client == nil {
		swarmMu.RLock()
		client = torrentClient
		swarmMu.RUnlock()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, fmt.Errorf("torrent client unavailable")
	}
	torrentOpMu.Lock()
	defer torrentOpMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return client.AddMagnet(magnet)
}
