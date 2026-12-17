package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// partyPeerAuthorizer is supplied by the room admission layer. A credential is
// valid only for the authenticated member and room returned by that layer.
type partyPeerAuthorizer func(credential string) (memberID string, allowed bool)

type partyWireDelta struct {
	Kind            string   `json:"kind"`
	EpisodeID       string   `json:"episodeId,omitempty"`
	Position        *float64 `json:"position,omitempty"`
	Playing         *bool    `json:"playing,omitempty"`
	Text            string   `json:"text,omitempty"`
	MemberID        string   `json:"memberId,omitempty"`
	Revision        uint64   `json:"revision,omitempty"`
	Phase           string   `json:"phase,omitempty"`
	BufferedSeconds *float64 `json:"bufferedSeconds,omitempty"`
}

type partyPeer struct {
	conn            *websocket.Conn
	memberID        string
	bufferedSeconds float64
	mu              sync.Mutex
}

type partyTransport struct {
	mu        sync.Mutex
	deltaMu   sync.Mutex
	leaderID  string
	public    bool
	authorize partyPeerAuthorizer
	peers     map[*partyPeer]struct{}
	revoked   map[string]struct{}
	closed    bool
	timeline  partyTimeline
	revision  uint64
}

func newPartyTransport(leaderID string, public bool, authorize partyPeerAuthorizer) *partyTransport {
	return &partyTransport{leaderID: leaderID, public: public, authorize: authorize, peers: make(map[*partyPeer]struct{}), revoked: make(map[string]struct{}), timeline: partyTimeline{public: public, leaderID: leaderID, phase: "waiting"}}
}

func newPublicPartyTransport(episodeID string, launchAt time.Time, overtime time.Duration, authorize partyPeerAuthorizer) (*partyTransport, error) {
	if strings.TrimSpace(episodeID) == "" {
		return nil, errPartyControlDenied
	}
	timeline, err := newPartyTimeline("", true, launchAt, overtime)
	if err != nil {
		return nil, err
	}
	timeline.episodeID = episodeID
	p := newPartyTransport("", true, authorize)
	p.timeline = timeline
	return p, nil
}

// runPublicClock is tied to the room coordinator's context; cancellation ends
// the room and releases connections. No playback data is sent to the site.
func (p *partyTransport) runPublicClock(ctx context.Context, interval time.Duration) {
	if !p.public || interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer p.closeRoom()
	if p.advancePublicRoom(time.Now()) == "ended" {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if p.advancePublicRoom(now) == "ended" {
				return
			}
		}
	}
}

// advancePublicRoom is called by the room coordinator to evaluate connected peers.
// It emits only phase transitions; an ended session closes all connections.
func (p *partyTransport) advancePublicRoom(now time.Time) string {
	p.deltaMu.Lock()
	if !p.public {
		p.deltaMu.Unlock()
		return ""
	}
	p.mu.Lock()
	allReady := len(p.peers) > 0
	for peer := range p.peers {
		if peer.bufferedSeconds < 15 {
			allReady = false
			break
		}
	}
	p.mu.Unlock()
	previous := p.timeline.phase
	phase := p.timeline.advancePublic(now, allReady)
	if phase != previous {
		p.revision++
		playing, position := p.timeline.playing, p.timeline.positionAt(now)
		p.broadcastDelta(partyWireDelta{Kind: "sync", Phase: phase, EpisodeID: p.timeline.episodeID, Position: &position, Playing: &playing, Revision: p.revision})
	}
	p.deltaMu.Unlock()
	if phase == "ended" {
		p.closeRoom()
	}
	return phase
}

func (p *partyTransport) broadcastDelta(delta partyWireDelta) {
	p.mu.Lock()
	peers := make([]*partyPeer, 0, len(p.peers))
	for target := range p.peers {
		peers = append(peers, target)
	}
	p.mu.Unlock()
	for _, target := range peers {
		target.mu.Lock()
		_ = target.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := target.conn.WriteJSON(delta); err != nil {
			_ = target.conn.Close()
		}
		target.mu.Unlock()
	}
}

func (p *partyTransport) revokeMember(memberID string) {
	p.deltaMu.Lock()
	defer p.deltaMu.Unlock()
	p.mu.Lock()
	p.revoked[memberID] = struct{}{}
	for peer := range p.peers {
		if peer.memberID == memberID {
			_ = peer.conn.Close()
		}
	}
	p.mu.Unlock()
}

func (p *partyTransport) closeRoom() {
	p.deltaMu.Lock()
	defer p.deltaMu.Unlock()
	p.mu.Lock()
	p.closed = true
	for peer := range p.peers {
		_ = peer.conn.Close()
	}
	p.mu.Unlock()
	p.timeline = partyTimeline{phase: "ended"}
	p.revision = 0
}

func (p *partyTransport) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.authorize == nil || r.Header.Get("Origin") != "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	credential := strings.TrimPrefix(header, "Bearer ")
	memberID, allowed := p.authorize(credential)
	if !allowed || memberID == "" || credential == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	p.mu.Lock()
	_, revoked := p.revoked[memberID]
	closed := p.closed
	p.mu.Unlock()
	if revoked || closed {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	peer := &partyPeer{conn: conn, memberID: memberID}
	p.deltaMu.Lock()
	p.mu.Lock()
	_, revoked = p.revoked[memberID]
	if p.closed || revoked {
		p.mu.Unlock()
		p.deltaMu.Unlock()
		_ = conn.Close()
		return
	}
	p.peers[peer] = struct{}{}
	p.mu.Unlock()
	if p.revision > 0 {
		position, playing := p.timeline.positionAt(time.Now()), p.timeline.playing
		snapshot := partyWireDelta{Kind: "sync", EpisodeID: p.timeline.episodeID, Position: &position, Playing: &playing, MemberID: p.leaderID, Revision: p.revision, Phase: p.timeline.phase}
		peer.mu.Lock()
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		err = conn.WriteJSON(snapshot)
		peer.mu.Unlock()
	}
	p.deltaMu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.peers, peer)
		p.mu.Unlock()
		_ = conn.Close()
	}()
	if err != nil {
		return
	}
	conn.SetReadLimit(4096)
	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var delta partyWireDelta
		if json.Unmarshal(payload, &delta) != nil {
			continue
		}
		switch delta.Kind {
		case "chat":
			delta.Text = strings.TrimSpace(delta.Text)
			if delta.Text == "" || len([]rune(delta.Text)) > maxPartyChatChars {
				continue
			}
			delta = partyWireDelta{Kind: "chat", Text: delta.Text}
		case "sync":
			if p.public || memberID != p.leaderID {
				continue
			}
			delta = partyWireDelta{Kind: "sync", EpisodeID: delta.EpisodeID, Position: delta.Position, Playing: delta.Playing}
		case "ready":
			if delta.BufferedSeconds == nil || math.IsNaN(*delta.BufferedSeconds) || math.IsInf(*delta.BufferedSeconds, 0) || *delta.BufferedSeconds < 0 || *delta.BufferedSeconds > 7200 {
				continue
			}
			delta = partyWireDelta{Kind: "ready", BufferedSeconds: delta.BufferedSeconds}
		default:
			continue
		}
		delta.MemberID = memberID
		p.deltaMu.Lock()
		p.mu.Lock()
		_, revoked = p.revoked[memberID]
		closed = p.closed
		p.mu.Unlock()
		if revoked || closed {
			p.deltaMu.Unlock()
			return
		}
		if delta.Kind == "ready" {
			peer.bufferedSeconds = *delta.BufferedSeconds
		}
		if delta.Kind == "sync" {
			now := time.Now()
			episodeID, position, playing := p.timeline.episodeID, p.timeline.positionAt(now), p.timeline.playing
			if delta.EpisodeID != "" {
				episodeID = delta.EpisodeID
				if episodeID != p.timeline.episodeID {
					position = 0
				}
			}
			if delta.Position != nil {
				position = *delta.Position
			}
			if delta.Playing != nil {
				playing = *delta.Playing
			}
			if err := p.timeline.control(memberID, episodeID, position, playing, now); err != nil {
				p.deltaMu.Unlock()
				continue
			}
			p.revision++
			delta.Revision = p.revision
		} else {
			delta.Revision = 0
		}
		p.broadcastDelta(delta)
		p.deltaMu.Unlock()
	}
}
