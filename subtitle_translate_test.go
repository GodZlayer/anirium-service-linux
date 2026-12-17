package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTranslateWebVTTPreservesTimestampsAndCaches(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = r.ParseForm()
		q := r.FormValue("q")
		out := strings.ReplaceAll(q, "Hello world", "Olá mundo")
		out = strings.ReplaceAll(out, "Good morning", "Bom dia")
		payload := []any{[]any{[]any{out, q}}}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	prevURL := subTranslateBaseURL
	prevClient := subTranslateClient
	subTranslateBaseURL = srv.URL
	subTranslateClient = srv.Client()
	defer func() {
		subTranslateBaseURL = prevURL
		subTranslateClient = prevClient
	}()

	input := "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nHello world\n\n00:00:04.000 --> 00:00:06.000\nGood morning"
	got, cached, err := translateWebVTT(context.Background(), input, "pt-BR")
	if err != nil {
		t.Fatalf("translateWebVTT failed: %v", err)
	}
	if cached {
		t.Fatal("first call should not be cached")
	}
	if !strings.Contains(got, "00:00:01.000 --> 00:00:03.000\nOlá mundo") || !strings.Contains(got, "00:00:04.000 --> 00:00:06.000\nBom dia") {
		t.Fatalf("unexpected translated VTT:\n%s", got)
	}

	got2, cached2, err := translateWebVTT(context.Background(), input, "pt-BR")
	if err != nil || !cached2 || got2 != got || calls != 1 {
		t.Fatalf("expected cached hit with 1 upstream call, got cached=%v calls=%d err=%v", cached2, calls, err)
	}
}

func TestParseTranslatedTrackIDAndNormalizeLang(t *testing.T) {
	lang, base, ok := parseTranslatedTrackID("translated-por:subtitle-1-0-2")
	if !ok || lang != "pt" || base != "subtitle-1-0-2" {
		t.Fatalf("unexpected parse result: ok=%v lang=%q base=%q", ok, lang, base)
	}

	lang, base, ok = parseTranslatedTrackID("translated-spa:sub-99")
	if !ok || lang != "es" || base != "sub-99" {
		t.Fatalf("unexpected spa parse result: ok=%v lang=%q base=%q", ok, lang, base)
	}

	lang, base, ok = parseTranslatedTrackID("translated-zho:sub-1")
	if !ok || lang != "zh-CN" || base != "sub-1" {
		t.Fatalf("unexpected zho parse result: ok=%v lang=%q base=%q", ok, lang, base)
	}

	if got := unwrapTranslatedTrackID("translated-jpn:subtitle-0"); got != "subtitle-0" {
		t.Fatalf("expected subtitle-0, got %q", got)
	}
	if got := unwrapTranslatedTrackID("subtitle-0"); got != "subtitle-0" {
		t.Fatalf("expected unchanged subtitle-0, got %q", got)
	}
}

func TestTranslateWebVTTSubdividesOnSeparatorMismatch(t *testing.T) {
	prevURL := subTranslateBaseURL
	prevClient := subTranslateClient
	subTranslateMu.Lock()
	subTranslateMem = map[string]string{}
	subTranslateMu.Unlock()
	defer func() {
		subTranslateBaseURL = prevURL
		subTranslateClient = prevClient
	}()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.FormValue("q")
		// Simulate mangled separator when batch has multiple cues
		if strings.Contains(q, "@@@ANIRIUM_SEP@@@") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[[["corrupted single block","src"]]]`))
			return
		}
		translated := "PT:" + strings.TrimSpace(q)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[[["` + translated + `","src"]]]`))
	}))
	defer srv.Close()

	subTranslateBaseURL = srv.URL
	subTranslateClient = srv.Client()

	input := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHello\n\n00:00:03.000 --> 00:00:04.000\nWorld"
	got, cached, err := translateWebVTT(context.Background(), input, "por")
	if err != nil {
		t.Fatalf("expected fallback subdivision to succeed, got err: %v", err)
	}
	if cached {
		t.Fatalf("expected uncached result")
	}
	if !strings.Contains(got, "PT:Hello") || !strings.Contains(got, "PT:World") {
		t.Fatalf("expected both cues translated via subdivision, got:\n%s", got)
	}
}

func TestTranslateWebVTTFallsBackToMyMemoryOn429AndCachesCues(t *testing.T) {
	prevBase := subTranslateBaseURL
	prevMM := subTranslateMyMemoryURL
	prevClient := subTranslateClient
	subTranslateMu.Lock()
	subTranslateMem = map[string]string{}
	subTranslateCueMem = map[string]string{}
	subTranslateMu.Unlock()
	subTranslateThrottleMu.Lock()
	subTranslateGoogleCooldownUntil = time.Time{}
	subTranslateThrottleMu.Unlock()
	defer func() {
		subTranslateBaseURL = prevBase
		subTranslateMyMemoryURL = prevMM
		subTranslateClient = prevClient
		subTranslateThrottleMu.Lock()
		subTranslateGoogleCooldownUntil = time.Time{}
		subTranslateThrottleMu.Unlock()
	}()

	googleCalls := 0
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		googleCalls++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer googleSrv.Close()

	mmCalls := 0
	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mmCalls++
		q := r.URL.Query().Get("q")
		out := strings.ReplaceAll(q, "First line", "Primeira linha")
		out = strings.ReplaceAll(out, "Second line", "Segunda linha")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"responseStatus": 200,
			"responseData":   map[string]any{"translatedText": out},
		})
	}))
	defer mmSrv.Close()

	subTranslateBaseURL = googleSrv.URL
	subTranslateMyMemoryURL = mmSrv.URL
	subTranslateClient = googleSrv.Client()

	vtt1 := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nFirst line"
	got1, _, err := translateWebVTT(context.Background(), vtt1, "por")
	if err != nil {
		t.Fatalf("expected MyMemory fallback to succeed, got err: %v", err)
	}
	if !strings.Contains(got1, "Primeira linha") {
		t.Fatalf("expected translated cue from MyMemory, got:\n%s", got1)
	}
	if googleCalls != 1 || mmCalls != 1 {
		t.Fatalf("expected 1 google call and 1 mymemory call, got google=%d mm=%d", googleCalls, mmCalls)
	}

	// Overlapping VTT with already-translated "First line" + new "Second line"
	vtt2 := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nFirst line\n\n00:00:03.000 --> 00:00:04.000\nSecond line"
	got2, _, err := translateWebVTT(context.Background(), vtt2, "por")
	if err != nil {
		t.Fatalf("expected second VTT to succeed, got err: %v", err)
	}
	if !strings.Contains(got2, "Primeira linha") || !strings.Contains(got2, "Segunda linha") {
		t.Fatalf("expected both cues translated, got:\n%s", got2)
	}
	// Google should be skipped due to cooldown
	if googleCalls != 1 {
		t.Fatalf("expected google cooldown to skip second call, got googleCalls=%d", googleCalls)
	}
}

func TestTranslateWebVTTGroupsBy30sWindowAndStopsWhenDeselected(t *testing.T) {
	prevBase := subTranslateBaseURL
	prevClient := subTranslateClient
	subTranslateMu.Lock()
	subTranslateMem = map[string]string{}
	subTranslateCueMem = map[string]string{}
	subTranslateMu.Unlock()
	subTranslateThrottleMu.Lock()
	subTranslateGoogleCooldownUntil = time.Time{}
	subTranslateMyMemoryCooldownUntil = time.Time{}
	subTranslateThrottleMu.Unlock()
	defer func() {
		subTranslateBaseURL = prevBase
		subTranslateClient = prevClient
	}()

	batches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batches++
		_ = r.ParseForm()
		q := r.FormValue("q")
		out := strings.ReplaceAll(q, "Line A", "Linha A")
		out = strings.ReplaceAll(out, "Line B", "Linha B")
		out = strings.ReplaceAll(out, "Line C", "Linha C")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]any{[]any{[]any{out, q}}})
	}))
	defer srv.Close()

	subTranslateBaseURL = srv.URL
	subTranslateClient = srv.Client()

	// Two cues in the first 30s window (00:05 and 00:25), one cue in the second 30s window (00:35)
	input := "WEBVTT\n\n00:00:05.000 --> 00:00:07.000\nLine A\n\n00:00:25.000 --> 00:00:27.000\nLine B\n\n00:00:35.000 --> 00:00:37.000\nLine C"
	activeCalls := 0
	got, _, err := translateWebVTTWithGuard(context.Background(), input, "pt-BR", func() bool {
		activeCalls++
		return activeCalls == 1 // Deselected after first 30s window
	})
	if err != context.Canceled {
		t.Fatalf("expected context.Canceled after deselection, got %v", err)
	}
	if batches != 1 {
		t.Fatalf("expected exactly 1 upstream batch for the first 30s window, got %d", batches)
	}
	if !strings.Contains(got, "Linha A") || !strings.Contains(got, "Linha B") {
		t.Fatalf("expected first 30s window cues translated, got:\n%s", got)
	}
	if strings.Contains(got, "Linha C") {
		t.Fatalf("expected second 30s window cue NOT translated after deselection, got:\n%s", got)
	}
}

func TestMultiTranslatorPoolRoundRobinsAndBypassesRateLimitedProviders(t *testing.T) {
	prevClient := subTranslateClient
	prevPool := subTranslateTestPool
	subTranslateMu.Lock()
	subTranslateMem = map[string]string{}
	subTranslateCueMem = map[string]string{}
	subTranslateMu.Unlock()
	subTranslateRRCursor.Store(0)
	defer func() {
		subTranslateClient = prevClient
		subTranslateTestPool = prevPool
	}()

	var callsA, callsB, callsC int
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsA++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsB++
		_ = r.ParseForm()
		texts := r.Form["text"]
		out := make([]string, len(texts))
		for i, line := range texts {
			out[i] = "B:" + line
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "text": out})
	}))
	defer srvB.Close()

	srvC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsC++
		_ = r.ParseForm()
		q := r.FormValue("q")
		parts := subTranslateSepRe.Split(q, -1)
		for i := range parts {
			parts[i] = "C:" + strings.TrimSpace(parts[i])
		}
		joined := strings.Join(parts, "\n@@@ANIRIUM_SEP@@@\n")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]any{[]any{[]any{joined, q}}})
	}))
	defer srvC.Close()

	subTranslateClient = srvB.Client()
	subTranslateTestPool = []*subtitleTranslatorProvider{
		{Name: "rate-limited-a", Kind: "google_at", Endpoint: srvA.URL},
		{Name: "yandex-b", Kind: "yandex", Endpoint: srvB.URL},
		{Name: "google-at-c", Kind: "google_at", Endpoint: srvC.URL},
	}

	input := strings.Join([]string{
		"WEBVTT",
		"00:00:02.000 --> 00:00:04.000\nFirst cue",
		"00:00:35.000 --> 00:00:37.000\nSecond cue",
		"00:01:05.000 --> 00:01:07.000\nThird cue",
		"00:01:35.000 --> 00:01:37.000\nFourth cue",
	}, "\n\n")

	got, _, err := translateWebVTT(context.Background(), input, "pt-BR")
	if err != nil {
		t.Fatalf("multi-translator pool failed: %v", err)
	}
	for _, want := range []string{"First cue", "Second cue", "Third cue", "Fourth cue"} {
		if !strings.Contains(got, "B:"+want) && !strings.Contains(got, "C:"+want) {
			t.Fatalf("expected cue %q translated by B or C, got:\n%s", want, got)
		}
	}
	if callsA == 0 || callsA > 2 {
		t.Fatalf("expected rate-limited provider A to be cooled down quickly, got callsA=%d", callsA)
	}
	if callsB == 0 || callsC == 0 {
		t.Fatalf("expected round-robin load balancing across B and C, got callsB=%d callsC=%d", callsB, callsC)
	}
}
