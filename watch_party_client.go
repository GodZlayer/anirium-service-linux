package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type partyClient struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

type partyClientState struct {
	RoomID    string  `json:"roomId"`
	EpisodeID string  `json:"episodeId"`
	Position  float64 `json:"positionSeconds"`
	Playing   bool    `json:"isPlaying"`
	Phase     string  `json:"phase"`
	Revision  uint64  `json:"revision"`
}

// applySync merges partial deltas while rejecting duplicate and stale updates.
func (s *partyClientState) applySync(delta partyWireDelta) bool {
	if delta.Kind != "sync" || delta.Revision == 0 || delta.Revision <= s.Revision {
		return false
	}
	if delta.EpisodeID != "" {
		s.EpisodeID = delta.EpisodeID
	}
	if delta.Position != nil {
		s.Position = *delta.Position
	}
	if delta.Playing != nil {
		s.Playing = *delta.Playing
	}
	if delta.Phase != "" {
		s.Phase = delta.Phase
	}
	s.Revision = delta.Revision
	return true
}

// forwardEvents delivers room traffic to the local player WebSocket. The
// callback is injectable so the network-to-player contract can be tested.
func (c *partyClient) forwardEvents(ctx context.Context, roomID string, emit func(string, any)) error {
	if roomID == "" || emit == nil {
		return errors.New("invalid party event target")
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = c.close()
		case <-done:
		}
	}()
	state := partyClientState{RoomID: roomID}
	for {
		delta, err := c.receive()
		if err != nil {
			return err
		}
		switch delta.Kind {
		case "sync":
			if state.applySync(delta) {
				emit("party_delta", state)
			}
		case "chat", "ready":
			emit("party_"+delta.Kind, delta)
		}
	}
}

// Remote connections require TLS so room credentials and chat remain private.
// Plain WebSocket is permitted only on loopback for local integration tests.
func connectPartyPeer(ctx context.Context, endpoint, credential string, fingerprints ...string) (*partyClient, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Fragment != "" || u.RawQuery != "" || credential == "" {
		return nil, errors.New("invalid party endpoint")
	}
	if u.Scheme != "wss" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "ws" || ip == nil || !ip.IsLoopback() {
			return nil, errors.New("party endpoint requires TLS")
		}
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 10 * time.Second
	if u.Scheme == "wss" {
		if len(fingerprints) != 1 {
			return nil, errors.New("missing party certificate fingerprint")
		}
		expected, err := hex.DecodeString(fingerprints[0])
		if err != nil || len(expected) != sha256.Size {
			return nil, errors.New("invalid party certificate fingerprint")
		}
		dialer.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Peer certificates are ephemeral; the authenticated room advertisement
			// supplies the exact certificate hash instead of a public CA chain.
			InsecureSkipVerify: true,
			VerifyConnection: func(state tls.ConnectionState) error {
				if len(state.PeerCertificates) == 0 {
					return errors.New("missing party certificate")
				}
				actual := sha256.Sum256(state.PeerCertificates[0].Raw)
				if subtle.ConstantTimeCompare(actual[:], expected) != 1 {
					return errors.New("party certificate mismatch")
				}
				return nil
			},
		}
	}
	header := http.Header{"Authorization": {"Bearer " + credential}}
	conn, response, err := dialer.DialContext(ctx, endpoint, header)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(4096)
	return &partyClient{conn: conn}, nil
}

func (c *partyClient) send(delta partyWireDelta) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return c.conn.WriteJSON(delta)
}

func (c *partyClient) receive() (partyWireDelta, error) {
	var delta partyWireDelta
	err := c.conn.ReadJSON(&delta)
	return delta, err
}

func (c *partyClient) close() error {
	return c.conn.Close()
}
