package main

import (
	"reflect"
	"testing"
)

func TestServiceUIDictionaryCoversAllSiteLocalesCompletely(t *testing.T) {
	expectedLocales := []string{"pt-BR", "en-US", "ja-JP", "es-ES", "fr-FR", "de-DE"}
	for _, locale := range expectedLocales {
		s, ok := serviceUIDictionary[locale]
		if !ok {
			t.Fatalf("missing locale %q in serviceUIDictionary", locale)
		}
		v := reflect.ValueOf(s)
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).Kind() == reflect.String && v.Field(i).String() == "" {
				t.Errorf("locale %q has empty string field %s", locale, typ.Field(i).Name)
			}
		}
	}
}

func TestNormalizeServiceLocale(t *testing.T) {
	cases := map[string]string{
		"":        "en-US",
		"pt-BR":   "pt-BR",
		"pt_br":   "pt-BR",
		"pt":      "pt-BR",
		"en":      "en-US",
		"ja":      "ja-JP",
		"ja-JP":   "ja-JP",
		"es-MX":   "es-ES",
		"fr":      "fr-FR",
		"de-AT":   "de-DE",
		"unknown": "en-US",
	}
	for input, want := range cases {
		if got := normalizeServiceLocale(input); got != want {
			t.Errorf("normalizeServiceLocale(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestServiceUIDeltaDigestChangesWhenLinkContentChanges(t *testing.T) {
	first := ServiceUIDelta{ActiveLinks: []string{"first"}}
	second := ServiceUIDelta{ActiveLinks: []string{"second"}}

	if first.Digest() == second.Digest() {
		t.Fatal("expected different link contents to produce different digests")
	}
}

func TestServiceUIDeltaResolvesLocalizedStateAndDigestChangesOnLocale(t *testing.T) {
	oldLocale := currentActiveLocale
	oldState := currentActiveState
	oldTitle := currentActiveTitle
	oldDuration := currentMixDuration
	t.Cleanup(func() {
		swarmMu.Lock()
		currentActiveLocale = oldLocale
		currentActiveState = oldState
		currentActiveTitle = oldTitle
		currentMixDuration = oldDuration
		swarmMu.Unlock()
	})

	setServiceLocale("ja-JP")
	swarmMu.Lock()
	currentActiveState = serviceStateIdle
	currentActiveTitle = ""
	currentMixDuration = serviceMixDurationCompatible
	swarmMu.Unlock()

	deltaJP := snapshotServiceUIDelta()
	uiJP := serviceUIStringsForLocale(deltaJP.Locale)
	if deltaJP.Locale != "ja-JP" {
		t.Fatalf("expected ja-JP locale, got %q", deltaJP.Locale)
	}
	if got := deltaJP.ResolvedActiveTitle(uiJP); got != uiJP.StateIdle {
		t.Errorf("expected idle title %q, got %q", uiJP.StateIdle, got)
	}
	if got := deltaJP.ResolvedMixDuration(uiJP); got != uiJP.MixDurationCompatible {
		t.Errorf("expected compatible duration %q, got %q", uiJP.MixDurationCompatible, got)
	}

	setServiceLocale("en-US")
	deltaEN := snapshotServiceUIDelta()
	if deltaEN.Digest() == deltaJP.Digest() {
		t.Errorf("expected delta digest to change when locale changes")
	}

	swarmMu.Lock()
	currentActiveTitle = "One Piece - Episode 1000"
	swarmMu.Unlock()
	deltaPlaying := snapshotServiceUIDelta()
	uiEN := serviceUIStringsForLocale(deltaPlaying.Locale)
	if got := deltaPlaying.ResolvedActiveTitle(uiEN); got != "One Piece - Episode 1000" {
		t.Errorf("expected explicit title to be preserved, got %q", got)
	}
}
