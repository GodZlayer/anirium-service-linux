package main

import (
	"context"
	"math"
	"strings"
	"time"
)

func (c *wsClient) stopPartySession() {
	c.partySeq.Add(1)
	c.stateMu.Lock()
	cancel := c.partyCancel
	c.partyCancel = nil
	c.partyPeer = nil
	c.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// connectPartySession forwards only to the local WebSocket that requested the
// connection; its service token must first be verified for the given room.
func (c *wsClient) connectPartySession(cmd map[string]interface{}, seq uint64) {
	roomID, _ := cmd["roomId"].(string)
	serviceToken, _ := cmd["serviceToken"].(string)
	deviceID, _ := cmd["deviceId"].(string)
	endpoint, _ := cmd["endpoint"].(string)
	credential, _ := cmd["credential"].(string)
	fingerprint, _ := cmd["fingerprint"].(string)
	roomID = strings.ToUpper(strings.TrimSpace(roomID))
	if c.ctx == nil || roomID == "" {
		c.sendEvent("party_connection", map[string]interface{}{"connected": false})
		return
	}
	verifyCtx, cancelVerify := context.WithTimeout(c.ctx, 15*time.Second)
	_, err := verifyPartyMembership(verifyCtx, coreAuthorizationClient, configuredCoreURL(), roomID, serviceToken, deviceID)
	cancelVerify()
	if err != nil {
		c.sendEvent("party_connection", map[string]interface{}{"connected": false})
		return
	}
	discoveryCtx, cancelDiscovery := context.WithTimeout(c.ctx, 15*time.Second)
	err = verifyPartyServiceAdvertisement(discoveryCtx, coreAuthorizationClient, configuredCoreURL(), roomID, serviceToken, deviceID, endpoint, fingerprint)
	cancelDiscovery()
	if err != nil {
		c.sendEvent("party_connection", map[string]interface{}{"connected": false})
		return
	}
	peerCtx, cancel := context.WithCancel(c.ctx)
	peer, err := connectPartyPeer(peerCtx, endpoint, credential, fingerprint)
	if err != nil {
		cancel()
		c.sendEvent("party_connection", map[string]interface{}{"connected": false})
		return
	}
	c.stateMu.Lock()
	if c.partySeq.Load() != seq || c.ctx.Err() != nil {
		c.stateMu.Unlock()
		_ = peer.close()
		cancel()
		return
	}
	previous := c.partyCancel
	c.partyCancel = cancel
	c.partyPeer = peer
	c.stateMu.Unlock()
	if previous != nil {
		previous()
	}
	c.sendEvent("party_connection", map[string]interface{}{"roomId": roomID, "connected": true})
	_ = peer.forwardEvents(peerCtx, roomID, func(event string, payload any) { c.sendEvent(event, payload) })
	_ = peer.close()
	cancel()
	c.stateMu.Lock()
	if c.partyPeer == peer {
		c.partyPeer = nil
		c.partyCancel = nil
	}
	c.stateMu.Unlock()
	if c.partySeq.Load() == seq {
		c.sendEvent("party_connection", map[string]interface{}{"roomId": roomID, "connected": false})
	}
}

func (c *wsClient) sendPartyDelta(cmd map[string]interface{}) {
	kind, _ := cmd["kind"].(string)
	delta := partyWireDelta{Kind: kind}
	switch kind {
	case "chat":
		delta.Text, _ = cmd["text"].(string)
		delta.Text = strings.TrimSpace(delta.Text)
		if delta.Text == "" || len([]rune(delta.Text)) > maxPartyChatChars {
			return
		}
	case "ready":
		buffer, ok := cmd["bufferedSeconds"].(float64)
		if !ok || math.IsNaN(buffer) || math.IsInf(buffer, 0) || buffer < 0 || buffer > 7200 {
			return
		}
		delta.BufferedSeconds = &buffer
	case "sync":
		delta.EpisodeID, _ = cmd["episodeId"].(string)
		if position, ok := cmd["position"].(float64); ok {
			if math.IsNaN(position) || math.IsInf(position, 0) || position < 0 {
				return
			}
			delta.Position = &position
		}
		if playing, ok := cmd["playing"].(bool); ok {
			delta.Playing = &playing
		}
		if delta.EpisodeID == "" && delta.Position == nil && delta.Playing == nil {
			return
		}
	default:
		return
	}
	c.stateMu.RLock()
	peer := c.partyPeer
	c.stateMu.RUnlock()
	if peer != nil {
		_ = peer.send(delta)
	}
}
