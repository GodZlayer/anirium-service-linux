package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	rssBracketRe            = regexp.MustCompile(`\[[^\]]*\]|\((?i:\s*(?:1080p|720p|576p|540p|480p|360p|1440p|2160p|4k|web-?dl|webrip|bd|bdrip|bluray|dvdrip|hevc|x264|x265|h\.?264|h\.?265|avc|10bit|8bit|aac|flac|opus|ac3|eac3|dual[\s-]*audio|multi[\s-]*audio|multi[\s-]*sub|multisub|english[\s-]*(?:sub|subs|softsubs?|audio|dub)|eng[\s-]*(?:sub|subs|dub)|pt-?br|sub|dub|raws|batch|weekly|tri-?[áa]udio|legendado|(?:19|20)\d{2})[^)]*)\)`)
	rssParenGroupRe         = regexp.MustCompile(`\(([^()]+)\)`)
	rssBatchRangeRe         = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:ep\.?\s*|episodes?\s*)?(\d{1,4})\s*(?:-|~|to)\s*(\d{1,4})(?:\s*(?:合集|全集|完|fin|end|batch|complete))?(?:\b|[\s._\-\]\)]|$)`)
	rssBracketEpRe          = regexp.MustCompile(`\[\s*(?:(?i:ep\.?\s*))?(\d{1,4})(?:v\d)?\s*(?:(?i:end|fin|完))?\s*\]`)
	rssSeasonEpRe           = regexp.MustCompile(`(?i)\bS(\d{1,2})\s*E(\d{1,4})(?:v\d+)?\b`)
	rssNamedEpisodeRe       = regexp.MustCompile(`(?i)\b(?:episode|epis[oó]dio|ep)\.?\s*(\d{1,4})(?:v\d+)?\b`)
	rssSeasonNumberPrefixRe = regexp.MustCompile(`(?i)\b(?:season|temporada|s)\s*$`)
	rssEpDashRe             = regexp.MustCompile(`(?i)(?:^|[\s._-])(?:(?:episode|epis[oó]dio)\s*|ep\.?\s*|vol(?:ume)?\.?\s*|e|[#＃]\s*|-\s*)(\d{1,4})(?:v\d)?(?:\b|[\s._-]|$)`)
	rssCJKEpRe              = regexp.MustCompile(`第\s*(\d{1,4})\s*[話话集回]`)
	rssCodecNoiseRe         = regexp.MustCompile(`(?i)\b(?:[hx]\.?26[45]|aac\s*2\.0|ddp?\s*[25]\.[01]|flac\s*2\.0|ac-?3|eac-?3|no-ia|no-watermark)\b`)
	rssNoiseRe              = regexp.MustCompile(`(?i)\b(1080p|720p|576p|540p|480p|360p|1440p|2160p|4k|hevc|x264|x265|h264|h265|avc|10bit|8bit|webrip|web-dl|webdl|bluray|bdrip|dvdrip|remux|mkv|mp4|aac|aac2|flac|opus|ac3|eac3|mp3|truehd|dts|multisub|multi-sub|msub|msubs|softsubs|softsub|hardsubs|hardsub|subs|multi|dual|audio|dub|sub|vostfr|pt-br|ptbr|eng|english|jpn|raws|raw|batch|uncensored|censored|cr|amzn|nf|bili|iqiyi|pp|ov|weekly|veryslow)\b`)
	rssSeasonSuffixRe       = regexp.MustCompile(`(?i)(?:[\s:_-]+(?:season\s*\d+|\d+(?:st|nd|rd|th)\s+season|s\d{1,2}|part\s*\d+|cour\s*\d+))+\s*$`)
	rssFormatSuffixRe       = regexp.MustCompile(`(?i)(?:[\s:_-]+(?:the\s+animation|the\s+movie|ova|oad|ona))+\s*$`)
	rssStandalonePilotRe    = regexp.MustCompile(`(?i)\bpilot\s+(?:film|movie)\b`)
	rssURLHashRe            = regexp.MustCompile(`(?i)(?:^|/)([0-9a-f]{40})(?:\.torrent)?(?:$|\?)`)
	rssTokenRe              = regexp.MustCompile(`[\p{L}\p{N}]+`)
)

func rssTokenize(s string) []string {
	s = foldLatinDiacritics(s)
	s = rssCodecNoiseRe.ReplaceAllString(s, " ")
	s = strings.ToLower(strings.NewReplacer("'", "", "’", "", "`", "", "-", " ", "_", " ", ".", " ", ":", " ", "!", " ", "?", " ", "：", " ", "、", " ", ",", " ").Replace(s))
	raw := rssTokenRe.FindAllString(s, -1)
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		if t == "" || rssNoiseRe.MatchString(t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func rssStripFormatSuffix(title string) string {
	stripped := strings.TrimSpace(rssFormatSuffixRe.ReplaceAllString(title, ""))
	if stripped == "" || stripped == strings.TrimSpace(title) {
		return ""
	}
	toks := rssTokenize(stripped)
	if len(toks) >= 2 {
		return stripped
	}
	if containsCJKOrHangul(stripped) && len([]rune(stripped)) >= 3 {
		return stripped
	}
	return ""
}

func rssIsIgnoredBracketNum(n int) bool {
	if n <= 0 {
		return true
	}
	if n >= 1900 && n <= 2100 {
		return true
	}
	switch n {
	case 360, 480, 540, 576, 720, 1080, 1440, 2160:
		return true
	}
	return false
}

func rssExtractTitleAndEpisode(rawTitle string) (string, int, int, int, int) {
	// Detecta batch range antes de remover colchetes (ex: [01-13], [27-50 合集], 01 ~ 13, 01-04)
	epStart, epEnd := 0, 0
	titleForRange := rawTitle
	if loc := rssBatchRangeRe.FindStringSubmatchIndex(rawTitle); loc != nil {
		sNum, _ := strconv.Atoi(rawTitle[loc[2]:loc[3]])
		eNum, _ := strconv.Atoi(rawTitle[loc[4]:loc[5]])
		if sNum > 0 && eNum >= sNum && (eNum-sNum) <= 1500 && !(sNum >= 1900 && eNum <= 2100) && !rssSeasonNumberPrefixRe.MatchString(rawTitle[:loc[2]]) {
			epStart, epEnd = sNum, eNum
			titleForRange = strings.TrimSpace(rawTitle[:loc[0]])
		}
	}

	season := 0
	ep := 0
	bracketEpIdx := -1
	if epStart == 0 {
		for _, loc := range rssBracketEpRe.FindAllStringSubmatchIndex(titleForRange, -1) {
			n, _ := strconv.Atoi(titleForRange[loc[2]:loc[3]])
			if !rssIsIgnoredBracketNum(n) {
				ep = n
				bracketEpIdx = loc[0]
				break
			}
		}
	}

	cleaned := rssBracketRe.ReplaceAllString(titleForRange, " ")
	cleaned = strings.TrimSpace(cleaned)
	titlePart := cleaned

	if epStart == 0 {
		if loc := rssSeasonEpRe.FindStringSubmatchIndex(cleaned); loc != nil {
			season, _ = strconv.Atoi(cleaned[loc[2]:loc[3]])
			ep, _ = strconv.Atoi(cleaned[loc[4]:loc[5]])
			titlePart = strings.TrimSpace(cleaned[:loc[0]])
		} else if loc := rssCJKEpRe.FindStringSubmatchIndex(cleaned); loc != nil {
			ep, _ = strconv.Atoi(cleaned[loc[2]:loc[3]])
			titlePart = strings.TrimSpace(cleaned[:loc[0]])
		} else {
			all := rssEpDashRe.FindAllStringSubmatchIndex(cleaned, -1)
			if len(all) > 0 {
				last := all[len(all)-1]
				ep, _ = strconv.Atoi(cleaned[last[2]:last[3]])
				titlePart = strings.TrimSpace(cleaned[:last[0]])
			} else if ep > 0 && bracketEpIdx > 0 {
				titlePart = strings.TrimSpace(rssBracketRe.ReplaceAllString(titleForRange[:bracketEpIdx], " "))
			}
		}
	}
	if season == 0 && (epStart > 0 || ep > 0) {
		if loc := explicitSourceSeason.FindStringSubmatchIndex(titlePart); loc != nil {
			if strings.TrimSpace(titlePart[loc[1]:]) == "" {
				season, _ = strconv.Atoi(titlePart[loc[2]:loc[3]])
				titlePart = strings.TrimSpace(titlePart[:loc[0]])
			}
		}
	}
	titlePart = rssCodecNoiseRe.ReplaceAllString(titlePart, " ")
	titlePart = rssNoiseRe.ReplaceAllString(titlePart, " ")
	return strings.TrimSpace(titlePart), season, ep, epStart, epEnd
}

func rssExtractCandidateSegments(rawTitle string) []string {
	var segments []string
	seen := map[string]bool{}
	addSeg := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if !seen[s] {
			seen[s] = true
			segments = append(segments, s)
		}
	}

	// Collect parenthetical alternative titles from the full raw title (e.g. "(ながちち永井さん THE ANIMATION)"
	// or "(So What's Wrong with Getting Reborn as a Goblin?)").
	for _, m := range rssParenGroupRe.FindAllStringSubmatch(rawTitle, -1) {
		if len(m) < 2 {
			continue
		}
		inner := strings.TrimSpace(m[1])
		if inner == "" {
			continue
		}
		// Handle comma-separated parentheticals like "(Romaji Title, English-Sub)" or "(Title, Multi-Subs)"
		for _, part := range strings.Split(inner, ",") {
			tp, _, _, _, _ := rssExtractTitleAndEpisode(part)
			addSeg(tp)
			addSeg(part)
		}
	}

	// Split by "|" and "/" for bilingual/dual-title releases.
	pipeParts := strings.Split(rawTitle, "|")
	for _, pPart := range pipeParts {
		tp, _, _, _, _ := rssExtractTitleAndEpisode(pPart)
		addSeg(tp)
		// Also strip any remaining parentheticals from tp so "Romaji (English)" yields "Romaji"
		noParen := tp
		for {
			withoutGroup := rssParenGroupRe.ReplaceAllString(noParen, " ")
			if withoutGroup == noParen {
				break
			}
			noParen = withoutGroup
		}
		noParen = strings.TrimSpace(noParen)
		addSeg(noParen)
		for _, slashSeg := range strings.Split(noParen, "/") {
			addSeg(slashSeg)
		}
	}
	return segments
}

func rssItemMatchesRequest(rawTitle string, query PlaybackPrepareRequest) bool {
	candidates := make([]string, 0, 4+len(query.Aliases))
	candidates = append(candidates, query.TitleRomaji, query.Title, query.TitleEnglish, query.TitleNative)
	candidates = append(candidates, query.Aliases...)

	expectedSets := make([][]string, 0, len(candidates)*2)
	seenSig := make(map[string]struct{}, len(candidates)*2)
	currentSignatures := make(map[string]bool, len(candidates)*2)
	relatedSignatures := make(map[string]bool, len(query.RelatedTitles))
	addExpected := func(s string) {
		toks := rssTokenize(s)
		if len(toks) == 0 {
			return
		}
		sig := strings.Join(toks, " ")
		if _, dup := seenSig[sig]; dup {
			return
		}
		seenSig[sig] = struct{}{}
		expectedSets = append(expectedSets, toks)
	}
	for _, c := range candidates {
		addExpected(c)
		addExpected(spacedPinyinVariant(c))
		addExpected(strings.Join(strings.Fields(c), ""))
		if stripped := rssStripFormatSuffix(c); stripped != "" {
			addExpected(stripped)
		}
	}
	for _, tokens := range expectedSets {
		currentSignatures[strings.Join(tokens, " ")] = true
	}
	for _, title := range query.RelatedTitles {
		for _, form := range []string{title, spacedPinyinVariant(title), strings.Join(strings.Fields(title), "")} {
			sig := strings.Join(rssTokenize(form), " ")
			if sig != "" {
				relatedSignatures[sig] = true
				addExpected(form)
			}
		}
	}
	if len(expectedSets) == 0 {
		return false
	}

	titlePart, season, ep, epStart, epEnd := rssExtractTitleAndEpisode(rawTitle)
	if epStart > 0 {
		// A trailing number can be part of this work's exact title, e.g.
		// "Work 2 - 04". Only override the range when Core supplied that title.
		if loc := rssBatchRangeRe.FindStringSubmatchIndex(rawTitle); loc != nil {
			separator := strings.TrimSpace(rawTitle[loc[3]:loc[4]])
			candidate := strings.TrimSpace(rssBracketRe.ReplaceAllString(rawTitle[:loc[3]], " "))
			if separator == "-" && currentSignatures[strings.Join(rssTokenize(candidate), " ")] {
				titlePart, season, ep, epStart, epEnd = candidate, 0, epEnd, 0, 0
			}
		}
	}

	// If pipe-separated, also check per-segment episode/season when the full-string
	// extraction didn't find one (or picked up a trailing noise number).
	if strings.Contains(rawTitle, "|") && ep == 0 && epStart == 0 {
		for _, seg := range strings.Split(rawTitle, "|") {
			_, s2, e2, bs2, be2 := rssExtractTitleAndEpisode(seg)
			if bs2 > 0 || e2 > 0 {
				season, ep, epStart, epEnd = s2, e2, bs2, be2
				break
			}
		}
	}

	// 1. Validação exata de episódio (avulso ou dentro de intervalo batch 01-13)
	isMovie := query.Format == "MOVIE" && query.EpisodeCount == 1 && query.Episode <= 1
	isSingleEpSpecial := (query.Format == "OVA" || query.Format == "ONA" || query.Format == "SPECIAL" || ((query.Format == "" || query.Format == "UNKNOWN") && rssStandalonePilotRe.MatchString(rawTitle))) && query.EpisodeCount == 1 && query.Episode == 1
	allowRelatedTitle := false
	if isMovie && (season > 0 || ep > 0 || epStart > 0 || epEnd > 0) {
		return false
	}
	if !isMovie && query.Episode > 0 {
		for _, match := range rssSeasonEpRe.FindAllStringSubmatch(rawTitle, -1) {
			explicitSeason, _ := strconv.Atoi(match[1])
			explicitEpisode, _ := strconv.Atoi(match[2])
			localMatch := !query.SeasonUnverified && explicitSeason == query.Season && explicitEpisode == query.Episode
			mappedMatch := query.MappedSeason > 0 && explicitSeason == query.MappedSeason && explicitEpisode == query.MappedEpisode
			if !localMatch && !mappedMatch {
				return false
			}
		}
		for _, match := range explicitSourceSeason.FindAllStringSubmatch(rawTitle, -1) {
			explicitSeason, _ := strconv.Atoi(match[1])
			if (query.SeasonUnverified || explicitSeason != query.Season) && (query.MappedSeason < 1 || explicitSeason != query.MappedSeason) {
				return false
			}
		}
		for _, match := range rssNamedEpisodeRe.FindAllStringSubmatch(rawTitle, -1) {
			explicitEpisode, _ := strconv.Atoi(match[1])
			isRangeStart := epStart > 0 && explicitEpisode == epStart && epEnd >= epStart
			if !isRangeStart && explicitEpisode != query.Episode && (query.MappedEpisode < 1 || explicitEpisode != query.MappedEpisode) && (query.AbsoluteEpisode < 1 || explicitEpisode != query.AbsoluteEpisode) {
				return false
			}
		}
		mappedSeasonMatches := query.MappedSeason > 0 && season == query.MappedSeason &&
			(ep == query.MappedEpisode || (epStart > 0 && query.MappedEpisode >= epStart && query.MappedEpisode <= epEnd))
		allowRelatedTitle = mappedSeasonMatches || (season == 0 && ep > 0 && query.AbsoluteEpisode > 0 && query.AbsoluteEpisode != query.Episode && ep == query.AbsoluteEpisode)
		if season > 0 && ep > 0 && (query.SeasonUnverified || season != query.Season || ep != query.Episode) && (query.MappedSeason < 1 || season != query.MappedSeason || ep != query.MappedEpisode) {
			return false
		}
		inBatch := epStart > 0 && epEnd >= epStart &&
			((query.Episode >= epStart && query.Episode <= epEnd) ||
				(query.AbsoluteEpisode > 0 && query.AbsoluteEpisode >= epStart && query.AbsoluteEpisode <= epEnd) || mappedSeasonMatches)
		if !inBatch {
			if ep <= 0 {
				if !isSingleEpSpecial {
					return false
				}
			} else if ep != query.Episode && (query.AbsoluteEpisode <= 0 || ep != query.AbsoluteEpisode) && !(season > 0 && season == query.MappedSeason && ep == query.MappedEpisode) {
				return false
			}
		}
		reqSeason := query.Season
		if reqSeason < 1 {
			reqSeason = 1
		}
		if season > 0 && (query.SeasonUnverified || season != reqSeason) && !mappedSeasonMatches {
			return false
		}
		// When the torrent explicitly specifies S02E10 / S03E10 matching the
		// requested season, also accept the base title without "2nd/3rd Season".
		if season > 0 && ((!query.SeasonUnverified && season == reqSeason) || mappedSeasonMatches) {
			for _, c := range candidates {
				stripped := strings.TrimSpace(rssSeasonSuffixRe.ReplaceAllString(c, ""))
				if stripped == "" || stripped == c {
					continue
				}
				addExpected(stripped)
			}
		}
	}

	// 2. Validação estrita do título (suporta segmentos separados por "|" ou "/", e aliases entre parênteses)
	tokensEqual := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	matchesAnyExpected := func(gotTokens []string) bool {
		if len(gotTokens) == 0 {
			return false
		}
		if relatedSignatures[strings.Join(gotTokens, " ")] && !allowRelatedTitle {
			return false
		}
		for _, exp := range expectedSets {
			if tokensEqual(gotTokens, exp) {
				return true
			}
		}
		for i := range expectedSets {
			if !allowRelatedTitle && relatedSignatures[strings.Join(expectedSets[i], " ")] {
				continue
			}
			for j := range expectedSets {
				if i == j {
					continue
				}
				if !allowRelatedTitle && relatedSignatures[strings.Join(expectedSets[j], " ")] {
					continue
				}
				if len(gotTokens) == len(expectedSets[i])+len(expectedSets[j]) {
					combined := make([]string, 0, len(gotTokens))
					combined = append(combined, expectedSets[i]...)
					combined = append(combined, expectedSets[j]...)
					if tokensEqual(gotTokens, combined) {
						return true
					}
				}
			}
		}
		return false
	}

	if matchesAnyExpected(rssTokenize(titlePart)) {
		return true
	}
	for _, seg := range rssExtractCandidateSegments(rawTitle) {
		if matchesAnyExpected(rssTokenize(seg)) {
			return true
		}
	}
	return false
}

func isRSSProviderURL(raw string) bool {
	u := strings.ToLower(strings.TrimSpace(raw))
	if u == "" {
		return false
	}
	return strings.Contains(u, "{query}") ||
		strings.Contains(u, "page=rss") ||
		strings.HasSuffix(u, ".rss") ||
		strings.Contains(u, "/rss?")
}

type rssDocument struct {
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rssItem struct {
	Title     string `xml:"title"`
	Link      string `xml:"link"`
	GUID      string `xml:"guid"`
	InfoHash  string `xml:"infoHash"`
	Seeders   string `xml:"seeders"`
	Enclosure struct {
		URL string `xml:"url,attr"`
	} `xml:"enclosure"`
}

func rssItemMagnet(item rssItem) string {
	for _, candidate := range []string{item.Link, item.Enclosure.URL, item.GUID} {
		c := strings.TrimSpace(candidate)
		if strings.HasPrefix(strings.ToLower(c), "magnet:?") {
			if _, ok := normalizedMagnetHash(c); ok {
				return c
			}
		}
	}
	hash := strings.ToLower(strings.TrimSpace(item.InfoHash))
	if len(hash) != 40 {
		for _, candidate := range []string{item.Enclosure.URL, item.Link, item.GUID} {
			if m := rssURLHashRe.FindStringSubmatch(strings.TrimSpace(candidate)); len(m) > 1 {
				hash = strings.ToLower(m[1])
				break
			}
		}
	}
	if len(hash) == 40 {
		magnet := "magnet:?xt=urn:btih:" + hash
		if title := strings.TrimSpace(item.Title); title != "" {
			magnet += "&dn=" + url.QueryEscape(title)
		}
		if _, ok := normalizedMagnetHash(magnet); ok {
			return magnet
		}
	}
	return ""
}

func buildRSSSearchQueries(query PlaybackPrepareRequest) []string {
	seen := map[string]bool{}
	titles := []string{}
	addTitle := func(raw string) {
		clean := strings.NewReplacer("`", "'", "’", "'", "‘", "'").Replace(strings.TrimSpace(raw))
		if clean == "" || len([]rune(clean)) < 2 || len([]rune(clean)) > 140 {
			return
		}
		norm := normalizeIdentityTitle(clean)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		titles = append(titles, clean)
	}
	addTitle(query.TitleRomaji)
	addTitle(query.Title)
	addTitle(query.TitleEnglish)
	addTitle(query.TitleNative)
	for _, alias := range query.Aliases {
		addTitle(alias)
	}
	for _, title := range query.RelatedTitles {
		addTitle(title)
	}
	for _, title := range append([]string(nil), titles...) {
		addTitle(spacedPinyinVariant(title))
	}
	if len(titles) == 0 {
		return nil
	}

	out := []string{}
	seenQuery := map[string]bool{}
	addQuery := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" || seenQuery[q] {
			return
		}
		seenQuery[q] = true
		out = append(out, q)
	}
	isMovie := query.Format == "MOVIE" && query.EpisodeCount == 1 && query.Episode <= 1
	season := query.Season
	if season < 1 {
		season = 1
	}
	// Schedule each title's first form before its second, so a slow provider
	// cannot exhaust its time budget on one language or alias.
	perTitle := make([][]string, 0, len(titles))
	for _, title := range titles {
		forms := []string{}
		addForm := func(value string) { forms = append(forms, value) }
		if isMovie || query.Episode < 1 {
			addForm(title)
			if strippedFmt := rssStripFormatSuffix(title); strippedFmt != "" {
				addForm(strippedFmt)
			}
			perTitle = append(perTitle, forms)
			continue
		}
		addForm(fmt.Sprintf("%s %02d", title, query.Episode))
		if query.AbsoluteEpisode > 0 && query.AbsoluteEpisode != query.Episode {
			addForm(fmt.Sprintf("%s %02d", title, query.AbsoluteEpisode))
		}
		if !query.SeasonUnverified {
			addForm(fmt.Sprintf("%s S%02dE%02d", title, season, query.Episode))
		}
		if query.MappedSeason > 0 && query.MappedEpisode > 0 && (query.SeasonUnverified || query.MappedSeason != season || query.MappedEpisode != query.Episode) {
			addForm(fmt.Sprintf("%s S%02dE%02d", title, query.MappedSeason, query.MappedEpisode))
		}
		addForm(title)
		if strippedFmt := rssStripFormatSuffix(title); strippedFmt != "" {
			addForm(fmt.Sprintf("%s %02d", strippedFmt, query.Episode))
			addForm(strippedFmt)
		}
		stripped := strings.TrimSpace(rssSeasonSuffixRe.ReplaceAllString(title, ""))
		if stripped != "" && stripped != title && !query.SeasonUnverified {
			addForm(fmt.Sprintf("%s S%02dE%02d", stripped, season, query.Episode))
			addForm(fmt.Sprintf("%s Season %d %02d", stripped, season, query.Episode))
			addForm(fmt.Sprintf("%s %d %02d", stripped, season, query.Episode))
		}
		addForm(fmt.Sprintf("%s Episode %d", title, query.Episode))
		withoutApostrophe := strings.NewReplacer("'", "", "’", "", "‘", "", "`", "").Replace(title)
		if withoutApostrophe != title {
			addForm(fmt.Sprintf("%s %02d", withoutApostrophe, query.Episode))
		}
		if compact := strings.Join(strings.Fields(withoutApostrophe), ""); compact != withoutApostrophe && len([]rune(compact)) >= 5 {
			addForm(fmt.Sprintf("%s %02d", compact, query.Episode))
		}
		if query.AbsoluteEpisode > 0 && query.AbsoluteEpisode != query.Episode {
			if stripped != "" && stripped != title {
				addForm(fmt.Sprintf("%s %02d", stripped, query.AbsoluteEpisode))
			}
		}
		if query.MappedSeason > 0 && query.MappedEpisode > 0 && (query.SeasonUnverified || query.MappedSeason != season || query.MappedEpisode != query.Episode) {
			addForm(fmt.Sprintf("%s Season %d Episode %02d", title, query.MappedSeason, query.MappedEpisode))
			addForm(fmt.Sprintf("%s Temporada %d Episódio %02d", title, query.MappedSeason, query.MappedEpisode))
		}
		perTitle = append(perTitle, forms)
	}
	for round := 0; ; round++ {
		added := false
		for _, forms := range perTitle {
			if round < len(forms) {
				addQuery(forms[round])
				added = true
			}
		}
		if !added {
			break
		}
	}
	return out
}

func buildRSSEndpoint(templateURL, searchTerm string) string {
	encoded := url.QueryEscape(searchTerm)
	if strings.Contains(templateURL, "{query}") {
		return strings.ReplaceAll(templateURL, "{query}", encoded)
	}
	if strings.Contains(templateURL, "?") {
		return templateURL + "&q=" + encoded
	}
	return templateURL + "?q=" + encoded
}

func rssTitleAudioHint(title string) string {
	t := strings.ToLower(title)
	if strings.Contains(t, "dublado") ||
		strings.Contains(t, "pt-br") ||
		strings.Contains(t, "ptbr") ||
		strings.Contains(t, "portugues") ||
		strings.Contains(t, "português") {
		return "por"
	}
	if !isFrenchOnlyMultiTitle(t) && (strings.Contains(t, "multi-audio") ||
		strings.Contains(t, "multi audio") ||
		strings.Contains(t, ".multi.") ||
		strings.Contains(t, " multi ") ||
		strings.Contains(t, "[multi]") ||
		strings.HasSuffix(t, " multi")) {
		return "multi"
	}
	if strings.Contains(t, "dual-audio") ||
		strings.Contains(t, "dual audio") ||
		strings.Contains(t, ".dual.") ||
		strings.Contains(t, " dual ") ||
		strings.Contains(t, "[dual]") {
		return "dual"
	}
	return ""
}

func rssTitleVarietyBonus(title string) int {
	t := strings.ToLower(title)
	bonus := 0
	if isFrenchOnlyMultiTitle(t) {
		bonus += 150
	} else {
		hint := rssTitleAudioHint(title)
		switch hint {
		case "por":
			bonus += 2600
		case "multi":
			bonus += 2200
		case "dual":
			bonus += 900
		default:
			if strings.Contains(t, "multi-subs") || strings.Contains(t, "multisub") {
				bonus += 400
			}
		}
	}
	if strings.Contains(t, "xvid") || strings.HasSuffix(t, ".avi") {
		bonus -= 800
	}
	if (strings.Contains(t, "raw") && !strings.Contains(t, "erai-raws") && !strings.Contains(t, "tsundere-raws")) || strings.HasSuffix(t, ".ts") {
		bonus -= 300
	}
	return bonus
}

func searchRSSProvider(parent context.Context, server ProviderServer, query PlaybackPrepareRequest) []ProviderSearchResult {
	terms := buildRSSSearchQueries(query)
	if len(terms) == 0 {
		return nil
	}

	ctx := parent
	if ctx == nil {
		ctx = context.Background()
	}
	searchCtx, cancelSearch := context.WithCancel(ctx)
	defer cancelSearch()

	type scored struct {
		result  ProviderSearchResult
		seeders int
	}
	var (
		mu     sync.Mutex
		byHash = map[string]scored{}
		wg     sync.WaitGroup
		sem    = make(chan struct{}, 4)
	)
	firstResult := make(chan struct{}, 1)
	if exhaustiveProviderSearch(ctx) {
		firstResult = nil
	}
	wg.Add(len(terms))

	go func() {
	searchTerms:
		for index, term := range terms {
			select {
			case sem <- struct{}{}:
			case <-searchCtx.Done():
				for remaining := index; remaining < len(terms); remaining++ {
					wg.Done()
				}
				break searchTerms
			}
			go func(term string) {
				defer wg.Done()
				defer func() { <-sem }()

				endpoint := buildRSSEndpoint(server.ManifestURL, term)
				req, err := http.NewRequestWithContext(searchCtx, http.MethodGet, endpoint, nil)
				if err != nil {
					return
				}
				req.Header.Set("Accept", "application/rss+xml, application/xml, text/xml")
				resp, err := providerHTTPClient.Do(req)
				if err != nil {
					return
				}
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
				resp.Body.Close()
				if readErr != nil || resp.StatusCode != http.StatusOK {
					return
				}
				var doc rssDocument
				if err := xml.Unmarshal(body, &doc); err != nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				for _, item := range doc.Channel.Items {
					if !rssItemMatchesRequest(item.Title, query) {
						continue
					}
					magnet := rssItemMagnet(item)
					if magnet == "" {
						continue
					}
					hash, ok := normalizedMagnetHash(magnet)
					if !ok {
						continue
					}
					seeders, _ := strconv.Atoi(strings.TrimSpace(item.Seeders))
					if existing, exists := byHash[hash]; exists && existing.seeders >= seeders {
						continue
					}
					cleanTitle := strings.TrimSpace(item.Title)
					byHash[hash] = scored{
						result: ProviderSearchResult{
							Provider:        server.ID,
							Title:           cleanTitle,
							Magnet:          magnet,
							Seeders:         seeders,
							NeedsTitleMatch: true,
							AudioLangHint:   rssTitleAudioHint(cleanTitle),
						},
						seeders: seeders,
					}
					select {
					case firstResult <- struct{}{}:
					default:
					}
				}
			}(term)
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-firstResult:
		timer := time.NewTimer(providerResponseGrace)
		select {
		case <-done:
		case <-timer.C:
			cancelSearch()
			<-done
		case <-ctx.Done():
			cancelSearch()
			<-done
		}
		timer.Stop()
	case <-ctx.Done():
		cancelSearch()
		<-done
	}

	list := make([]scored, 0, len(byHash))
	for _, s := range byHash {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool {
		si := list[i].seeders + rssTitleVarietyBonus(list[i].result.Title)
		sj := list[j].seeders + rssTitleVarietyBonus(list[j].result.Title)
		if si != sj {
			return si > sj
		}
		return list[i].seeders > list[j].seeders
	})
	results := make([]ProviderSearchResult, 0, len(list))
	for _, s := range list {
		results = append(results, s.result)
	}
	return results
}
