package main

import (
	"errors"
	"math"
	"time"
)

var errPartyControlDenied = errors.New("watch party control denied")

type partyTimeline struct {
	public        bool
	leaderID      string
	episodeID     string
	position      float64
	playing       bool
	updatedAt     time.Time
	launchAt      time.Time
	syncUntil     time.Time
	overtimeUntil time.Time
	phase         string
}

// newPartyTimeline establishes a private leader-controlled session or a public
// premiere whose synchronization period starts at the scheduled launch time.
func newPartyTimeline(leaderID string, public bool, launchAt time.Time, overtime time.Duration) (partyTimeline, error) {
	if public {
		if launchAt.IsZero() || overtime <= 0 {
			return partyTimeline{}, errPartyControlDenied
		}
		syncUntil := launchAt.Add(5 * time.Minute)
		return partyTimeline{public: true, launchAt: launchAt, syncUntil: syncUntil, overtimeUntil: syncUntil.Add(overtime), phase: "waiting"}, nil
	}
	if leaderID == "" {
		return partyTimeline{}, errPartyControlDenied
	}
	return partyTimeline{leaderID: leaderID, phase: "waiting"}, nil
}

func (p *partyTimeline) control(actorID, episodeID string, position float64, playing bool, now time.Time) error {
	if p.public || actorID == "" || actorID != p.leaderID || episodeID == "" || position < 0 || math.IsNaN(position) || math.IsInf(position, 0) || now.IsZero() {
		return errPartyControlDenied
	}
	p.episodeID, p.position, p.playing, p.updatedAt, p.phase = episodeID, position, playing, now, "playing"
	return nil
}

func (p *partyTimeline) positionAt(now time.Time) float64 {
	if !p.playing || now.Before(p.updatedAt) {
		return p.position
	}
	return p.position + now.Sub(p.updatedAt).Seconds()
}

// advancePublic waits for the entire initial sync interval, then extends it
// while participants are unready. Timeout ends the session instead of starting
// unsynchronized playback. Caller owns membership and readiness validation.
func (p *partyTimeline) advancePublic(now time.Time, allReady bool) string {
	if !p.public || p.phase == "ended" || p.phase == "playing" {
		return p.phase
	}
	if now.Before(p.launchAt) {
		p.phase = "waiting"
	} else if now.Before(p.syncUntil) {
		p.phase = "stabilizing"
	} else if !now.Before(p.overtimeUntil) {
		p.phase = "ended"
	} else if allReady {
		p.phase, p.playing, p.updatedAt = "playing", true, now
	} else {
		p.phase = "overtime"
	}
	return p.phase
}
