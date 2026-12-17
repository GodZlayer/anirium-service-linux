package main

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	assComplementaryStyleRe = regexp.MustCompile(`(?i)(?:^|[^a-z])(sign|signs|placa|placas|tela|title|titulo|song|songs|op|ed|opening|ending|typeset|ts|note|nota|screen|board|caption|info|insert|bg|background)(?:$|[^a-z])`)
	assOverrideBlockRe      = regexp.MustCompile(`\{[^}]*\}`)
	assPosTagRe             = regexp.MustCompile(`\\pos\(\s*([-+]?\d+(?:\.\d+)?)\s*,\s*([-+]?\d+(?:\.\d+)?)\s*\)`)
	assMoveTagRe            = regexp.MustCompile(`\\move\(\s*([-+]?\d+(?:\.\d+)?)\s*,\s*([-+]?\d+(?:\.\d+)?)\s*,`)
	assAnTagRe              = regexp.MustCompile(`\\an([1-9])`)
	assLegacyATagRe         = regexp.MustCompile(`\\a(1[01]|[1-9])(?:[^0-9]|$)`)
	assDrawingSpanRe        = regexp.MustCompile(`\{[^}]*\\p[1-9][^}]*\}[^{]*(?:\{[^}]*\\p0[^}]*\}|$)`)
	assDrawingTagRe         = regexp.MustCompile(`\\p([1-9])`)
	assDrawingOffRe         = regexp.MustCompile(`\\p0`)
)

type assStyleInfo struct {
	Name      string
	Alignment int // normalized ASS numpad 1..9
	FontSize  float64
	MarginL   float64
	MarginR   float64
	MarginV   float64
}

func normalizeSSALegacyAlignment(a int) int {
	switch a {
	case 1:
		return 1
	case 2:
		return 2
	case 3:
		return 3
	case 5:
		return 7
	case 6:
		return 8
	case 7:
		return 9
	case 9:
		return 4
	case 10:
		return 5
	case 11:
		return 6
	default:
		return 2
	}
}

func parseASSTimestampSeconds(raw string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, e1 := strconv.Atoi(parts[0])
	m, e2 := strconv.Atoi(parts[1])
	secParts := strings.Split(parts[2], ".")
	if e1 != nil || e2 != nil || len(secParts) != 2 {
		return 0, false
	}
	s, e3 := strconv.Atoi(secParts[0])
	csStr := secParts[1]
	for len(csStr) < 3 {
		csStr += "0"
	}
	if len(csStr) > 3 {
		csStr = csStr[:3]
	}
	ms, e4 := strconv.Atoi(csStr)
	if e3 != nil || e4 != nil || h < 0 || m < 0 || s < 0 || ms < 0 {
		return 0, false
	}
	return float64(h*3600+m*60+s) + float64(ms)/1000.0, true
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 50
	}
	if v < 4 {
		return 4
	}
	if v > 96 {
		return 96
	}
	return math.Round(v*10) / 10
}

func alignStringFromNumpad(an int) string {
	switch an {
	case 1, 4, 7:
		return "start"
	case 3, 6, 9:
		return "end"
	default:
		return "center"
	}
}

// convertASSToEnrichedWebVTT parses ASS/SSA preserving screen positioning
// (\an1..9, \pos, \move, style alignment), stripping vector drawings (\p1),
// classifying complementary/sign cues, and promoting overlapping secondary cues.
func convertASSToEnrichedWebVTT(assContent string, trackForced bool) (string, bool) {
	text := strings.ReplaceAll(strings.TrimPrefix(assContent, "\ufeff"), "\r\n", "\n")
	if !strings.Contains(text, "[Events]") && !strings.Contains(text, "Dialogue:") {
		return "", false
	}

	playResX := 384.0
	playResY := 288.0
	hasPlayResX := false
	hasPlayResY := false
	styles := map[string]assStyleInfo{}
	var styleFields []string
	var eventFields []string
	section := ""
	isV4Legacy := false

	// Pre-scan [Script Info] PlayRes and max \pos/\move coordinates so scripts
	// that omit PlayResX/Y (or declare mismatched PlayRes) auto-scale accurately
	// instead of flinging bottom dialogues to the top-left corner.
	maxPosX, maxPosY := 0.0, 0.0
	preSection := ""
	for _, rawLine := range strings.Split(text, "\n") {
		l := strings.TrimSpace(rawLine)
		if l == "" || strings.HasPrefix(l, ";") {
			continue
		}
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			preSection = strings.ToLower(strings.TrimSpace(l[1 : len(l)-1]))
			continue
		}
		if preSection == "script info" {
			lower := strings.ToLower(l)
			if strings.HasPrefix(lower, "playresx:") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(l[9:]), 64); err == nil && v > 0 {
					playResX = v
					hasPlayResX = true
				}
			} else if strings.HasPrefix(lower, "playresy:") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(l[9:]), 64); err == nil && v > 0 {
					playResY = v
					hasPlayResY = true
				}
			}
		} else if preSection == "events" && strings.HasPrefix(l, "Dialogue:") {
			for _, blk := range assOverrideBlockRe.FindAllString(l, -1) {
				if m := assPosTagRe.FindStringSubmatch(blk); len(m) == 3 {
					if x, err := strconv.ParseFloat(m[1], 64); err == nil && x > maxPosX {
						maxPosX = x
					}
					if y, err := strconv.ParseFloat(m[2], 64); err == nil && y > maxPosY {
						maxPosY = y
					}
				} else if m := assMoveTagRe.FindStringSubmatch(blk); len(m) == 3 {
					if x, err := strconv.ParseFloat(m[1], 64); err == nil && x > maxPosX {
						maxPosX = x
					}
					if y, err := strconv.ParseFloat(m[2], 64); err == nil && y > maxPosY {
						maxPosY = y
					}
				}
			}
		}
	}
	if (!hasPlayResX || !hasPlayResY) && (maxPosX > playResX*1.05 || maxPosY > playResY*1.05) ||
		(hasPlayResX && hasPlayResY && (maxPosX > playResX*1.25 || maxPosY > playResY*1.25)) {
		if maxPosX <= 640 && maxPosY <= 368 {
			playResX, playResY = 640.0, 360.0
		} else if maxPosX <= 640 && maxPosY <= 480 {
			playResX, playResY = 640.0, 480.0
		} else if maxPosX <= 1280 && maxPosY <= 720 {
			playResX, playResY = 1280.0, 720.0
		} else {
			playResX, playResY = 1920.0, 1080.0
		}
	}

	type parsedASSEvent struct {
		cue        subtitleCue
		layer      int
		styleLower string
		explicit   bool
	}
	events := []parsedASSEvent{}

	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if section == "v4 styles" {
				isV4Legacy = true
			}
			continue
		}
		switch section {
		case "script info":
			lower := strings.ToLower(line)
			if strings.HasPrefix(lower, "playresx:") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line[9:]), 64); err == nil && v > 0 {
					playResX = v
				}
			} else if strings.HasPrefix(lower, "playresy:") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line[9:]), 64); err == nil && v > 0 {
					playResY = v
				}
			}
		case "v4+ styles", "v4 styles":
			if strings.HasPrefix(line, "Format:") {
				rawCols := strings.Split(line[7:], ",")
				styleFields = make([]string, len(rawCols))
				for i, c := range rawCols {
					styleFields[i] = strings.ToLower(strings.TrimSpace(c))
				}
			} else if strings.HasPrefix(line, "Style:") && len(styleFields) > 0 {
				cols := strings.Split(line[6:], ",")
				info := assStyleInfo{Alignment: 2}
				for i, field := range styleFields {
					if i >= len(cols) {
						break
					}
					val := strings.TrimSpace(cols[i])
					switch field {
					case "name":
						info.Name = val
					case "alignment":
						if a, err := strconv.Atoi(val); err == nil {
							if isV4Legacy {
								info.Alignment = normalizeSSALegacyAlignment(a)
							} else if a >= 1 && a <= 9 {
								info.Alignment = a
							}
						}
					case "fontsize":
						if fs, err := strconv.ParseFloat(val, 64); err == nil && fs > 0 {
							info.FontSize = fs
						}
					case "marginl":
						if ml, err := strconv.ParseFloat(val, 64); err == nil && ml >= 0 {
							info.MarginL = ml
						}
					case "marginr":
						if mr, err := strconv.ParseFloat(val, 64); err == nil && mr >= 0 {
							info.MarginR = mr
						}
					case "marginv":
						if mv, err := strconv.ParseFloat(val, 64); err == nil && mv >= 0 {
							info.MarginV = mv
						}
					}
				}
				if info.Name != "" {
					styles[strings.ToLower(info.Name)] = info
				}
			}
		case "events":
			if strings.HasPrefix(line, "Format:") {
				rawCols := strings.Split(line[7:], ",")
				eventFields = make([]string, len(rawCols))
				for i, c := range rawCols {
					eventFields[i] = strings.ToLower(strings.TrimSpace(c))
				}
			} else if strings.HasPrefix(line, "Dialogue:") && len(eventFields) > 0 {
				payload := line[9:]
				cols := strings.SplitN(payload, ",", len(eventFields))
				if len(cols) < len(eventFields) {
					continue
				}
				var startStr, endStr, styleName, actorName, rawText string
				var evMarginL, evMarginR, evMarginV float64
				layer := 0
				for i, field := range eventFields {
					val := strings.TrimSpace(cols[i])
					switch field {
					case "layer":
						layer, _ = strconv.Atoi(val)
					case "start":
						startStr = val
					case "end":
						endStr = val
					case "style":
						styleName = val
					case "name", "actor":
						actorName = val
					case "marginl":
						if v, err := strconv.ParseFloat(val, 64); err == nil && v > 0 {
							evMarginL = v
						}
					case "marginr":
						if v, err := strconv.ParseFloat(val, 64); err == nil && v > 0 {
							evMarginR = v
						}
					case "marginv":
						if v, err := strconv.ParseFloat(val, 64); err == nil && v > 0 {
							evMarginV = v
						}
					case "text":
						rawText = cols[i]
					}
				}
				startSec, ok1 := parseASSTimestampSeconds(startStr)
				endSec, ok2 := parseASSTimestampSeconds(endStr)
				if !ok1 || !ok2 || endSec <= startSec {
					continue
				}

				// Strip vector drawing spans {\p1}...{\p0} cleanly so mixed drawing+text
				// events keep their readable text without leaking raw path commands.
				if assDrawingTagRe.MatchString(rawText) {
					if !assDrawingOffRe.MatchString(rawText) {
						continue
					}
					rawText = assDrawingSpanRe.ReplaceAllString(rawText, "")
					if strings.TrimSpace(rawText) == "" {
						continue
					}
				}

				styleInfo, hasStyle := styles[strings.ToLower(styleName)]
				an := 2
				effMarginV := evMarginV
				if hasStyle {
					an = styleInfo.Alignment
					if effMarginV == 0 {
						effMarginV = styleInfo.MarginV
					}
				}
				_ = evMarginL
				_ = evMarginR
				hasExplicitPos := false
				var linePct, posPct float64

				overrides := assOverrideBlockRe.FindAllString(rawText, -1)
				for _, blk := range overrides {
					if m := assAnTagRe.FindStringSubmatch(blk); len(m) == 2 {
						if v, err := strconv.Atoi(m[1]); err == nil && v >= 1 && v <= 9 {
							an = v
						}
					} else if m := assLegacyATagRe.FindStringSubmatch(blk); len(m) == 2 {
						if v, err := strconv.Atoi(m[1]); err == nil {
							an = normalizeSSALegacyAlignment(v)
						}
					}
					if m := assPosTagRe.FindStringSubmatch(blk); len(m) == 3 {
						x, e1 := strconv.ParseFloat(m[1], 64)
						y, e2 := strconv.ParseFloat(m[2], 64)
						if e1 == nil && e2 == nil && playResX > 0 && playResY > 0 {
							posPct = clampPercent((x / playResX) * 100.0)
							linePct = clampPercent((y / playResY) * 100.0)
							hasExplicitPos = true
						}
					} else if !hasExplicitPos {
						if m := assMoveTagRe.FindStringSubmatch(blk); len(m) == 3 {
							x, e1 := strconv.ParseFloat(m[1], 64)
							y, e2 := strconv.ParseFloat(m[2], 64)
							if e1 == nil && e2 == nil && playResX > 0 && playResY > 0 {
								posPct = clampPercent((x / playResX) * 100.0)
								linePct = clampPercent((y / playResY) * 100.0)
								hasExplicitPos = true
							}
						}
					}
				}

				// Preserve safe inline italic/bold tags while stripping all other ASS override blocks.
				withInline := assOverrideBlockRe.ReplaceAllStringFunc(rawText, func(blk string) string {
					var out strings.Builder
					if strings.Contains(blk, `\i1`) {
						out.WriteString("<i>")
					} else if strings.Contains(blk, `\i0`) {
						out.WriteString("</i>")
					}
					if strings.Contains(blk, `\b1`) {
						out.WriteString("<b>")
					} else if strings.Contains(blk, `\b0`) {
						out.WriteString("</b>")
					}
					if strings.Contains(blk, `\u1`) {
						out.WriteString("<u>")
					} else if strings.Contains(blk, `\u0`) {
						out.WriteString("</u>")
					}
					return out.String()
				})
				clean := strings.NewReplacer(`\N`, "\n", `\n`, "\n", `\h`, " ").Replace(withInline)
				clean = strings.TrimSpace(clean)
				if strings.Count(clean, "<i>") > strings.Count(clean, "</i>") {
					clean += "</i>"
				}
				if strings.Count(clean, "<b>") > strings.Count(clean, "</b>") {
					clean += "</b>"
				}
				if strings.Count(clean, "<u>") > strings.Count(clean, "</u>") {
					clean += "</u>"
				}
				if clean == "" || clean == "<i></i>" || clean == "<b></b>" || clean == "<u></u>" {
					continue
				}

				isSignStyle := trackForced ||
					assComplementaryStyleRe.MatchString(styleName) ||
					assComplementaryStyleRe.MatchString(actorName)

				// Only absorb centered bottom-dock dialogue (\an2) with \pos in the standard
				// bottom-center band; preserve left/right-anchored (\an1/\an3) positioned cues!
				if hasExplicitPos && !isSignStyle && an == 2 && linePct >= 78.0 && posPct >= 40.0 && posPct <= 60.0 {
					hasExplicitPos = false
				}

				zone := "bottom"
				align := alignStringFromNumpad(an)
				var linePtr, posPtr *float64
				if hasExplicitPos {
					zone = "pos"
					lp, pp := linePct, posPct
					linePtr, posPtr = &lp, &pp
				} else if an >= 7 && an <= 9 {
					zone = "top"
					lp := 8.0
					if effMarginV > 0 && playResY > 0 {
						marginPct := (effMarginV / playResY) * 100.0
						if marginPct > 12.0 && marginPct < 45.0 {
							lp = clampPercent(marginPct)
						}
					}
					linePtr = &lp
				} else if an >= 4 && an <= 6 {
					zone = "pos"
					lp := 50.0
					pp := 50.0
					if an == 4 {
						pp = 10.0
					} else if an == 6 {
						pp = 90.0
					}
					linePtr, posPtr = &lp, &pp
				} else if effMarginV > 0 && playResY > 0 {
					marginPct := (effMarginV / playResY) * 100.0
					if marginPct >= 22.0 && marginPct <= 75.0 {
						zone = "pos"
						lp := clampPercent(100.0 - marginPct)
						pp := 50.0
						if an == 1 {
							pp = 10.0
						} else if an == 3 {
							pp = 90.0
						}
						linePtr, posPtr = &lp, &pp
					}
				}

				role := "dialogue"
				if isSignStyle || hasExplicitPos || an >= 4 {
					role = "complementary"
				}

				events = append(events, parsedASSEvent{
					cue: subtitleCue{
						Start:  startSec,
						End:    endSec,
						Text:   clean,
						Zone:   zone,
						Role:   role,
						Line:   linePtr,
						Pos:    posPtr,
						Align:  align,
						Anchor: an,
					},
					layer:      layer,
					styleLower: strings.ToLower(styleName),
					explicit:   hasExplicitPos,
				})
			}
		}
	}

	if len(events) == 0 {
		return "", false
	}

	sort.SliceStable(events, func(i, j int) bool {
		if events[i].cue.Start != events[j].cue.Start {
			return events[i].cue.Start < events[j].cue.Start
		}
		return events[i].cue.End < events[j].cue.End
	})

	// Simultaneous bottom dialogues stay in the bottom subtitle dock (stacked
	// vertically by the player), never ejected to the top or misclassified as complementary.

	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, ev := range events {
		c := ev.cue
		startMs := int64(math.Round(c.Start * 1000))
		endMs := int64(math.Round(c.End * 1000))
		if endMs <= startMs {
			continue
		}
		b.WriteString(formatWebVTTMillis(startMs))
		b.WriteString(" --> ")
		b.WriteString(formatWebVTTMillis(endMs))
		if c.Line != nil {
			b.WriteString(fmt.Sprintf(" line:%.1f%%", *c.Line))
		}
		if c.Pos != nil {
			b.WriteString(fmt.Sprintf(" position:%.1f%%", *c.Pos))
		}
		if c.Align != "" && c.Align != "center" {
			b.WriteString(" align:" + c.Align)
		}
		b.WriteString("\n")
		payloadText := c.Text
		if c.Anchor >= 1 && c.Anchor <= 9 && (c.Anchor != 2 || c.Zone == "pos") {
			payloadText = fmt.Sprintf("<c.an%d>%s</c>", c.Anchor, payloadText)
		}
		if c.Role == "complementary" {
			b.WriteString("<c.complementary>")
			b.WriteString(payloadText)
			b.WriteString("</c>\n\n")
		} else {
			b.WriteString(payloadText)
			b.WriteString("\n\n")
		}
	}
	return b.String(), true
}
