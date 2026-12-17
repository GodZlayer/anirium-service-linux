package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

var validSiteLanguageCodeRe = regexp.MustCompile(`^[a-zA-Z]{2,3}(?:-[a-zA-Z0-9]{2,8})*$`)

func sanitizeSiteLanguages(raw []SiteLanguageSpec) ([]SiteLanguageSpec, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > 64 {
		raw = raw[:64]
	}
	clean := make([]SiteLanguageSpec, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, spec := range raw {
		code := strings.TrimSpace(spec.Code)
		if code == "" {
			continue
		}
		if len(code) > 32 || !validSiteLanguageCodeRe.MatchString(code) {
			return nil, fmt.Errorf("invalid site language code")
		}
		lower := strings.ToLower(code)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		label := strings.TrimSpace(spec.Label)
		title := strings.TrimSpace(spec.TranslatedTitle)
		if len([]rune(label)) > 64 || len([]rune(title)) > 120 || strings.ContainsAny(label+title, "\x00\r\n") {
			return nil, fmt.Errorf("invalid site language label")
		}
		clean = append(clean, SiteLanguageSpec{
			Code:            code,
			Label:           label,
			TranslatedTitle: title,
		})
	}
	return clean, nil
}

func decodeVariantQuality(values url.Values) (string, error) {
	for key := range values {
		if key != "quality" && key != "playbackTicket" {
			return "", fmt.Errorf("unknown variant parameter")
		}
	}
	qualities := values["quality"]
	if len(qualities) != 1 || qualities[0] == "" || len(qualities[0]) > 32 || strings.TrimSpace(qualities[0]) != qualities[0] || len(values["playbackTicket"]) > 1 {
		return "", fmt.Errorf("one explicit quality required")
	}
	return qualities[0], nil
}

func decodePlaybackPrepare(body io.Reader) (PlaybackPrepareRequest, error) {
	var input PlaybackPrepareRequest
	const limit = 32 << 10
	payload, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(payload) > limit {
		return input, fmt.Errorf("invalid playback payload size")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return input, err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return input, fmt.Errorf("unexpected trailing playback payload")
	}
	input.Title = strings.TrimSpace(input.Title)
	input.TitleEnglish = strings.TrimSpace(input.TitleEnglish)
	input.TitleRomaji = strings.TrimSpace(input.TitleRomaji)
	input.TitleNative = strings.TrimSpace(input.TitleNative)
	if len(input.Aliases) > 32 {
		input.Aliases = input.Aliases[:32]
	}
	cleanAliases := make([]string, 0, len(input.Aliases))
	for _, alias := range input.Aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		if len([]rune(alias)) > 300 || strings.ContainsAny(alias, "\x00\r\n") {
			return input, fmt.Errorf("invalid title")
		}
		cleanAliases = append(cleanAliases, alias)
	}
	input.Aliases = cleanAliases
	cleanSiteLangs, siteLangErr := sanitizeSiteLanguages(input.SiteLanguages)
	if siteLangErr != nil {
		return input, siteLangErr
	}
	input.SiteLanguages = cleanSiteLangs
	input.ActiveLocale = strings.TrimSpace(input.ActiveLocale)
	if input.ActiveLocale != "" && (len(input.ActiveLocale) > 32 || !validSiteLanguageCodeRe.MatchString(input.ActiveLocale)) {
		return input, fmt.Errorf("invalid active locale")
	}
	if len(input.Token) > 8192 || len(input.DeviceID) > 256 {
		return input, fmt.Errorf("invalid credential size")
	}
	if input.WorkID != "" || input.EpisodeID != "" {
		input.WorkID, input.EpisodeID = strings.ToLower(input.WorkID), strings.ToLower(input.EpisodeID)
		if !catalogUUID.MatchString(input.WorkID) || (input.EpisodeID != "" && !catalogUUID.MatchString(input.EpisodeID)) {
			return input, fmt.Errorf("invalid catalog identity")
		}
		return input, nil
	}
	if input.Episode < 1 || input.Season < 1 {
		return input, fmt.Errorf("positive episode and season required")
	}
	if input.Title == "" && input.TitleEnglish == "" && input.TitleRomaji == "" && input.TitleNative == "" && len(input.Aliases) == 0 {
		return input, fmt.Errorf("title required")
	}
	for _, title := range []string{input.Title, input.TitleEnglish, input.TitleRomaji, input.TitleNative} {
		if len([]rune(title)) > 300 || strings.ContainsAny(title, "\x00\r\n") {
			return input, fmt.Errorf("invalid title")
		}
	}
	if len(input.Token) > 8192 || len(input.DeviceID) > 256 {
		return input, fmt.Errorf("invalid credential size")
	}
	return input, nil
}
