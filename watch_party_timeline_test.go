package main

import (
	"math"
	"testing"
	"time"
)

func TestPrivatePartyTimelineOnlyLeaderCanControl(t *testing.T) {
	now := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	party, err := newPartyTimeline("leader", false, time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := party.control("guest", "ep1", 10, true, now); err == nil {
		t.Fatal("guest controlled the timeline")
	}
	if err := party.control("leader", "ep1", math.NaN(), true, now); err == nil {
		t.Fatal("invalid position accepted")
	}
	if err := party.control("leader", "ep1", 10, true, now); err != nil {
		t.Fatal(err)
	}
	if got := party.positionAt(now.Add(3 * time.Second)); got != 13 {
		t.Fatalf("playing position = %v", got)
	}
	if err := party.control("leader", "ep1", 13, false, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := party.positionAt(now.Add(10 * time.Second)); got != 13 {
		t.Fatalf("paused position = %v", got)
	}
}

func TestPublicPartyWaitsForLaunchAndReadiness(t *testing.T) {
	launch := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	party, err := newPartyTimeline("", true, launch, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := party.control("anyone", "ep1", 0, true, launch); err == nil {
		t.Fatal("public session accepted a leader control")
	}
	checks := []struct {
		at    time.Time
		ready bool
		phase string
	}{
		{launch.Add(-time.Second), false, "waiting"},
		{launch, true, "stabilizing"},
		{launch.Add(5 * time.Minute), false, "overtime"},
		{launch.Add(6 * time.Minute), true, "playing"},
	}
	for _, check := range checks {
		if got := party.advancePublic(check.at, check.ready); got != check.phase {
			t.Fatalf("at %v: got %q, want %q", check.at, got, check.phase)
		}
	}
	if got := party.positionAt(launch.Add(6*time.Minute + 5*time.Second)); got != 5 {
		t.Fatalf("public position = %v", got)
	}
}

func TestPublicPartyTimeoutDoesNotStartUnreadySession(t *testing.T) {
	launch := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	party, err := newPartyTimeline("", true, launch, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got := party.advancePublic(launch.Add(10*time.Minute), false); got != "ended" {
		t.Fatalf("phase = %q", got)
	}
	if got := party.advancePublic(launch.Add(11*time.Minute), true); got != "ended" {
		t.Fatalf("ended party restarted: %q", got)
	}
}
