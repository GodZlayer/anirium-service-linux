package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Only Service turns catalogue context into index queries. Providers receive
// plain text and return index facts, not episode/media decisions.
type MinimalProviderSearch struct {
	Parameter string   `json:"parameter"`
	Response  string   `json:"response"`
	Fields    []string `json:"fields"`
}

type MinimalProviderResult struct {
	Title    string `json:"title"`
	Link     string `json:"link"`
	Seeders  *int   `json:"seeders"`
	Leechers *int   `json:"leechers"`
}

type malTitleMetadata struct {
	English  string
	Romaji   string
	Native   string
	Synonyms []string
}

var (
	malTitleCacheMu sync.Mutex
	malTitleCache   = map[int]malTitleMetadata{}

	seasonSuffixRegex   = regexp.MustCompile(`(?i)\b(?:\d+(?:st|nd|rd|th)\s+season|season\s*\d+|temporada\s*\d+|part\s*\d+|cour\s*\d+|s\d+)\b`)
	titleSplitDelimRe   = regexp.MustCompile(`(?:\s*:\s*|\s+[-–—~]\s+)`)
	pinyinCompoundPairs = [][2]string{
		{"xiongmao", "xiong mao"},
		{"xianwang", "xian wang"},
		{"doupo", "dou po"},
		{"cangqiong", "cang qiong"},
		{"tunshi", "tun shi"},
		{"xingkong", "xing kong"},
		{"fanren", "fan ren"},
		{"xiuxian", "xiu xian"},
		{"richang", "ri chang"},
		{"shenghuo", "sheng huo"},
	}
	pinyinInitials = []string{"zh", "ch", "sh", "b", "p", "m", "f", "d", "t", "n", "l", "g", "k", "h", "j", "q", "x", "r", "z", "c", "s", "y", "w", ""}
	pinyinFinals   = func() map[string]bool {
		finals := map[string]bool{}
		for _, final := range strings.Fields("a o e ai ei ao ou an en ang eng ong er i ia ie iao iu ian in iang ing iong u ua uo uai ui uan un uang ueng v ve van vn") {
			finals[final] = true
		}
		return finals
	}()
	diacriticReplacer = strings.NewReplacer(
		"ō", "o", "Ō", "O",
		"ū", "u", "Ū", "U",
		"ā", "a", "Ā", "A",
		"ī", "i", "Ī", "I",
		"ē", "e", "Ē", "E",
		"á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a",
		"Á", "A", "À", "A", "Â", "A", "Ã", "A", "Ä", "A",
		"é", "e", "è", "e", "ê", "e", "ë", "e",
		"É", "E", "È", "E", "Ê", "E", "Ë", "E",
		"í", "i", "ì", "i", "î", "i", "ï", "i",
		"Í", "I", "Ì", "I", "Î", "I", "Ï", "I",
		"ó", "o", "ò", "o", "ô", "o", "õ", "o", "ö", "o",
		"Ó", "O", "Ò", "O", "Ô", "O", "Õ", "O", "Ö", "O",
		"ú", "u", "ù", "u", "û", "u", "ü", "u",
		"Ú", "U", "Ù", "U", "Û", "U", "Ü", "U",
		"ç", "c", "Ç", "C",
		"ñ", "n", "Ñ", "N",
	)
	macronToDigraphReplacer = strings.NewReplacer(
		"ō", "ou", "Ō", "Ou",
		"ū", "uu", "Ū", "Uu",
	)
	digraphToShortReplacer = strings.NewReplacer(
		"ou", "o", "Ou", "O",
		"uu", "u", "Uu", "U",
	)
)

func foldLatinDiacritics(s string) string {
	return diacriticReplacer.Replace(s)
}

func containsCJKOrHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

// spacedPinyinVariant produces search candidates by splitting already known
// romanized words into two plausible syllables. It never changes letters.
func spacedPinyinVariant(title string) string {
	valid := func(s string) bool {
		for _, initial := range pinyinInitials {
			if strings.HasPrefix(s, initial) && pinyinFinals[strings.TrimPrefix(s, initial)] {
				return true
			}
		}
		return false
	}
	words := strings.Fields(title)
	changed := false
	for i, word := range words {
		lower := strings.ToLower(word)
		if len(lower) < 5 || len(lower) > 12 || strings.Trim(lower, "abcdefghijklmnopqrstuvwxyz") != "" {
			continue
		}
		for split := len(lower) - 2; split >= 2; split-- {
			if valid(lower[:split]) && valid(lower[split:]) {
				second := word[split:]
				if word[0] >= 'A' && word[0] <= 'Z' {
					second = strings.ToUpper(second[:1]) + second[1:]
				}
				words[i] = word[:split] + " " + second
				changed = true
				break
			}
		}
	}
	if !changed {
		return ""
	}
	return strings.Join(words, " ")
}

// enrichPlaybackTitlesFromMAL fills missing English, Native, and Synonym titles
// for MAL-identified anime via AniList GraphQL so torrent/subtitle queries cover global scripts.
func lookupMALTitleMetadata(ctx context.Context, malID int) (malTitleMetadata, bool) {
	if malID < 1 || os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return malTitleMetadata{}, false
	}
	malTitleCacheMu.Lock()
	meta, cached := malTitleCache[malID]
	malTitleCacheMu.Unlock()

	if !cached {
		body, err := json.Marshal(map[string]any{
			"query":     "query($idMal:Int){Media(idMal:$idMal,type:ANIME){idMal title{romaji english native} synonyms}}",
			"variables": map[string]int{"idMal": malID},
		})
		if err != nil {
			return malTitleMetadata{}, false
		}
		reqCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://graphql.anilist.co", bytes.NewReader(body))
		if err != nil {
			return malTitleMetadata{}, false
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "AniriumIntegration/2.3")
		resp, err := providerHTTPClient.Do(req)
		if err != nil {
			return malTitleMetadata{}, false
		}
		var payload struct {
			Data struct {
				Media *struct {
					MALID int `json:"idMal"`
					Title struct {
						Romaji  string `json:"romaji"`
						English string `json:"english"`
						Native  string `json:"native"`
					} `json:"title"`
					Synonyms []string `json:"synonyms"`
				} `json:"media"`
			} `json:"data"`
		}
		decodeErr := decodeProviderJSON(resp.Body, 512<<10, &payload)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decodeErr != nil || payload.Data.Media == nil || payload.Data.Media.MALID != malID {
			return malTitleMetadata{}, false
		}
		media := payload.Data.Media
		meta = malTitleMetadata{
			English:  strings.TrimSpace(media.Title.English),
			Romaji:   strings.TrimSpace(media.Title.Romaji),
			Native:   strings.TrimSpace(media.Title.Native),
			Synonyms: media.Synonyms,
		}
		malTitleCacheMu.Lock()
		if len(malTitleCache) >= 512 {
			malTitleCache = map[int]malTitleMetadata{}
		}
		malTitleCache[malID] = meta
		malTitleCacheMu.Unlock()
	}

	return meta, true
}

func enrichPlaybackTitlesFromMAL(ctx context.Context, query PlaybackPrepareRequest) PlaybackPrepareRequest {
	// Start related lookups before the active work so a slow response consumes
	// one shared window instead of delaying every related request in sequence.
	type relatedResult struct {
		index int
		meta  malTitleMetadata
		ok    bool
	}
	results := make(chan relatedResult, len(query.RelatedMALIDs))
	count := 0
	for index, id := range query.RelatedMALIDs {
		if id == query.MALID || id < 1 || index >= 8 {
			continue
		}
		count++
		go func(index, id int) {
			meta, ok := lookupMALTitleMetadata(ctx, id)
			results <- relatedResult{index, meta, ok}
		}(index, id)
	}
	meta, ok := lookupMALTitleMetadata(ctx, query.MALID)
	if !ok {
		meta = malTitleMetadata{}
	}

	if query.TitleEnglish == "" && meta.English != "" {
		query.TitleEnglish = meta.English
	}
	if query.TitleRomaji == "" && meta.Romaji != "" {
		query.TitleRomaji = meta.Romaji
	}
	if query.TitleNative == "" && meta.Native != "" {
		query.TitleNative = meta.Native
	}
	seenAlias := map[string]bool{}
	for _, existing := range []string{query.Title, query.TitleEnglish, query.TitleRomaji, query.TitleNative} {
		if existing != "" {
			seenAlias[strings.ToLower(strings.TrimSpace(existing))] = true
		}
	}
	for _, existing := range query.Aliases {
		if existing != "" {
			seenAlias[strings.ToLower(strings.TrimSpace(existing))] = true
		}
	}
	for _, candidate := range append([]string{meta.English, meta.Romaji, meta.Native}, meta.Synonyms...) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || len([]rune(candidate)) > 250 || len(query.Aliases) >= 48 {
			continue
		}
		key := strings.ToLower(candidate)
		if !seenAlias[key] {
			seenAlias[key] = true
			query.Aliases = append(query.Aliases, candidate)
		}
	}
	// Related titles remain separate: they require verified episode numbering.
	ordered := make([]relatedResult, len(query.RelatedMALIDs))
	for i := 0; i < count; i++ {
		result := <-results
		ordered[result.index] = result
	}
	seenRelated := map[string]bool{}
	for _, title := range query.RelatedTitles {
		seenRelated[strings.ToLower(strings.TrimSpace(title))] = true
	}
	for _, result := range ordered {
		if !result.ok {
			continue
		}
		for _, title := range append([]string{result.meta.English, result.meta.Romaji, result.meta.Native}, result.meta.Synonyms...) {
			title = strings.TrimSpace(title)
			key := strings.ToLower(title)
			if title != "" && len([]rune(title)) <= 250 && !seenRelated[key] && len(query.RelatedTitles) < 96 {
				seenRelated[key] = true
				query.RelatedTitles = append(query.RelatedTitles, title)
			}
		}
	}

	return query
}

func expandGlobalTitleVariants(query PlaybackPrepareRequest) []string {
	rawInputs := []string{query.Title, query.TitleEnglish, query.TitleRomaji, query.TitleNative}
	rawInputs = append(rawInputs, query.Aliases...)

	variants := []string{}
	seen := map[string]bool{}
	addVariant := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || len([]rune(value)) < 2 || len([]rune(value)) > 250 {
			return
		}
		key := strings.ToLower(value)
		if !seen[key] {
			seen[key] = true
			variants = append(variants, value)
		}
	}

	baseSeeds := []string{}
	addSeed := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || len([]rune(value)) > 250 {
			return
		}
		baseSeeds = append(baseSeeds, value)
		addVariant(value)

		stripped := strings.TrimSpace(seasonSuffixRegex.ReplaceAllString(value, ""))
		if stripped != "" && stripped != value {
			baseSeeds = append(baseSeeds, stripped)
			addVariant(stripped)
		}
	}

	for _, raw := range rawInputs {
		raw = strings.TrimSpace(raw)
		if raw == "" || len([]rune(raw)) > 250 {
			continue
		}
		addSeed(raw)
		if start := strings.Index(raw, "("); start != -1 {
			if end := strings.Index(raw[start:], ")"); end != -1 {
				inside := strings.TrimSpace(raw[start+1 : start+end])
				outside := strings.TrimSpace(raw[:start] + raw[start+end+1:])
				if len([]rune(inside)) >= 2 {
					addSeed(inside)
				}
				if len([]rune(outside)) >= 2 {
					addSeed(outside)
				}
			}
		}
	}

	// Expand derived forms (colon/dash parts, macron folding, Pinyin spacing)
	// in a secondary pass so primary canonical titles preserve priority order.
	for _, seed := range baseSeeds {
		if spaced := spacedPinyinVariant(seed); spaced != "" {
			addVariant(spaced)
		}
		withoutApostrophe := strings.NewReplacer("'", "", "’", "", "‘", "", "`", "").Replace(seed)
		if withoutApostrophe != seed {
			addVariant(withoutApostrophe)
		}
		if compact := strings.Join(strings.Fields(withoutApostrophe), ""); compact != withoutApostrophe && len([]rune(compact)) >= 5 {
			addVariant(compact)
		}
		if titleSplitDelimRe.MatchString(seed) {
			for _, part := range titleSplitDelimRe.Split(seed, -1) {
				part = strings.TrimSpace(part)
				if len([]rune(part)) >= 3 {
					addVariant(part)
					if stripped := strings.TrimSpace(seasonSuffixRegex.ReplaceAllString(part, "")); len([]rune(stripped)) >= 3 {
						addVariant(stripped)
					}
				}
			}
		}
		folded := foldLatinDiacritics(seed)
		if folded != seed {
			addVariant(folded)
		}
		digraph := macronToDigraphReplacer.Replace(seed)
		if digraph != seed {
			addVariant(foldLatinDiacritics(digraph))
		}
		if strings.Contains(seed, " ") {
			shortVowel := digraphToShortReplacer.Replace(seed)
			if shortVowel != seed {
				addVariant(foldLatinDiacritics(shortVowel))
			}
		}
		lower := strings.ToLower(seed)
		for _, pair := range pinyinCompoundPairs {
			if strings.Contains(lower, pair[0]) {
				addVariant(strings.ReplaceAll(lower, pair[0], pair[1]))
			}
			if strings.Contains(lower, pair[1]) {
				addVariant(strings.ReplaceAll(lower, pair[1], pair[0]))
			}
		}
	}
	return variants
}

func providerTextQueries(query PlaybackPrepareRequest) []string {
	if query.Season < 1 || query.Episode < 1 {
		return nil
	}
	queries := []string{}
	seen := map[string]bool{}
	perTitle := [][]string{}
	searchQuery := query
	searchQuery.Aliases = append(append([]string(nil), query.Aliases...), query.RelatedTitles...)
	for _, alias := range expandGlobalTitleVariants(searchQuery) {
		var templates []string
		if containsCJKOrHangul(alias) {
			templates = []string{
				fmt.Sprintf("%s %02d", alias, query.Episode),
				alias,
			}
		} else {
			templates = []string{
				fmt.Sprintf("%s - %02d", alias, query.Episode),
				fmt.Sprintf("%s %02d", alias, query.Episode),
				alias,
			}
			if !query.SeasonUnverified {
				templates = append([]string{fmt.Sprintf("%s S%02dE%02d", alias, query.Season, query.Episode)}, templates...)
			}
		}
		additional := []string{}
		if query.MappedSeason > 0 && query.MappedEpisode > 0 && (query.SeasonUnverified || query.MappedSeason != query.Season || query.MappedEpisode != query.Episode) {
			additional = append(additional, fmt.Sprintf("%s S%02dE%02d", alias, query.MappedSeason, query.MappedEpisode))
			templates = append(templates, fmt.Sprintf("%s Season %d Episode %02d", alias, query.MappedSeason, query.MappedEpisode), fmt.Sprintf("%s Temporada %d Episódio %02d", alias, query.MappedSeason, query.MappedEpisode))
		}
		if query.AbsoluteEpisode > 0 && query.AbsoluteEpisode != query.Episode {
			additional = append(additional, fmt.Sprintf("%s - %02d", alias, query.AbsoluteEpisode), fmt.Sprintf("%s %02d", alias, query.AbsoluteEpisode))
		}
		templates = append(append(append([]string{}, templates[:1]...), additional...), templates[1:]...)
		perTitle = append(perTitle, templates)
	}
	for round := 0; ; round++ {
		added := false
		for _, templates := range perTitle {
			if round < len(templates) {
				text := templates[round]
				added = true
				if !seen[text] {
					seen[text] = true
					queries = append(queries, text)
				}
			}
		}
		if !added {
			break
		}
	}
	return queries
}

func (contract MinimalProviderSearch) supported() bool {
	if contract.Parameter != "q" || contract.Response != "results" {
		return false
	}
	for _, field := range []string{"title", "link", "seeders", "leechers"} {
		if !containsString(contract.Fields, field) {
			return false
		}
	}
	return true
}
