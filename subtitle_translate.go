package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

var (
	subTranslateMu                    sync.Mutex
	subTranslateMem                   = map[string]string{}
	subTranslateCueMem                = map[string]string{}
	subTranslateBaseURL               = "https://translate.googleapis.com/translate_a/single"
	subTranslateFallbackURL           = "https://clients5.google.com/translate_a/t"
	subTranslateMyMemoryURL           = "https://api.mymemory.translated.net/get"
	subTranslateMSEdgeAuthURL         = "https://edge.microsoft.com/translate/auth"
	subTranslateMSEdgeTranslateURL    = "https://api-edge.cognitive.microsofttranslator.com/translate?api-version=3.0"
	subTranslateLingvaURL             = "https://translate.plausibility.cloud/api/v1"
	subTranslateClient                = &http.Client{Timeout: 10 * time.Second}
	subTranslateSepRe                 = regexp.MustCompile(`(?i)\s*@{2,}\s*ANIRIUM[_\s-]*SEP\s*@{2,}\s*`)
	subTranslateASSLeadingAlignRe     = regexp.MustCompile(`^(?:\{\\an[1-9]\})+`)
	subTranslateASSOverrideRe         = regexp.MustCompile(`\{\\[^}]*\}`)
	subTranslateFontTagRe             = regexp.MustCompile(`(?i)</?font\b[^>]*>`)
	subTranslateMSEdgeTokenMu         sync.Mutex
	subTranslateMSEdgeToken           string
	subTranslateMSEdgeTokenExp        time.Time
	subTranslateThrottleMu            sync.Mutex
	subTranslateNextAllowed           time.Time
	subTranslateGoogleCooldownUntil   time.Time
	subTranslateMyMemoryCooldownUntil time.Time
	subTranslateThrottleInterval      = 5 * time.Second
	subTranslateWindowSeconds         = 30.0
	subTranslateRRCursor              atomic.Uint64
	subTranslateTestPool              []*subtitleTranslatorProvider
	subTranslateDefaultPoolOnce       sync.Once
	subTranslateDefaultPool           []*subtitleTranslatorProvider
)

type subtitleTranslatorProvider struct {
	Name          string
	Kind          string // "microsoft_edge", "yandex", "lingva", "google_at", "google_gtx", "google_dict", "mymemory"
	Tier          int    // 1 = native JSON 1:1 batch, 2 = independent REST, 3 = Google/MyMemory fallback
	Endpoint      string
	AuthEndpoint  string
	MinSpacing    time.Duration
	mu            sync.Mutex
	nextAllowed   time.Time
	cooldownUntil atomic.Int64 // unix nanos
}

func (p *subtitleTranslatorProvider) isOnCooldown() bool {
	return time.Now().UnixNano() < p.cooldownUntil.Load()
}

func (p *subtitleTranslatorProvider) markCooldown(d time.Duration) {
	if d <= 0 {
		d = 90 * time.Second
	}
	p.cooldownUntil.Store(time.Now().Add(d).UnixNano())
}

func (p *subtitleTranslatorProvider) waitSlot(ctx context.Context) error {
	if testing.Testing() || p.MinSpacing <= 0 {
		return nil
	}
	p.mu.Lock()
	now := time.Now()
	wait := time.Until(p.nextAllowed)
	if wait > 0 {
		p.nextAllowed = p.nextAllowed.Add(p.MinSpacing)
	} else {
		p.nextAllowed = now.Add(p.MinSpacing)
	}
	p.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func activeSubtitleTranslatorPool() []*subtitleTranslatorProvider {
	if len(subTranslateTestPool) > 0 {
		return subTranslateTestPool
	}
	subTranslateDefaultPoolOnce.Do(func() {
		subTranslateDefaultPool = []*subtitleTranslatorProvider{
			{Name: "microsoft-edge", Kind: "microsoft_edge", Tier: 1, Endpoint: subTranslateMSEdgeTranslateURL, AuthEndpoint: subTranslateMSEdgeAuthURL, MinSpacing: 150 * time.Millisecond},
			{Name: "yandex-video", Kind: "yandex", Tier: 1, Endpoint: "https://browser.translate.yandex.net/api/v1/tr.json/translate", MinSpacing: 250 * time.Millisecond},
			{Name: "lingva-plausibility", Kind: "lingva", Tier: 2, Endpoint: subTranslateLingvaURL, MinSpacing: 300 * time.Millisecond},
			{Name: "google-at-main", Kind: "google_at", Tier: 3, Endpoint: "https://translate.googleapis.com/translate_a/single", MinSpacing: 300 * time.Millisecond},
			{Name: "google-at-c1", Kind: "google_at", Tier: 3, Endpoint: "https://clients1.google.com/translate_a/single", MinSpacing: 300 * time.Millisecond},
			{Name: "google-at-c5", Kind: "google_at", Tier: 3, Endpoint: "https://clients5.google.com/translate_a/single", MinSpacing: 300 * time.Millisecond},
			{Name: "mymemory", Kind: "mymemory", Tier: 3, Endpoint: subTranslateMyMemoryURL, MinSpacing: 350 * time.Millisecond},
			{Name: "google-gtx", Kind: "google_gtx", Tier: 3, Endpoint: subTranslateBaseURL, MinSpacing: 350 * time.Millisecond},
			{Name: "google-dict", Kind: "google_dict", Tier: 3, Endpoint: subTranslateFallbackURL, MinSpacing: 350 * time.Millisecond},
		}
	})
	return subTranslateDefaultPool
}

func inferSourceTranslateLang(texts []string, targetLang string) string {
	var kana, hangul, han, cyrillic, arabic int
	for _, t := range texts {
		for _, r := range t {
			switch {
			case unicode.In(r, unicode.Hiragana, unicode.Katakana):
				kana++
			case unicode.In(r, unicode.Hangul):
				hangul++
			case unicode.In(r, unicode.Han):
				han++
			case unicode.In(r, unicode.Cyrillic):
				cyrillic++
			case unicode.In(r, unicode.Arabic):
				arabic++
			}
		}
	}
	switch {
	case kana > 0:
		return "ja"
	case hangul > 0:
		return "ko"
	case han > 0:
		return "zh-CN"
	case cyrillic > 0:
		return "ru"
	case arabic > 0:
		return "ar"
	}
	if strings.HasPrefix(strings.ToLower(targetLang), "en") {
		return "pt"
	}
	return "en"
}

func yandexTargetLang(targetLang string) string {
	l := strings.ToLower(strings.TrimSpace(targetLang))
	if strings.HasPrefix(l, "zh") {
		return "zh"
	}
	if idx := strings.IndexByte(l, '-'); idx > 0 {
		return l[:idx]
	}
	if l == "" {
		return "pt"
	}
	return l
}

func translateBatchWithYandex(ctx context.Context, endpoint string, texts []string, targetLang string) ([]string, error) {
	if endpoint == "" {
		endpoint = "https://browser.translate.yandex.net/api/v1/tr.json/translate"
	}
	lang := yandexTargetLang(targetLang)
	result := make([]string, len(texts))
	const maxChunkCues = 20
	const maxChunkBytes = 2200
	for start := 0; start < len(texts); {
		end := start
		bytesCount := 0
		for end < len(texts) && (end-start) < maxChunkCues {
			if end > start && bytesCount+len(texts[end]) > maxChunkBytes {
				break
			}
			bytesCount += len(texts[end])
			end++
		}
		chunk := texts[start:end]
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		q.Set("srv", "browser_video_translation")
		q.Set("lang", lang)
		u.RawQuery = q.Encode()

		form := url.Values{}
		for _, line := range chunk {
			form.Add("text", line)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
		req.Header.Set("User-Agent", "Mozilla/5.0")

		resp, err := subTranslateClient.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("yandex HTTP %d", resp.StatusCode)
		}
		var parsed struct {
			Code int      `json:"code"`
			Text []string `json:"text"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil || parsed.Code != 200 || len(parsed.Text) != len(chunk) {
			return nil, fmt.Errorf("yandex invalid response code=%d count=%d want=%d", parsed.Code, len(parsed.Text), len(chunk))
		}
		for i, tr := range parsed.Text {
			result[start+i] = strings.TrimSpace(tr)
		}
		start = end
	}
	return result, nil
}

func requestGoogleSingleEndpoint(ctx context.Context, endpoint, clientParam, joined, targetLang string) (string, error) {
	form := url.Values{}
	form.Set("client", clientParam)
	form.Set("sl", "auto")
	form.Set("tl", targetLang)
	form.Set("dt", "t")
	form.Set("q", joined)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := subTranslateClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("translate HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	var parsed []any
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed) == 0 {
		return "", fmt.Errorf("invalid translate response")
	}
	sentences, ok := parsed[0].([]any)
	if !ok {
		return "", fmt.Errorf("missing translated sentences")
	}
	var out strings.Builder
	for _, item := range sentences {
		pair, ok := item.([]any)
		if ok && len(pair) > 0 {
			if seg, ok := pair[0].(string); ok {
				out.WriteString(seg)
			}
		}
	}
	return out.String(), nil
}

type maskedCueFormatting struct {
	leadingAlign string
	italicWrap   bool
}

func maskCueForTranslation(raw string) (string, maskedCueFormatting) {
	var fmtInfo maskedCueFormatting
	s := strings.ReplaceAll(raw, `\N`, "\n")
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\h`, " ")
	s = strings.TrimSpace(s)
	if align := subTranslateASSLeadingAlignRe.FindString(s); align != "" {
		fmtInfo.leadingAlign = align
		s = strings.TrimSpace(s[len(align):])
	}
	s = subTranslateASSOverrideRe.ReplaceAllString(s, "")
	s = subTranslateFontTagRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "<i>") && strings.HasSuffix(lower, "</i>") && len(s) >= 7 {
		inner := strings.TrimSpace(s[3 : len(s)-4])
		if !strings.Contains(strings.ToLower(inner), "<i>") && !strings.Contains(strings.ToLower(inner), "</i>") {
			fmtInfo.italicWrap = true
			s = inner
		}
	}
	return s, fmtInfo
}

func restoreCueAfterTranslation(translated string, fmtInfo maskedCueFormatting) string {
	out := strings.TrimSpace(translated)
	if fmtInfo.italicWrap && out != "" {
		out = "<i>" + out + "</i>"
	}
	if fmtInfo.leadingAlign != "" {
		out = fmtInfo.leadingAlign + out
	}
	return out
}

func microsoftTargetLang(targetLang string) string {
	l := strings.ToLower(strings.TrimSpace(targetLang))
	switch l {
	case "", "pt", "por", "pt-br":
		return "pt"
	case "pt-pt":
		return "pt-pt"
	case "zh-cn", "zh", "zho", "zh-hans":
		return "zh-Hans"
	case "zh-tw", "zh-hant":
		return "zh-Hant"
	case "sr", "srp":
		return "sr-Latn"
	default:
		return targetLang
	}
}

func parseJWTExpiry(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Now().Add(8 * time.Minute)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Now().Add(8 * time.Minute)
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return time.Now().Add(8 * time.Minute)
	}
	return time.Unix(claims.Exp, 0).Add(-2 * time.Minute)
}

func fetchMicrosoftEdgeToken(ctx context.Context, authEndpoint string, forceRefresh bool) (string, error) {
	if authEndpoint == "" {
		authEndpoint = subTranslateMSEdgeAuthURL
	}
	subTranslateMSEdgeTokenMu.Lock()
	if !forceRefresh && subTranslateMSEdgeToken != "" && time.Now().Before(subTranslateMSEdgeTokenExp) {
		tok := subTranslateMSEdgeToken
		subTranslateMSEdgeTokenMu.Unlock()
		return tok, nil
	}
	subTranslateMSEdgeTokenMu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authEndpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 Edg/126.0.0.0")
	resp, err := subTranslateClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("microsoft edge auth HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("microsoft edge auth empty token")
	}
	exp := parseJWTExpiry(token)
	subTranslateMSEdgeTokenMu.Lock()
	subTranslateMSEdgeToken = token
	subTranslateMSEdgeTokenExp = exp
	subTranslateMSEdgeTokenMu.Unlock()
	return token, nil
}

func translateBatchWithMicrosoftEdge(ctx context.Context, authEndpoint, translateEndpoint string, texts []string, targetLang string) ([]string, error) {
	if translateEndpoint == "" {
		translateEndpoint = subTranslateMSEdgeTranslateURL
	}
	msLang := microsoftTargetLang(targetLang)
	result := make([]string, len(texts))
	const maxChunkCues = 50
	const maxChunkBytes = 8000

	for start := 0; start < len(texts); {
		end := start
		bytesCount := 0
		for end < len(texts) && (end-start) < maxChunkCues {
			add := len(texts[end]) + 16
			if end > start && bytesCount+add > maxChunkBytes {
				break
			}
			bytesCount += add
			end++
		}
		chunk := texts[start:end]
		type msReqItem struct {
			Text string `json:"Text"`
		}
		reqItems := make([]msReqItem, len(chunk))
		for i, t := range chunk {
			reqItems[i] = msReqItem{Text: t}
		}
		payloadBytes, err := json.Marshal(reqItems)
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(translateEndpoint)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		if q.Get("api-version") == "" {
			q.Set("api-version", "3.0")
		}
		q.Set("to", msLang)
		u.RawQuery = q.Encode()

		var parsed []struct {
			Translations []struct {
				Text string `json:"text"`
			} `json:"translations"`
		}
		var callErr error
		for retry := 0; retry < 2; retry++ {
			token, tokErr := fetchMicrosoftEdgeToken(ctx, authEndpoint, retry > 0)
			if tokErr != nil {
				callErr = tokErr
				break
			}
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payloadBytes))
			if reqErr != nil {
				callErr = reqErr
				break
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
			req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 Edg/126.0.0.0")
			resp, doErr := subTranslateClient.Do(req)
			if doErr != nil {
				callErr = doErr
				break
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized && retry == 0 {
				continue
			}
			if resp.StatusCode != http.StatusOK {
				callErr = fmt.Errorf("microsoft edge translate HTTP %d", resp.StatusCode)
				break
			}
			if readErr != nil {
				callErr = readErr
				break
			}
			if unmarshalErr := json.Unmarshal(body, &parsed); unmarshalErr != nil {
				callErr = fmt.Errorf("invalid microsoft edge translate response")
				break
			}
			callErr = nil
			break
		}
		if callErr != nil {
			return nil, callErr
		}
		if len(parsed) != len(chunk) {
			return nil, fmt.Errorf("microsoft edge count mismatch got=%d want=%d", len(parsed), len(chunk))
		}
		for i, item := range parsed {
			if len(item.Translations) == 0 {
				return nil, fmt.Errorf("microsoft edge missing translation at %d", i)
			}
			result[start+i] = strings.TrimSpace(item.Translations[0].Text)
		}
		start = end
	}
	return result, nil
}

func translateBatchWithLingva(ctx context.Context, endpoint string, texts []string, targetLang string) ([]string, error) {
	if endpoint == "" {
		endpoint = subTranslateLingvaURL
	}
	const sep = "\n@@@ANIRIUM_SEP@@@\n"
	joined := strings.Join(texts, sep)
	reqURL := strings.TrimRight(endpoint, "/") + "/auto/" + url.PathEscape(targetLang) + "/" + url.PathEscape(joined)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := subTranslateClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lingva HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Translation string `json:"translation"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || strings.TrimSpace(parsed.Translation) == "" {
		return nil, fmt.Errorf("invalid lingva response")
	}
	parts := subTranslateSepRe.Split(parsed.Translation, -1)
	if len(parts) != len(texts) {
		return nil, fmt.Errorf("separator mismatch got=%d want=%d", len(parts), len(texts))
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out, nil
}

func executeTranslatorProvider(ctx context.Context, provider *subtitleTranslatorProvider, texts []string, targetLang string) ([]string, error) {
	const sep = "\n@@@ANIRIUM_SEP@@@\n"
	switch provider.Kind {
	case "microsoft_edge":
		return translateBatchWithMicrosoftEdge(ctx, provider.AuthEndpoint, provider.Endpoint, texts, targetLang)
	case "yandex":
		return translateBatchWithYandex(ctx, provider.Endpoint, texts, targetLang)
	case "lingva":
		return translateBatchWithLingva(ctx, provider.Endpoint, texts, targetLang)
	case "mymemory":
		return translateBatchWithMyMemoryEndpoint(ctx, provider.Endpoint, texts, targetLang)
	case "google_at":
		full, err := requestGoogleSingleEndpoint(ctx, provider.Endpoint, "at", strings.Join(texts, sep), targetLang)
		if err != nil {
			return nil, err
		}
		parts := subTranslateSepRe.Split(full, -1)
		if len(parts) != len(texts) {
			return nil, fmt.Errorf("separator mismatch got=%d want=%d", len(parts), len(texts))
		}
		out := make([]string, len(parts))
		for i, p := range parts {
			out[i] = strings.TrimSpace(p)
		}
		return out, nil
	case "google_gtx":
		full, err := requestGoogleSingleEndpoint(ctx, provider.Endpoint, "gtx", strings.Join(texts, sep), targetLang)
		if err != nil {
			return nil, err
		}
		parts := subTranslateSepRe.Split(full, -1)
		if len(parts) != len(texts) {
			return nil, fmt.Errorf("separator mismatch got=%d want=%d", len(parts), len(texts))
		}
		out := make([]string, len(parts))
		for i, p := range parts {
			out[i] = strings.TrimSpace(p)
		}
		return out, nil
	case "google_dict":
		full, err := requestFallbackTranslateEndpoint(ctx, provider.Endpoint, strings.Join(texts, sep), targetLang)
		if err != nil {
			return nil, err
		}
		parts := subTranslateSepRe.Split(full, -1)
		if len(parts) != len(texts) {
			return nil, fmt.Errorf("separator mismatch got=%d want=%d", len(parts), len(texts))
		}
		out := make([]string, len(parts))
		for i, p := range parts {
			out[i] = strings.TrimSpace(p)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unknown translator provider %s", provider.Kind)
	}
}

func isRateLimitOrUpstreamError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "429") || strings.Contains(msg, "403") || strings.Contains(msg, "502") || strings.Contains(msg, "503") || strings.Contains(msg, "500")
}

func translateTextBatchPool(ctx context.Context, texts []string, targetLang string) ([]string, error) {
	pool := activeSubtitleTranslatorPool()
	if len(pool) == 0 {
		return nil, fmt.Errorf("no subtitle translator providers configured")
	}
	cursor := int(subTranslateRRCursor.Add(1) - 1)
	var lastErr error
	// Prefer healthy Tier 1 native JSON batch providers (Microsoft Edge, Yandex)
	// before falling back to Tier 2 (Lingva) and Tier 3 (Google / MyMemory).
	hasTiers := false
	for _, p := range pool {
		if p.Tier > 0 {
			hasTiers = true
			break
		}
	}
	var ordered []*subtitleTranslatorProvider
	if hasTiers {
		for tier := 1; tier <= 3; tier++ {
			var bucket []*subtitleTranslatorProvider
			for _, p := range pool {
				if p.Tier == tier || (tier == 3 && p.Tier == 0) {
					bucket = append(bucket, p)
				}
			}
			if len(bucket) == 0 {
				continue
			}
			start := cursor % len(bucket)
			for i := 0; i < len(bucket); i++ {
				ordered = append(ordered, bucket[(start+i)%len(bucket)])
			}
		}
	} else {
		start := cursor % len(pool)
		for i := 0; i < len(pool); i++ {
			ordered = append(ordered, pool[(start+i)%len(pool)])
		}
	}
	for _, provider := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if provider.isOnCooldown() {
			continue
		}
		if err := provider.waitSlot(ctx); err != nil {
			return nil, err
		}
		translated, err := executeTranslatorProvider(ctx, provider, texts, targetLang)
		if err == nil && len(translated) == len(texts) {
			return translated, nil
		}
		lastErr = err
		if isRateLimitOrUpstreamError(err) {
			provider.markCooldown(90 * time.Second)
		}
	}
	if len(texts) > 1 && lastErr != nil && strings.Contains(lastErr.Error(), "separator mismatch") {
		mid := len(texts) / 2
		left, leftErr := translateTextBatchPool(ctx, texts[:mid], targetLang)
		if leftErr != nil {
			return nil, leftErr
		}
		right, rightErr := translateTextBatchPool(ctx, texts[mid:], targetLang)
		if rightErr != nil {
			return nil, rightErr
		}
		return append(left, right...), nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all translator providers on cooldown")
	}
	return nil, lastErr
}

func waitSubtitleTranslateSlot(ctx context.Context) error {
	if testing.Testing() || subTranslateThrottleInterval <= 0 {
		return nil
	}
	subTranslateThrottleMu.Lock()
	now := time.Now()
	wait := time.Until(subTranslateNextAllowed)
	if wait > 0 {
		subTranslateNextAllowed = subTranslateNextAllowed.Add(subTranslateThrottleInterval)
	} else {
		subTranslateNextAllowed = now.Add(subTranslateThrottleInterval)
	}
	subTranslateThrottleMu.Unlock()

	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type vttCueBlock struct {
	header string
	timing string
	text   string
}

func parseTranslatedTrackID(trackID string) (string, string, bool) {
	if !strings.HasPrefix(trackID, "translated-") {
		return "", trackID, false
	}
	rest := strings.TrimPrefix(trackID, "translated-")
	colon := strings.IndexByte(rest, ':')
	if colon <= 0 || colon+1 >= len(rest) {
		return "", trackID, false
	}
	lang := strings.TrimSpace(rest[:colon])
	baseID := rest[colon+1:]
	if lang == "" || baseID == "" {
		return "", trackID, false
	}
	return normalizeTranslateLang(lang), baseID, true
}

func unwrapTranslatedTrackID(trackID string) string {
	_, baseID, ok := parseTranslatedTrackID(trackID)
	if ok {
		return baseID
	}
	return trackID
}

func normalizeTranslateLang(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	switch l {
	case "", "por", "pob", "pt-br", "pt_br", "pt":
		return "pt"
	case "eng", "en-us", "en-gb", "en":
		return "en"
	case "spa", "es-la", "es-419", "es":
		return "es"
	case "fra", "fre", "fr":
		return "fr"
	case "deu", "ger", "de":
		return "de"
	case "ita", "it":
		return "it"
	case "jpn", "ja":
		return "ja"
	case "rus", "ru":
		return "ru"
	case "kor", "ko":
		return "ko"
	case "zho", "chi", "zh", "zh-cn", "zh_cn":
		return "zh-CN"
	case "zh-tw", "zh_tw":
		return "zh-TW"
	case "ara", "ar":
		return "ar"
	case "hin", "hi":
		return "hi"
	case "tur", "tr":
		return "tr"
	case "nld", "dut", "nl":
		return "nl"
	case "pol", "pl":
		return "pl"
	case "ukr", "uk":
		return "uk"
	case "tha", "th":
		return "th"
	case "vie", "vi":
		return "vi"
	case "ind", "id":
		return "id"
	case "cs", "ces", "cze":
		return "cs"
	case "sv", "swe":
		return "sv"
	case "da", "dan":
		return "da"
	case "fi", "fin":
		return "fi"
	case "no", "nb", "nn", "nor", "nob", "nno":
		return "no"
	case "el", "ell", "gre":
		return "el"
	case "he", "iw", "heb":
		return "he"
	case "hu", "hun":
		return "hu"
	case "ro", "ron", "rum":
		return "ro"
	case "bg", "bul":
		return "bg"
	case "hr", "hrv":
		return "hr"
	case "sr", "srp":
		return "sr"
	case "sk", "slk", "slo":
		return "sk"
	case "sl", "slv":
		return "sl"
	case "ca", "cat":
		return "ca"
	case "ms", "msa", "may":
		return "ms"
	case "tl", "fil", "tgl":
		return "tl"
	case "fa", "fas", "per":
		return "fa"
	case "bn", "ben":
		return "bn"
	case "ta", "tam":
		return "ta"
	case "te", "tel":
		return "te"
	case "pt-pt":
		return "pt-PT"
	default:
		if idx := strings.IndexAny(l, "-_"); idx > 0 {
			base := l[:idx]
			if base != "" && base != l {
				return normalizeTranslateLang(base)
			}
		}
		if len(l) >= 2 {
			return l[:2]
		}
		return "pt"
	}
}

func subtitleTranslateCacheDir() string {
	if testing.Testing() || os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return ""
	}
	base, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return ""
	}
	dir := filepath.Join(base, "Anirium", "subtitle-translate-cache")
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func subtitleTranslateCacheKey(vtt, targetLang string) string {
	sum := sha256.Sum256([]byte(targetLang + "\n" + vtt))
	return hex.EncodeToString(sum[:16])
}

func readSubtitleTranslateCache(key string) (string, bool) {
	subTranslateMu.Lock()
	if cached, ok := subTranslateMem[key]; ok {
		subTranslateMu.Unlock()
		return cached, true
	}
	subTranslateMu.Unlock()

	if dir := subtitleTranslateCacheDir(); dir != "" {
		if raw, err := os.ReadFile(filepath.Join(dir, key+".vtt")); err == nil && len(raw) > 0 {
			text := string(raw)
			subTranslateMu.Lock()
			subTranslateMem[key] = text
			subTranslateMu.Unlock()
			return text, true
		}
	}
	return "", false
}

func writeSubtitleTranslateCache(key, translated string) {
	subTranslateMu.Lock()
	subTranslateMem[key] = translated
	subTranslateMu.Unlock()

	if dir := subtitleTranslateCacheDir(); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, key+".vtt"), []byte(translated), 0o600)
	}
}

func isGoogleTranslateOnCooldown() bool {
	subTranslateThrottleMu.Lock()
	defer subTranslateThrottleMu.Unlock()
	return time.Now().Before(subTranslateGoogleCooldownUntil)
}

func markGoogleTranslateRateLimited() {
	subTranslateThrottleMu.Lock()
	subTranslateGoogleCooldownUntil = time.Now().Add(2 * time.Minute)
	subTranslateThrottleMu.Unlock()
}

func isMyMemoryOnCooldown() bool {
	subTranslateThrottleMu.Lock()
	defer subTranslateThrottleMu.Unlock()
	return time.Now().Before(subTranslateMyMemoryCooldownUntil)
}

func markMyMemoryRateLimited() {
	subTranslateThrottleMu.Lock()
	subTranslateMyMemoryCooldownUntil = time.Now().Add(2 * time.Minute)
	subTranslateThrottleMu.Unlock()
}

func readCueTranslateCache(lang, text string) (string, bool) {
	key := lang + "\x00" + text
	subTranslateMu.Lock()
	val, ok := subTranslateCueMem[key]
	subTranslateMu.Unlock()
	return val, ok
}

func writeCueTranslateCache(lang, text, translated string) {
	key := lang + "\x00" + text
	subTranslateMu.Lock()
	if len(subTranslateCueMem) > 12000 {
		subTranslateCueMem = map[string]string{}
	}
	subTranslateCueMem[key] = translated
	subTranslateMu.Unlock()
}

func translateTextBatch(ctx context.Context, texts []string, targetLang string) ([]string, error) {
	if len(texts) == 0 {
		return texts, nil
	}
	if !testing.Testing() || len(subTranslateTestPool) > 0 {
		return translateTextBatchPool(ctx, texts, targetLang)
	}
	if err := waitSubtitleTranslateSlot(ctx); err != nil {
		return nil, err
	}
	const sep = "\n@@@ANIRIUM_SEP@@@\n"
	joined := strings.Join(texts, sep)

	var (
		full string
		err  error
	)

	if !isGoogleTranslateOnCooldown() {
		full, err = requestPrimaryTranslate(ctx, joined, targetLang)
		if err != nil && strings.Contains(err.Error(), "429") {
			if !testing.Testing() {
				if fb, fbErr := requestFallbackTranslate(ctx, joined, targetLang); fbErr == nil && fb != "" {
					full = fb
					err = nil
				} else {
					markGoogleTranslateRateLimited()
				}
			} else {
				markGoogleTranslateRateLimited()
			}
		}
	} else {
		err = fmt.Errorf("google translate cooldown active")
	}

	if err != nil && subTranslateMyMemoryURL != "" && !isMyMemoryOnCooldown() {
		if mm, mmErr := translateBatchWithMyMemory(ctx, texts, targetLang); mmErr == nil && len(mm) == len(texts) {
			return mm, nil
		} else if mmErr != nil && strings.Contains(mmErr.Error(), "429") {
			markMyMemoryRateLimited()
		}
	}

	if err != nil {
		return nil, err
	}
	parts := subTranslateSepRe.Split(full, -1)
	if len(parts) != len(texts) {
		// Fallback: subdivide batch so a single mangled separator never aborts the whole VTT.
		if len(texts) > 1 {
			mid := len(texts) / 2
			left, leftErr := translateTextBatch(ctx, texts[:mid], targetLang)
			if leftErr != nil {
				return nil, leftErr
			}
			right, rightErr := translateTextBatch(ctx, texts[mid:], targetLang)
			if rightErr != nil {
				return nil, rightErr
			}
			return append(left, right...), nil
		}
		return []string{strings.TrimSpace(full)}, nil
	}
	result := make([]string, len(parts))
	for i, p := range parts {
		result[i] = strings.TrimSpace(p)
	}
	return result, nil
}

func translateBatchWithMyMemory(ctx context.Context, texts []string, targetLang string) ([]string, error) {
	return translateBatchWithMyMemoryEndpoint(ctx, subTranslateMyMemoryURL, texts, targetLang)
}

func translateBatchWithMyMemoryEndpoint(ctx context.Context, endpoint string, texts []string, targetLang string) ([]string, error) {
	const sep = "\n@@@ANIRIUM_SEP@@@\n"
	const maxQueryBytes = 420
	sourceLang := inferSourceTranslateLang(texts, targetLang)

	result := make([]string, len(texts))
	start := 0
	for start < len(texts) {
		end := start
		byteLen := 0
		for end < len(texts) {
			add := len(texts[end])
			if end > start {
				add += len(sep)
			}
			if end > start && byteLen+add > maxQueryBytes {
				break
			}
			byteLen += add
			end++
		}
		chunk := texts[start:end]
		joined := strings.Join(chunk, sep)
		translated, err := requestMyMemoryTranslateEndpoint(ctx, endpoint, joined, sourceLang, targetLang)
		if err != nil {
			return nil, err
		}
		parts := subTranslateSepRe.Split(translated, -1)
		if len(parts) != len(chunk) {
			if len(chunk) > 1 {
				for i, single := range chunk {
					one, oneErr := requestMyMemoryTranslateEndpoint(ctx, endpoint, single, sourceLang, targetLang)
					if oneErr != nil {
						return nil, oneErr
					}
					result[start+i] = strings.TrimSpace(one)
				}
			} else {
				result[start] = strings.TrimSpace(translated)
			}
		} else {
			for i, p := range parts {
				result[start+i] = strings.TrimSpace(p)
			}
		}
		start = end
	}
	return result, nil
}

func requestMyMemoryTranslateEndpoint(ctx context.Context, endpoint, text, sourceLang, targetLang string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	if sourceLang == "" || strings.EqualFold(sourceLang, "auto") || strings.EqualFold(sourceLang, "autodetect") {
		sourceLang = inferSourceTranslateLang([]string{text}, targetLang)
	}
	q := u.Query()
	q.Set("q", text)
	q.Set("langpair", sourceLang+"|"+targetLang)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := subTranslateClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("mymemory HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var parsed struct {
		ResponseData struct {
			TranslatedText string `json:"translatedText"`
		} `json:"responseData"`
		ResponseStatus int `json:"responseStatus"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("invalid mymemory response")
	}
	if parsed.ResponseStatus != 0 && parsed.ResponseStatus != 200 {
		return "", fmt.Errorf("mymemory status %d", parsed.ResponseStatus)
	}
	out := strings.TrimSpace(parsed.ResponseData.TranslatedText)
	if out == "" {
		return "", fmt.Errorf("empty mymemory translation")
	}
	return out, nil
}

func requestPrimaryTranslate(ctx context.Context, joined, targetLang string) (string, error) {
	form := url.Values{}
	form.Set("client", "gtx")
	form.Set("sl", "auto")
	form.Set("tl", targetLang)
	form.Set("dt", "t")
	form.Set("q", joined)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, subTranslateBaseURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := subTranslateClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("translate HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}

	var parsed []any
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed) == 0 {
		return "", fmt.Errorf("invalid translate response")
	}
	sentences, ok := parsed[0].([]any)
	if !ok {
		return "", fmt.Errorf("missing translated sentences")
	}
	var out strings.Builder
	for _, item := range sentences {
		pair, ok := item.([]any)
		if ok && len(pair) > 0 {
			if seg, ok := pair[0].(string); ok {
				out.WriteString(seg)
			}
		}
	}
	return out.String(), nil
}

func requestFallbackTranslate(ctx context.Context, joined, targetLang string) (string, error) {
	return requestFallbackTranslateEndpoint(ctx, subTranslateFallbackURL, joined, targetLang)
}

func requestFallbackTranslateEndpoint(ctx context.Context, endpoint, joined, targetLang string) (string, error) {
	form := url.Values{}
	form.Set("client", "dict-chrome-ex")
	form.Set("sl", "auto")
	form.Set("tl", targetLang)
	form.Set("q", joined)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := subTranslateClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fallback translate HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	var parsed []any
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed) == 0 {
		return "", fmt.Errorf("invalid fallback translate response")
	}
	if first, ok := parsed[0].(string); ok {
		return first, nil
	}
	if pair, ok := parsed[0].([]any); ok && len(pair) > 0 {
		if first, ok := pair[0].(string); ok {
			return first, nil
		}
	}
	return "", fmt.Errorf("unexpected fallback translate shape")
}

func parseVTTCueStartSeconds(timing string) float64 {
	arrow := strings.Index(timing, "-->")
	if arrow <= 0 {
		return 0
	}
	startStr := strings.TrimSpace(timing[:arrow])
	startStr = strings.ReplaceAll(startStr, ",", ".")
	parts := strings.Split(startStr, ":")
	var h, m, s float64
	switch len(parts) {
	case 3:
		_, _ = fmt.Sscanf(parts[0], "%f", &h)
		_, _ = fmt.Sscanf(parts[1], "%f", &m)
		_, _ = fmt.Sscanf(parts[2], "%f", &s)
	case 2:
		_, _ = fmt.Sscanf(parts[0], "%f", &m)
		_, _ = fmt.Sscanf(parts[1], "%f", &s)
	default:
		return 0
	}
	total := h*3600 + m*60 + s
	if total < 0 {
		return 0
	}
	return total
}

func translateWebVTT(ctx context.Context, vtt string, targetLang string) (string, bool, error) {
	return translateWebVTTWithGuard(ctx, vtt, targetLang, nil)
}

func translateWebVTTWithGuard(ctx context.Context, vtt string, targetLang string, stillActive func() bool) (string, bool, error) {
	lang := normalizeTranslateLang(targetLang)
	if !strings.Contains(vtt, "-->") {
		return vtt, true, nil
	}
	key := subtitleTranslateCacheKey(vtt, lang)
	if cached, ok := readSubtitleTranslateCache(key); ok {
		return cached, true, nil
	}

	normalized := strings.ReplaceAll(vtt, "\r\n", "\n")
	rawBlocks := strings.Split(normalized, "\n\n")
	var cues []vttCueBlock
	var cueIndices []int
	var cueBuckets []int
	var texts []string

	windowSec := subTranslateWindowSeconds
	if windowSec <= 0 {
		windowSec = 30.0
	}

	for idx, block := range rawBlocks {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		timingIdx := -1
		for i, line := range lines {
			if strings.Contains(line, "-->") {
				timingIdx = i
				break
			}
		}
		if timingIdx < 0 || timingIdx+1 >= len(lines) {
			continue
		}
		header := strings.Join(lines[:timingIdx], "\n")
		timing := lines[timingIdx]
		text := strings.TrimSpace(strings.Join(lines[timingIdx+1:], "\n"))
		if text == "" {
			continue
		}
		startSec := parseVTTCueStartSeconds(timing)
		cues = append(cues, vttCueBlock{header: header, timing: timing, text: text})
		cueIndices = append(cueIndices, idx)
		cueBuckets = append(cueBuckets, int(startSec/windowSec))
		texts = append(texts, text)
	}

	if len(texts) == 0 {
		return vtt, true, nil
	}

	translated := make([]string, len(texts))
	copy(translated, texts)
	cueMasks := make([]maskedCueFormatting, len(texts))
	cleanTexts := make([]string, len(texts))
	for i, text := range texts {
		cleanTexts[i], cueMasks[i] = maskCueForTranslation(text)
	}

	var uncachedIndices []int
	var uncachedBuckets []int
	var uncachedTexts []string
	translatedCount := 0
	for i, text := range cleanTexts {
		if text == "" {
			translated[i] = restoreCueAfterTranslation("", cueMasks[i])
			translatedCount++
			continue
		}
		if cachedCue, ok := readCueTranslateCache(lang, text); ok {
			translated[i] = restoreCueAfterTranslation(cachedCue, cueMasks[i])
			translatedCount++
		} else {
			uncachedIndices = append(uncachedIndices, i)
			uncachedBuckets = append(uncachedBuckets, cueBuckets[i])
			uncachedTexts = append(uncachedTexts, text)
		}
	}

	var firstErr error
	const maxBatchCues = 60
	const maxBatchChars = 3000

	type batchRange struct {
		start int
		end   int
	}
	var jobs []batchRange
	for start := 0; start < len(uncachedTexts); {
		bucket := uncachedBuckets[start]
		end := start
		chars := 0
		for end < len(uncachedTexts) && uncachedBuckets[end] == bucket && (end-start) < maxBatchCues {
			nextLen := len(uncachedTexts[end]) + 20
			if end > start && chars+nextLen > maxBatchChars {
				break
			}
			chars += nextLen
			end++
		}
		jobs = append(jobs, batchRange{start: start, end: end})
		start = end
	}

	if (!testing.Testing() || len(subTranslateTestPool) > 0) && len(jobs) > 1 {
		var (
			wg    sync.WaitGroup
			resMu sync.Mutex
			sem   = make(chan struct{}, 3)
		)
		for _, job := range jobs {
			if stillActive != nil && !stillActive() {
				resMu.Lock()
				if firstErr == nil {
					firstErr = context.Canceled
				}
				resMu.Unlock()
				break
			}
			wg.Add(1)
			go func(j batchRange) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					resMu.Lock()
					if firstErr == nil {
						firstErr = ctx.Err()
					}
					resMu.Unlock()
					return
				}
				defer func() { <-sem }()
				if stillActive != nil && !stillActive() {
					return
				}
				batch, err := translateTextBatch(ctx, uncachedTexts[j.start:j.end], lang)
				resMu.Lock()
				defer resMu.Unlock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					return
				}
				for offset, tr := range batch {
					origIdx := uncachedIndices[j.start+offset]
					translated[origIdx] = restoreCueAfterTranslation(tr, cueMasks[origIdx])
					writeCueTranslateCache(lang, uncachedTexts[j.start+offset], tr)
				}
				translatedCount += len(batch)
			}(job)
		}
		wg.Wait()
	} else {
		for _, job := range jobs {
			if stillActive != nil && !stillActive() {
				firstErr = context.Canceled
				break
			}
			batch, err := translateTextBatch(ctx, uncachedTexts[job.start:job.end], lang)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			for offset, tr := range batch {
				origIdx := uncachedIndices[job.start+offset]
				translated[origIdx] = restoreCueAfterTranslation(tr, cueMasks[origIdx])
				writeCueTranslateCache(lang, uncachedTexts[job.start+offset], tr)
			}
			translatedCount += len(batch)
		}
	}

	if translatedCount == 0 && firstErr != nil {
		return vtt, false, firstErr
	}

	for i, blockIdx := range cueIndices {
		cue := cues[i]
		var rebuilt strings.Builder
		if cue.header != "" {
			rebuilt.WriteString(cue.header)
			rebuilt.WriteByte('\n')
		}
		rebuilt.WriteString(cue.timing)
		rebuilt.WriteByte('\n')
		rebuilt.WriteString(translated[i])
		rawBlocks[blockIdx] = rebuilt.String()
	}

	finalVTT := strings.Join(rawBlocks, "\n\n")
	if firstErr == nil {
		writeSubtitleTranslateCache(key, finalVTT)
	}
	return finalVTT, false, firstErr
}

type subtitleResponseRecorder struct {
	header http.Header
	code   int
	body   strings.Builder
}

func newSubtitleResponseRecorder() *subtitleResponseRecorder {
	return &subtitleResponseRecorder{header: make(http.Header), code: http.StatusOK}
}

func (r *subtitleResponseRecorder) Header() http.Header  { return r.header }
func (r *subtitleResponseRecorder) WriteHeader(code int) { r.code = code }
func (r *subtitleResponseRecorder) Write(p []byte) (int, error) {
	return r.body.Write(p)
}
