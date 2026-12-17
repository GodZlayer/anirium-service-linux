package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Guarded by swarmMu, alongside the probed manifest metadata.
var probedStreams = map[string][]ffprobeStream{}
var probedSidecars = map[string][]string{}

type SubtitleTrack struct {
	ID          string `json:"id"`
	Language    string `json:"language"`
	Title       string `json:"title,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Ready       bool   `json:"ready,omitempty"`
	Primary     bool   `json:"primary,omitempty"`
	Forced      bool   `json:"forced,omitempty"`
	Default     bool   `json:"default,omitempty"`
	StreamIndex int    `json:"-"`
	Source      string `json:"-"`
	FilePath    string `json:"-"`
	CodecName   string `json:"-"`
}

// normalizeWebVTT accepts FFmpeg's identifier-free cues and preserves cue payloads.
func normalizeWebVTT(raw string, start float64) (string, error) {
	return normalizeWebVTTWindow(raw, start, 60)
}

func normalizeWebVTTWindow(raw string, start, span float64) (string, error) {
	if start < 0 {
		return raw, nil
	}
	if math.IsNaN(start) || math.IsInf(start, 0) || span <= 0 || math.IsNaN(span) || math.IsInf(span, 0) {
		return "", fmt.Errorf("invalid subtitle offset")
	}
	raw = strings.ReplaceAll(strings.TrimPrefix(raw, "\ufeff"), "\r\n", "\n")
	rawBlocks := strings.Split(strings.TrimSpace(raw), "\n\n")
	if len(rawBlocks) == 0 || (rawBlocks[0] != "WEBVTT" && !strings.HasPrefix(rawBlocks[0], "WEBVTT\n") && !strings.HasPrefix(rawBlocks[0], "WEBVTT ")) {
		return "", fmt.Errorf("invalid WebVTT header")
	}
	// Rejoin multi-paragraph cue payloads (e.g. ASS \N\N converted by FFmpeg into \n\n)
	// so split text fragments without "-->" do not abort normalization of the 60s window.
	blocks := make([]string, 0, len(rawBlocks))
	blocks = append(blocks, rawBlocks[0])
	for _, blk := range rawBlocks[1:] {
		trimmed := strings.TrimSpace(blk)
		if trimmed == "" {
			continue
		}
		lines := strings.Split(blk, "\n")
		first := strings.TrimSpace(lines[0])
		isMeta := first == "STYLE" || first == "REGION" || first == "NOTE" || strings.HasPrefix(first, "NOTE ")
		hasArrow := strings.Contains(lines[0], "-->") || (len(lines) > 1 && strings.Contains(lines[1], "-->"))
		if !isMeta && !hasArrow {
			if len(blocks) > 1 {
				prevFirst := strings.TrimSpace(strings.SplitN(blocks[len(blocks)-1], "\n", 2)[0])
				prevIsMeta := prevFirst == "STYLE" || prevFirst == "REGION" || prevFirst == "NOTE" || strings.HasPrefix(prevFirst, "NOTE ")
				if !prevIsMeta {
					blocks[len(blocks)-1] += "\n" + blk
					continue
				}
			}
			continue
		}
		blocks = append(blocks, blk)
	}
	var output strings.Builder
	output.WriteString(blocks[0] + "\n\n")
	offset := int64(math.Round(start * 1000))
	end := offset + int64(math.Round(span*1000))
	for _, block := range blocks[1:] {
		lines := strings.Split(block, "\n")
		first := strings.TrimSpace(lines[0])
		if first == "STYLE" || first == "REGION" || first == "NOTE" || strings.HasPrefix(first, "NOTE ") {
			output.WriteString(block + "\n\n")
			continue
		}
		timing := 0
		if !strings.Contains(lines[0], "-->") {
			timing = 1
		}
		if timing >= len(lines) {
			continue
		}
		parts := strings.SplitN(lines[timing], "-->", 2)
		if len(parts) != 2 {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) == 0 {
			continue
		}
		a, err := parseWebVTTMillis(strings.TrimSpace(parts[0]))
		if err != nil {
			return "", err
		}
		b, err := parseWebVTTMillis(fields[0])
		if err != nil {
			return "", err
		}
		if b <= a {
			continue
		}
		if b <= offset || a >= end {
			continue
		}
		if a < offset {
			a = offset
		}
		if b > end {
			b = end
		}
		if b <= a {
			continue
		}
		lines[timing] = formatWebVTTMillis(a-offset) + " --> " + formatWebVTTMillis(b-offset)
		if len(fields) > 1 {
			lines[timing] += " " + strings.Join(fields[1:], " ")
		}
		output.WriteString(strings.Join(lines, "\n") + "\n\n")
	}
	return output.String(), nil
}

// normalizeWebVTTWindowNaturalTail is like normalizeWebVTTWindow but preserves the
// natural end timestamp of cues starting inside [start, start+span) so dialogue is
// never chopped mid-sentence at 16s or 60s extraction boundaries.
func normalizeWebVTTWindowNaturalTail(content string, start, span float64) (string, error) {
	if start < 0 || span <= 0 {
		return normalizeWebVTTWindow(content, start, span)
	}
	offset := int64(math.Round(start * 1000))
	end := offset + int64(math.Round(span*1000))
	maxTailEnd := end + 15000
	normalized := strings.ReplaceAll(strings.TrimPrefix(content, "\ufeff"), "\r\n", "\n")
	if !strings.HasPrefix(normalized, "WEBVTT") {
		return "", fmt.Errorf("invalid WebVTT")
	}
	var output strings.Builder
	output.WriteString("WEBVTT\n\n")
	rawBlocks := strings.Split(normalized, "\n\n")
	for idx := 0; idx < len(rawBlocks); idx++ {
		block := strings.TrimSpace(rawBlocks[idx])
		if block == "" || strings.HasPrefix(block, "WEBVTT") {
			continue
		}
		if strings.HasPrefix(block, "NOTE") || strings.HasPrefix(block, "STYLE") {
			output.WriteString(block + "\n\n")
			continue
		}
		lines := strings.Split(block, "\n")
		timing := 0
		if !strings.Contains(lines[0], "-->") {
			timing = 1
		}
		if timing >= len(lines) {
			continue
		}
		parts := strings.SplitN(lines[timing], "-->", 2)
		if len(parts) != 2 {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) == 0 {
			continue
		}
		a, err := parseWebVTTMillis(strings.TrimSpace(parts[0]))
		if err != nil {
			return "", err
		}
		b, err := parseWebVTTMillis(fields[0])
		if err != nil {
			return "", err
		}
		if b <= a || b <= offset || a >= end {
			continue
		}
		if a < offset {
			a = offset
		}
		if b > maxTailEnd {
			b = maxTailEnd
		}
		if b <= a {
			continue
		}
		lines[timing] = formatWebVTTMillis(a-offset) + " --> " + formatWebVTTMillis(b-offset)
		if len(fields) > 1 {
			lines[timing] += " " + strings.Join(fields[1:], " ")
		}
		output.WriteString(strings.Join(lines, "\n") + "\n\n")
	}
	return output.String(), nil
}

func parseWebVTTMillis(value string) (int64, error) {
	parts := strings.Split(value, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, fmt.Errorf("invalid WebVTT timestamp")
	}
	var total int64
	for i, part := range parts {
		if i == len(parts)-1 {
			pieces := strings.Split(part, ".")
			if len(pieces) != 2 || len(pieces[0]) != 2 || len(pieces[1]) != 3 {
				return 0, fmt.Errorf("invalid WebVTT milliseconds")
			}
			sec, err := strconv.ParseInt(pieces[0], 10, 64)
			if err != nil || sec < 0 || sec >= 60 {
				return 0, fmt.Errorf("invalid WebVTT seconds")
			}
			ms, err := strconv.ParseInt(pieces[1], 10, 64)
			if err != nil || ms < 0 || ms > 999 {
				return 0, fmt.Errorf("invalid WebVTT milliseconds")
			}
			return (total*60+sec)*1000 + ms, nil
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return 0, fmt.Errorf("invalid WebVTT timestamp")
			}
		}
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n < 0 || (i > 0 && n >= 60) || n > 1000000 {
			return 0, fmt.Errorf("invalid WebVTT timestamp")
		}
		total = total*60 + n
	}
	return 0, fmt.Errorf("invalid WebVTT timestamp")
}

func formatWebVTTMillis(ms int64) string {
	if ms >= 3600000 {
		return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
	}
	return fmt.Sprintf("%02d:%02d.%03d", ms/60000, ms/1000%60, ms%1000)
}

var (
	brazilianSubtitlePattern = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:pt[-_]?br|br|brazil|brazilian|brasil|brasileir[oa])(?:$|[^a-z])`)
	europeanPorSubPattern    = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:pt[-_]?pt|portugal|european|europe|iberian)(?:$|[^a-z])`)
	latamSpaSubPattern       = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:es[-_]?419|latam|latin|latino|america)(?:$|[^a-z])`)
	europeanSpaSubPattern    = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:es[-_]?es|spain|espanha|european|europe|castilian)(?:$|[^a-z])`)
	sdhSubtitlePattern       = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:sdh|cc|closed[-_ ]captions?)(?:$|[^a-z])`)
	forcedSubtitlePattern    = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:forced|signs?|songs?|placas)(?:$|[^a-z])`)
	sidecarLanguageToken     = regexp.MustCompile(`(?i)(?:^|[ ._\[(-])(pt-br|por|pob|pt|eng|en|spa|es|jpn|ja|fra|fre|fr|deu|ger|de|ita|it|rus|ru|kor|ko|zho|chi|zh|ara|ar|hin|hi|tur|tr|nld|dut|nl|pol|pl|ukr|uk|tha|th|vie|vi|ind|id)(?:[ ._\])\-]|$)`)
)

// Never expose another episode's subtitles from a season batch. Unnumbered
// subtitles require a filename association, or a single-video container.
func selectEpisodeSidecars(paths []string, video string, wanted episodeContext) []string {
	result := []string{}
	videoCount := 0
	otherVideoNumbers := map[int]bool{}
	for _, path := range paths {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".mkv", ".mp4", ".webm", ".avi":
			videoCount++
			if path != video && !seasonEpisodePattern.MatchString(filepath.Base(path)) {
				if match := episodeNumberPattern.FindStringSubmatch(filepath.Base(path)); len(match) > 0 {
					number, _ := strconv.Atoi(match[1])
					otherVideoNumbers[number] = true
				}
			}
		}
	}
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(video), filepath.Ext(video)))
	videoNumber := 0
	if !seasonEpisodePattern.MatchString(filepath.Base(video)) {
		if match := episodeNumberPattern.FindStringSubmatch(filepath.Base(video)); len(match) > 0 {
			videoNumber, _ = strconv.Atoi(match[1])
		}
	}
	for _, path := range paths {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".srt", ".vtt", ".ass":
		default:
			continue
		}
		name := filepath.Base(path)
		if match := seasonEpisodePattern.FindStringSubmatch(name); len(match) > 0 {
			season, _ := strconv.Atoi(match[1])
			episode, _ := strconv.Atoi(match[2])
			if season == wanted.Season && episode == wanted.Episode {
				result = append(result, path)
			}
			continue
		}
		if match := episodeNumberPattern.FindStringSubmatch(name); len(match) > 0 {
			episode, _ := strconv.Atoi(match[1])
			if videoNumber > 0 && episode != videoNumber {
				continue
			}
			if videoNumber == 0 && otherVideoNumbers[episode] {
				continue
			}
			if episode == wanted.Episode || (wanted.AbsoluteEpisode > 0 && episode == wanted.AbsoluteEpisode) {
				result = append(result, path)
			}
			continue
		}
		subStem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
		associated := subStem == stem
		if strings.HasPrefix(subStem, stem) && len(subStem) > len(stem) {
			associated = strings.ContainsRune(" ._[-(", rune(subStem[len(stem)]))
		}
		if associated || videoCount == 1 {
			result = append(result, path)
		}
	}
	return result
}

func sidecarLanguage(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	match := sidecarLanguageToken.FindStringSubmatch(name)
	if len(match) > 1 {
		return canonicalLanguage(match[1])
	}
	return "und"
}

func stableMediaSourceSlot(source string, generation uint64) (int, bool) {
	prefix := fmt.Sprintf("media-%d-", generation)
	if !strings.HasPrefix(source, prefix) {
		return 0, false
	}
	slot, err := strconv.Atoi(strings.TrimPrefix(source, prefix))
	if err != nil || slot < 0 {
		return 0, false
	}
	return slot, true
}

// Caller holds swarmMu. Prefer smaller selected episode files to avoid making
// the default subtitle require a heavier torrent than the video. Keep every
// alternative and its source-derived ID; stable ties preserve discovery order.
var cachedDiskSubtitleTracks []SubtitleTrack

func subtitleTracksLocked() []SubtitleTrack {
	tracks := []SubtitleTrack{}
	for index, subtitle := range externalSubtitles {
		language := canonicalLanguage(subtitle.Language)
		if language == "" {
			language = "und"
		}
		tracks = append(tracks, SubtitleTrack{ID: fmt.Sprintf("external-%d-%d", playbackGeneration, index), Language: language, Title: subtitle.Title, Kind: "external", StreamIndex: -1})
	}
	realEmbeddedLangs := map[string]bool{}
	for _, source := range activeLinks {
		for _, stream := range probedStreams[source] {
			if stream.CodecType != "subtitle" {
				continue
			}
			if lang := canonicalLanguage(stream.Tags.Language); lang != "" {
				realEmbeddedLangs[lang] = true
			}
		}
	}
	for _, cached := range cachedDiskSubtitleTracks {
		if strings.HasPrefix(cached.ID, fmt.Sprintf("cached-%d-", playbackGeneration)) && (!realEmbeddedLangs[cached.Language] || cached.Source != "") {
			tracks = append(tracks, cached)
		}
	}
	for sourceIndex, source := range activeLinks {
		slot := sourceIndex
		if stableSlot, ok := stableMediaSourceSlot(source, playbackGeneration); ok {
			slot = stableSlot
		}
		for fileIndex, path := range probedSidecars[source] {
			base := filepath.Base(path)
			tracks = append(tracks, SubtitleTrack{ID: fmt.Sprintf("sidecar-%d-%d-%d", playbackGeneration, slot, fileIndex), Language: sidecarLanguage(path), Title: base, Kind: "sidecar", Forced: isForcedSubtitleTitle(base), StreamIndex: -1, Source: source, FilePath: path})
		}
		for _, stream := range probedStreams[source] {
			if stream.CodecType != "subtitle" {
				continue
			}
			// Bitmap subtitles need OCR, not conversion to WebVTT.
			switch stream.CodecName {
			case "subrip", "ass", "ssa", "webvtt", "mov_text", "text":
			default:
				continue
			}
			language := canonicalLanguage(stream.Tags.Language)
			if language == "" {
				language = "und"
			}
			forced := stream.Disposition.Forced != 0 || isForcedSubtitleTitle(stream.Tags.Title)
			tracks = append(tracks, SubtitleTrack{ID: fmt.Sprintf("subtitle-%d-%d-%d", playbackGeneration, slot, stream.Index), Language: language, Title: stream.Tags.Title, Kind: "embedded", Forced: forced, Default: stream.Disposition.Default != 0, StreamIndex: stream.Index, Source: source, CodecName: stream.CodecName})
		}
	}
	weights := make(map[string]int64)
	for _, track := range tracks {
		if track.Source != "" {
			weights[track.Source] = resolveMediaSource(track.Source).FileBytes
		}
	}
	sort.SliceStable(tracks, func(i, j int) bool {
		a, b := tracks[i], tracks[j]
		if a.Source == "" || b.Source == "" {
			return a.Source == "" && b.Source != ""
		}
		wa, wb := weights[a.Source], weights[b.Source]
		if wa <= 0 {
			return false
		}
		if wb <= 0 {
			return true
		}
		return wa < wb
	})
	return tracks
}

func isForcedSubtitleTitle(title string) bool {
	return forcedSubtitlePattern.MatchString(strings.TrimSpace(title))
}

func isSDHSubtitleTitle(title string) bool {
	return sdhSubtitlePattern.MatchString(strings.TrimSpace(title))
}

func isBrazilianPortugueseTitle(title string) bool {
	return brazilianSubtitlePattern.MatchString(strings.TrimSpace(title))
}

func manifestSubtitleVariantParts(track SubtitleTrack) (lang, region, flavor string) {
	lang = canonicalLanguage(track.Language)
	if lang == "" {
		lang = "und"
	}
	title := strings.TrimSpace(track.Title)
	lower := strings.ToLower(title)
	region = "default"
	switch lang {
	case "por":
		if isBrazilianPortugueseTitle(title) {
			region = "br"
		} else if europeanPorSubPattern.MatchString(title) {
			region = "pt"
		}
	case "spa":
		if latamSpaSubPattern.MatchString(title) {
			region = "latam"
		} else if europeanSpaSubPattern.MatchString(title) {
			region = "eu"
		}
	case "zho":
		if strings.Contains(lower, "simplif") || strings.Contains(lower, "chs") || strings.Contains(lower, "hans") {
			region = "simp"
		} else if strings.Contains(lower, "tradit") || strings.Contains(lower, "cht") || strings.Contains(lower, "hant") {
			region = "trad"
		}
	}
	flavor = "full"
	if track.Forced || isForcedSubtitleTitle(title) {
		flavor = "forced"
	} else if isSDHSubtitleTitle(title) {
		flavor = "sdh"
	}
	return lang, region, flavor
}

func manifestSubtitleVariantKey(track SubtitleTrack) string {
	lang, region, flavor := manifestSubtitleVariantParts(track)
	return lang + "|" + region + "|" + flavor
}

// Caller holds swarmMu. Enriches subtitle tracks with safe readiness/primary flags
// for Player Pro without mutating identity or exposing private torrent sources,
// and deduplicates secondary torrents against the active primary source.
var (
	currentSiteLanguages []SiteLanguageSpec // protected by swarmMu
	currentActiveLocale  string             // protected by swarmMu
)

func effectiveSiteLanguagesLocked() []SiteLanguageSpec {
	if len(currentSiteLanguages) > 0 {
		return append([]SiteLanguageSpec(nil), currentSiteLanguages...)
	}
	return []SiteLanguageSpec{
		{Code: "pt-BR", Label: "PT-BR", TranslatedTitle: "Português (Traduzida)"},
		{Code: "en-US", Label: "EN-US", TranslatedTitle: "English (Translated)"},
		{Code: "ja-JP", Label: "JA-JP", TranslatedTitle: "日本語 (翻訳)"},
		{Code: "es-ES", Label: "ES-ES", TranslatedTitle: "Español (Traducida)"},
		{Code: "fr-FR", Label: "FR-FR", TranslatedTitle: "Français (Traduite)"},
		{Code: "de-DE", Label: "DE-DE", TranslatedTitle: "Deutsch (Übersetzt)"},
	}
}

func selectBestTranslationBaseTrack(tracks []SubtitleTrack) *SubtitleTrack {
	var best *SubtitleTrack
	bestScore := -1
	for i := range tracks {
		t := &tracks[i]
		if strings.HasPrefix(t.ID, "translated-") {
			continue
		}
		lang := canonicalLanguage(t.Language)
		forced := isForcedSubtitleTitle(t.Title)
		score := 0
		if forced {
			score = 10
		} else {
			switch lang {
			case "eng":
				score = 100
			case "spa", "por", "fra", "deu", "ita", "nld", "pol", "ron", "swe", "dan", "nor", "fin", "ces", "hun", "tur":
				score = 80
			case "jpn", "zho", "kor", "rus", "ukr", "ara", "hin", "tha", "vie", "ind":
				score = 60
			default:
				if lang != "" && lang != "und" {
					score = 55
				} else {
					score = 40
				}
			}
		}
		if t.Ready {
			score += 5
			if t.Kind == "external" || t.Kind == "sidecar" {
				score += 100
			}
		}
		if t.Primary {
			score += 3
		}
		if score > bestScore {
			bestScore = score
			best = t
		}
	}
	return best
}

func hasReadyNativeFullSubtitleForLang(langCode string) (SubtitleTrack, bool) {
	target := canonicalLanguage(langCode)
	if target == "" || target == "und" {
		return SubtitleTrack{}, false
	}
	swarmMu.RLock()
	defer swarmMu.RUnlock()
	tracks := manifestSubtitleTracksLocked()
	for _, tr := range tracks {
		if strings.HasPrefix(tr.ID, "translated-") || tr.Forced || isForcedSubtitleTitle(tr.Title) {
			continue
		}
		if canonicalLanguage(tr.Language) != target {
			continue
		}
		if tr.Ready || tr.Kind == "external" || tr.Kind == "sidecar" {
			return tr, true
		}
	}
	return SubtitleTrack{}, false
}

func appendSiteTranslatedSubtitlesLocked(result []SubtitleTrack) []SubtitleTrack {
	if len(result) == 0 {
		return result
	}
	seenTarget := make(map[string]bool)
	for _, spec := range effectiveSiteLanguagesLocked() {
		canon := canonicalLanguage(spec.Code)
		if canon == "" || canon == "und" || seenTarget[canon] {
			continue
		}
		seenTarget[canon] = true
		candidates := make([]SubtitleTrack, 0, len(result))
		for _, track := range result {
			if canonicalLanguage(track.Language) != canon && !strings.HasPrefix(track.ID, "translated-") {
				candidates = append(candidates, track)
			}
		}
		base := selectBestTranslationBaseTrack(candidates)
		if base == nil {
			continue
		}
		title := strings.TrimSpace(spec.TranslatedTitle)
		if title == "" {
			label := strings.TrimSpace(spec.Label)
			if label == "" {
				label = strings.ToUpper(spec.Code)
			}
			title = label + " (Auto)"
		}
		translated := *base
		translated.ID = "translated-" + spec.Code + ":" + base.ID
		translated.Language = canon
		translated.Title = title
		result = append(result, translated)
	}
	return result
}

func manifestSubtitleTracksLocked() []SubtitleTrack {
	tracks := subtitleTracksLocked()
	if playbackInputs == nil {
		return tracks
	}
	primarySource := currentSubtitleVideoSourceLocked(playbackInputs)
	if primarySource == "" {
		primarySource = playbackInputs.primaryVideoSource()
	}
	if primarySource == "" {
		for _, source := range activeLinks {
			if len(probedStreams[source]) > 0 {
				primarySource = source
				break
			}
		}
	}
	bundle := playbackInputs.existingBundle()
	for i := range tracks {
		track := tracks[i]
		tracks[i].Primary = track.Source != "" && primarySource != "" && track.Source == primarySource
		ready := playbackInputs.hasCompleteSubtitle(track.ID)
		if !ready && bundle != nil {
			ready = bundle.hasTrackReadyOrFastHead(track.ID)
		}
		if !ready && track.StreamIndex >= 0 {
			_, ok0 := playbackInputs.cachedSubtitleWindow(subtitleWindowKey{source: track.Source, stream: track.StreamIndex, start: 0})
			_, okFull := playbackInputs.cachedSubtitleWindow(subtitleWindowKey{source: track.Source, stream: track.StreamIndex, start: -1})
			ready = ok0 || okFull
		}
		tracks[i].Ready = ready
	}

	primaryTracks := []SubtitleTrack{}
	externalAndSidecar := []SubtitleTrack{}
	secondaryCandidates := []SubtitleTrack{}
	primaryVariants := map[string]bool{}
	primaryFullLangs := map[string]bool{}
	primaryForcedLangs := map[string]bool{}

	for _, track := range tracks {
		if track.Primary && track.Kind == "embedded" {
			primaryTracks = append(primaryTracks, track)
			lang, _, flavor := manifestSubtitleVariantParts(track)
			primaryVariants[manifestSubtitleVariantKey(track)] = true
			if flavor == "full" {
				primaryFullLangs[lang] = true
			} else if flavor == "forced" {
				primaryForcedLangs[lang] = true
			}
			continue
		}
		if track.Kind == "external" || track.Kind == "sidecar" || track.StreamIndex < 0 {
			externalAndSidecar = append(externalAndSidecar, track)
			continue
		}
		secondaryCandidates = append(secondaryCandidates, track)
	}

	secondaryTracks := []SubtitleTrack{}
	seenSecondary := map[string]int{}
	for _, track := range secondaryCandidates {
		lang, region, flavor := manifestSubtitleVariantParts(track)
		key := lang + "|" + region + "|" + flavor
		if primaryVariants[key] {
			continue
		}
		if (flavor == "sdh" && primaryFullLangs[lang]) || (flavor == "forced" && primaryForcedLangs[lang]) {
			continue
		}
		if primaryFullLangs[lang] && region == "default" {
			continue
		}
		if existingIdx, seen := seenSecondary[key]; seen {
			if !secondaryTracks[existingIdx].Ready && track.Ready {
				secondaryTracks[existingIdx] = track
			}
			continue
		}
		seenSecondary[key] = len(secondaryTracks)
		secondaryTracks = append(secondaryTracks, track)
	}

	result := make([]SubtitleTrack, 0, len(primaryTracks)+len(externalAndSidecar)+len(secondaryTracks)+1)
	result = append(result, primaryTracks...)
	result = append(result, externalAndSidecar...)
	result = append(result, secondaryTracks...)
	if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" && len(result) > 0 {
		result = appendSiteTranslatedSubtitlesLocked(result)
	}
	return result
}

var knownCanonicalLanguages = map[string]string{
	"pt": "por", "pt-br": "por", "por": "por", "pob": "por", "português": "por", "português (brasil)": "por",
	"en": "eng", "eng": "eng", "english": "eng",
	"es": "spa", "spa": "spa", "español": "spa", "spanish": "spa",
	"ja": "jpn", "jpn": "jpn", "japanese": "jpn",
	"fr": "fra", "fra": "fra", "fre": "fra",
	"de": "deu", "deu": "deu", "ger": "deu",
	"it": "ita", "ita": "ita",
	"ru": "rus", "rus": "rus",
	"ko": "kor", "kor": "kor",
	"zh": "zho", "zho": "zho", "chi": "zho",
	"ar": "ara", "ara": "ara",
	"hi": "hin", "hin": "hin",
	"tr": "tur", "tur": "tur",
	"nl": "nld", "nld": "nld", "dut": "nld",
	"pl": "pol", "pol": "pol",
	"uk": "ukr", "ukr": "ukr",
	"th": "tha", "tha": "tha",
	"vi": "vie", "vie": "vie",
	"id": "ind", "ind": "ind",
	"cs": "ces", "ces": "ces", "cze": "ces",
	"sv": "swe", "swe": "swe",
	"da": "dan", "dan": "dan",
	"fi": "fin", "fin": "fin",
	"no": "nor", "nb": "nor", "nn": "nor", "nor": "nor", "nob": "nor", "nno": "nor",
	"el": "ell", "ell": "ell", "gre": "ell",
	"he": "heb", "iw": "heb", "heb": "heb",
	"hu": "hun", "hun": "hun",
	"ro": "ron", "ron": "ron", "rum": "ron",
	"bg": "bul", "bul": "bul",
	"hr": "hrv", "hrv": "hrv",
	"sr": "srp", "srp": "srp",
	"sk": "slk", "slk": "slk", "slo": "slk",
	"sl": "slv", "slv": "slv",
	"ca": "cat", "cat": "cat",
	"ms": "msa", "msa": "msa", "may": "msa",
	"tl": "fil", "fil": "fil", "tgl": "fil",
	"fa": "fas", "fas": "fas", "per": "fas",
	"bn": "ben", "ben": "ben",
	"ta": "tam", "tam": "tam",
	"te": "tel", "tel": "tel",
	"et": "est", "est": "est",
	"lv": "lav", "lav": "lav",
	"lt": "lit", "lit": "lit",
	"is": "isl", "isl": "isl", "ice": "isl",
	"af": "afr", "afr": "afr",
	"sw": "swa", "swa": "swa",
}

func canonicalLanguage(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if mapped, ok := knownCanonicalLanguages[value]; ok {
		return mapped
	}
	// Regional/script tags identify the same language for the playback menu.
	// Only fold tags whose base is a known language; preserve unknown metadata.
	if separator := strings.IndexAny(value, "-_"); separator > 0 {
		base := value[:separator]
		if mapped, ok := knownCanonicalLanguages[base]; ok {
			return mapped
		}
	}
	return value
}

func subtitleStreamIndex(streams []ffprobeStream, requested string) (int, bool) {
	if strings.TrimSpace(requested) == "" {
		return 0, false
	}
	for _, stream := range streams {
		if stream.CodecType != "subtitle" {
			continue
		}
		language := strings.TrimSpace(stream.Tags.Language)
		if language == "" {
			language = strings.TrimSpace(stream.Tags.Title)
		}
		if language == "" {
			language = "Original"
		}
		if canonicalLanguage(language) == canonicalLanguage(requested) {
			return stream.Index, true
		}
	}
	return 0, false
}

func subtitleExtractionArgs(input string, index int) []string {
	return []string{"-hide_banner", "-loglevel", "error", "-i", input, "-map", fmt.Sprintf("0:%d", index), "-c:s", "webvtt", "-f", "webvtt", "pipe:1"}
}

// A requested window is explicitly bounded, never advertised as a full track.
// Output timestamps are relative to start; the client adds that episode offset.
// -ss is placed before -i for progressive performance; -copyts ensures
// output absolute timestamps are explicitly deterministic.
func subtitleWindowExtractionArgs(input string, index int, start float64) []string {
	return subtitleWindowSpanExtractionArgs(input, index, start, 60)
}

func subtitleWindowSpanExtractionArgs(input string, index int, start, span float64) []string {
	// -ss and -t before -i limit demuxing to the requested window; -vn/-an avoid decoding A/V;
	// -copyts preserves input timestamps so output is deterministic.
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-copyts", "-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", span), "-i", input, "-vn", "-an", "-map", fmt.Sprintf("0:%d", index), "-to", fmt.Sprintf("%.3f", start+span), "-c:s", "webvtt", "-f", "webvtt", "pipe:1"}
}

func subtitleASSExtractionArgs(input string, index int) []string {
	return []string{"-hide_banner", "-loglevel", "error", "-i", input, "-map", fmt.Sprintf("0:%d", index), "-c:s", "ass", "-f", "ass", "pipe:1"}
}

func subtitleWindowSpanASSExtractionArgs(input string, index int, start, span float64) []string {
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-copyts", "-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", span), "-i", input, "-vn", "-an", "-map", fmt.Sprintf("0:%d", index), "-to", fmt.Sprintf("%.3f", start+span), "-c:s", "ass", "-f", "ass", "pipe:1"}
}

var (
	assPosRe      = regexp.MustCompile(`\\pos\(\s*([0-9.+-]+)\s*,\s*([0-9.+-]+)\s*\)`)
	assAlignRe    = regexp.MustCompile(`\\an([1-9])\b`)
	assDrawRe     = regexp.MustCompile(`\\p[1-9]\b`)
	assOverrideRe = regexp.MustCompile(`\{[^}]*\}`)
)

func formatVTTTimestamp(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	totalMs := int(math.Round(sec * 1000))
	h := totalMs / 3600000
	rem := totalMs % 3600000
	m := rem / 60000
	rem %= 60000
	s := rem / 1000
	ms := rem % 1000
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
	}
	return fmt.Sprintf("%02d:%02d.%03d", m, s, ms)
}

func parseASSTimestamp(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	s, err3 := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, false
	}
	return float64(h*3600+m*60) + s, true
}

// convertASSToWebVTT converts raw ASS/SSA subtitle output into WebVTT while
// preserving each overlapping Dialogue event as an independent cue and keeping
// style alignments (\an8 / Top) and free positioning (\pos) via VTT cue settings.
func convertASSToWebVTT(rawASS string) (string, bool) {
	if !strings.Contains(rawASS, "[Events]") || !strings.Contains(rawASS, "Dialogue:") {
		return "", false
	}
	playResX := 0.0
	playResY := 0.0
	styleAlign := map[string]int{}
	styleNameIdx := 0
	styleAlignIdx := -1
	eventStartIdx := 1
	eventEndIdx := 2
	eventStyleIdx := 3
	eventTextIdx := 9
	eventCols := 10
	section := ""

	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	cueCount := 0

	lines := strings.Split(strings.ReplaceAll(rawASS, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(line)
			continue
		}
		switch section {
		case "[script info]":
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, "playresx:") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line[len("playresx:"):]), 64); err == nil && v > 0 {
					playResX = v
				}
			} else if strings.HasPrefix(lower, "playresy:") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line[len("playresy:"):]), 64); err == nil && v > 0 {
					playResY = v
				}
			}
		case "[v4+ styles]", "[v4 styles]":
			if strings.HasPrefix(line, "Format:") {
				cols := strings.Split(line[len("Format:"):], ",")
				for idx, col := range cols {
					name := strings.ToLower(strings.TrimSpace(col))
					if name == "name" {
						styleNameIdx = idx
					} else if name == "alignment" {
						styleAlignIdx = idx
					}
				}
			} else if strings.HasPrefix(line, "Style:") {
				cols := strings.Split(line[len("Style:"):], ",")
				if styleNameIdx >= 0 && styleNameIdx < len(cols) && styleAlignIdx >= 0 && styleAlignIdx < len(cols) {
					sName := strings.ToLower(strings.TrimSpace(cols[styleNameIdx]))
					if alignVal, err := strconv.Atoi(strings.TrimSpace(cols[styleAlignIdx])); err == nil && alignVal >= 1 && alignVal <= 9 {
						styleAlign[sName] = alignVal
					}
				}
			}
		case "[events]":
			if strings.HasPrefix(line, "Format:") {
				cols := strings.Split(line[len("Format:"):], ",")
				eventCols = len(cols)
				for idx, col := range cols {
					switch strings.ToLower(strings.TrimSpace(col)) {
					case "start":
						eventStartIdx = idx
					case "end":
						eventEndIdx = idx
					case "style":
						eventStyleIdx = idx
					case "text":
						eventTextIdx = idx
					}
				}
			} else if strings.HasPrefix(line, "Dialogue:") {
				rest := strings.TrimSpace(line[len("Dialogue:"):])
				cols := strings.SplitN(rest, ",", eventCols)
				if len(cols) <= eventTextIdx || len(cols) <= eventEndIdx {
					continue
				}
				startSec, okStart := parseASSTimestamp(cols[eventStartIdx])
				endSec, okEnd := parseASSTimestamp(cols[eventEndIdx])
				if !okStart || !okEnd || endSec <= startSec {
					continue
				}
				rawText := cols[eventTextIdx]
				if assDrawRe.MatchString(rawText) {
					continue
				}
				styleName := ""
				if eventStyleIdx >= 0 && eventStyleIdx < len(cols) {
					styleName = strings.ToLower(strings.TrimSpace(cols[eventStyleIdx]))
				}
				effectiveAlign := styleAlign[styleName]
				if m := assAlignRe.FindStringSubmatch(rawText); len(m) == 2 {
					if v, err := strconv.Atoi(m[1]); err == nil {
						effectiveAlign = v
					}
				}
				hasPos := false
				posPct := 50.0
				linePct := 90.0
				if m := assPosRe.FindStringSubmatch(rawText); len(m) == 3 && playResX > 0 && playResY > 0 {
					x, errX := strconv.ParseFloat(m[1], 64)
					y, errY := strconv.ParseFloat(m[2], 64)
					if errX == nil && errY == nil {
						hasPos = true
						posPct = math.Max(0, math.Min(100, (x/playResX)*100))
						linePct = math.Max(0, math.Min(100, (y/playResY)*100))
					}
				}

				cleaned := rawText
				cleaned = strings.ReplaceAll(cleaned, `{\i1}`, "<i>")
				cleaned = strings.ReplaceAll(cleaned, `{\i0}`, "</i>")
				cleaned = strings.ReplaceAll(cleaned, `{\b1}`, "<b>")
				cleaned = strings.ReplaceAll(cleaned, `{\b0}`, "</b>")
				cleaned = assOverrideRe.ReplaceAllString(cleaned, "")
				cleaned = strings.ReplaceAll(cleaned, `\N`, "\n")
				cleaned = strings.ReplaceAll(cleaned, `\n`, "\n")
				cleaned = strings.ReplaceAll(cleaned, `\h`, " ")
				cleaned = strings.TrimSpace(cleaned)
				if cleaned == "" {
					continue
				}

				settings := ""
				if hasPos {
					settings = fmt.Sprintf(" line:%.1f%% position:%.1f%%", linePct, posPct)
				} else if effectiveAlign >= 7 && effectiveAlign <= 9 {
					settings = " line:8%"
				} else if effectiveAlign >= 4 && effectiveAlign <= 6 {
					settings = " line:50%"
				}
				if effectiveAlign == 1 || effectiveAlign == 4 || effectiveAlign == 7 {
					settings += " align:start"
				} else if effectiveAlign == 3 || effectiveAlign == 6 || effectiveAlign == 9 {
					settings += " align:end"
				}

				out.WriteString(formatVTTTimestamp(startSec))
				out.WriteString(" --> ")
				out.WriteString(formatVTTTimestamp(endSec))
				out.WriteString(settings)
				out.WriteString("\n")
				if effectiveAlign >= 1 && effectiveAlign <= 9 && (hasPos || effectiveAlign >= 4) {
					out.WriteString(fmt.Sprintf("{\\an%d}", effectiveAlign))
				}
				out.WriteString(cleaned)
				out.WriteString("\n\n")
				cueCount++
			}
		}
	}
	if cueCount == 0 {
		return "", false
	}
	return out.String(), true
}
