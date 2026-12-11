package goui

import (
	"image"
	"image/color"
	"strings"
	"unicode"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
)

type mdBlockKind uint8

const (
	mdParagraph mdBlockKind = iota
	mdHeading
	mdBullet
	mdQuote
	mdCodeBlock
	mdRule
)

type mdBlock struct {
	kind   mdBlockKind
	level  int      // heading level (1..4)
	marker string   // bullet/number marker ("•", "1.", etc.)
	lang   string   // fenced code block language
	text   string   // inline markdown text
	lines  []string // raw lines for code blocks
}

type mdSpanKind uint8

const (
	spanPlain mdSpanKind = iota
	spanBold
	spanItalic
	spanCode
	spanLink
)

type mdSpan struct {
	kind mdSpanKind
	text string
}

type mdWrappedLine struct {
	spans []mdSpan
}

func parseMarkdownBlocks(src string) []mdBlock {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.TrimSpace(src)
	if src == "" {
		return nil
	}
	rawLines := strings.Split(src, "\n")
	var blocks []mdBlock
	var paraLines []string

	flushPara := func() {
		if len(paraLines) == 0 {
			return
		}
		blocks = append(blocks, mdBlock{
			kind: mdParagraph,
			text: strings.Join(paraLines, "\n"),
		})
		paraLines = paraLines[:0]
	}

	i := 0
	for i < len(rawLines) {
		line := rawLines[i]
		trimmed := strings.TrimSpace(line)

		// Fenced code block: ```lang ... ```
		if strings.HasPrefix(trimmed, "```") {
			flushPara()
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			var codeLines []string
			i++
			for i < len(rawLines) {
				if strings.HasPrefix(strings.TrimSpace(rawLines[i]), "```") {
					i++
					break
				}
				codeLines = append(codeLines, rawLines[i])
				i++
			}
			blocks = append(blocks, mdBlock{
				kind:  mdCodeBlock,
				lang:  lang,
				lines: codeLines,
			})
			continue
		}

		// Blank line separates blocks.
		if trimmed == "" {
			flushPara()
			i++
			continue
		}

		// Horizontal rule: ---, ***, ___
		if isHorizontalRule(trimmed) {
			flushPara()
			blocks = append(blocks, mdBlock{kind: mdRule})
			i++
			continue
		}

		// Heading: # .. ####
		if level, rest, ok := parseHeadingLine(trimmed); ok {
			flushPara()
			blocks = append(blocks, mdBlock{
				kind:  mdHeading,
				level: level,
				text:  rest,
			})
			i++
			continue
		}

		// Blockquote: > ...
		if strings.HasPrefix(trimmed, ">") {
			flushPara()
			var qLines []string
			for i < len(rawLines) {
				t := strings.TrimSpace(rawLines[i])
				if !strings.HasPrefix(t, ">") {
					break
				}
				qLines = append(qLines, strings.TrimSpace(strings.TrimPrefix(t, ">")))
				i++
			}
			blocks = append(blocks, mdBlock{
				kind: mdQuote,
				text: strings.Join(qLines, "\n"),
			})
			continue
		}

		// Bullet or numbered list item.
		if marker, rest, ok := parseListLine(trimmed); ok {
			flushPara()
			blocks = append(blocks, mdBlock{
				kind:   mdBullet,
				marker: marker,
				text:   rest,
			})
			i++
			continue
		}

		paraLines = append(paraLines, line)
		i++
	}
	flushPara()
	return blocks
}

func isHorizontalRule(s string) bool {
	if len(s) < 3 {
		return false
	}
	ch := s[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ch {
			count++
		} else if s[i] != ' ' {
			return false
		}
	}
	return count >= 3
}

func parseHeadingLine(s string) (int, string, bool) {
	level := 0
	for level < len(s) && level < 4 && s[level] == '#' {
		level++
	}
	if level == 0 || level >= len(s) || s[level] != ' ' {
		return 0, "", false
	}
	return level, strings.TrimSpace(s[level+1:]), true
}

func parseListLine(s string) (marker, rest string, ok bool) {
	for _, p := range []string{"- ", "* ", "+ ", "• "} {
		if strings.HasPrefix(s, p) {
			return "•", strings.TrimSpace(strings.TrimPrefix(s, p)), true
		}
	}
	// Numbered list: 1. item
	digits := 0
	for digits < len(s) && digits < 3 && s[digits] >= '0' && s[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+1 < len(s) && s[digits] == '.' && s[digits+1] == ' ' {
		return s[:digits+1], strings.TrimSpace(s[digits+2:]), true
	}
	return "", "", false
}

func parseMarkdownSpans(s string) []mdSpan {
	if s == "" {
		return nil
	}
	var out []mdSpan
	appendSpan := func(kind mdSpanKind, txt string) {
		if txt == "" {
			return
		}
		if len(out) > 0 && out[len(out)-1].kind == kind && kind == spanPlain {
			out[len(out)-1].text += txt
			return
		}
		out = append(out, mdSpan{kind: kind, text: txt})
	}

	i := 0
	for i < len(s) {
		// Inline code: `...`
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end > 0 {
				appendSpan(spanCode, s[i+1:i+1+end])
				i += end + 2
				continue
			}
		}
		// Bold: **...** or __...__
		if i+1 < len(s) && ((s[i] == '*' && s[i+1] == '*') || (s[i] == '_' && s[i+1] == '_')) {
			delim := s[i : i+2]
			if end := strings.Index(s[i+2:], delim); end > 0 {
				appendSpan(spanBold, s[i+2:i+2+end])
				i += end + 4
				continue
			}
		}
		// Link: [label](url)
		if s[i] == '[' {
			if closeBracket := strings.IndexByte(s[i+1:], ']'); closeBracket > 0 {
				after := i + 1 + closeBracket + 1
				if after < len(s) && s[after] == '(' {
					if closeParen := strings.IndexByte(s[after+1:], ')'); closeParen > 0 {
						appendSpan(spanLink, s[i+1:i+1+closeBracket])
						i = after + 1 + closeParen + 1
						continue
					}
				}
			}
		}
		// Italic: *...*
		if s[i] == '*' && (i+1 >= len(s) || s[i+1] != '*') {
			if end := strings.IndexByte(s[i+1:], '*'); end > 0 {
				inner := s[i+1 : i+1+end]
				if !strings.HasPrefix(inner, " ") && !strings.HasSuffix(inner, " ") {
					appendSpan(spanItalic, inner)
					i += end + 2
					continue
				}
			}
		}
		// Consume plain text until next special rune.
		next := i + 1
		for next < len(s) && s[next] != '`' && s[next] != '*' && s[next] != '_' && s[next] != '[' {
			next++
		}
		appendSpan(spanPlain, s[i:next])
		i = next
	}
	return out
}

type mdRenderStyle struct {
	uiFamily   string
	monoFamily string
	baseSize   float64
	bodyClr    color.NRGBA
	boldClr    color.NRGBA
	mutedClr   color.NRGBA
	codeFg     color.NRGBA
	codeBg     color.NRGBA
	codeBorder color.NRGBA
	accentClr  color.NRGBA
}

func (w *EbitengineWindow) mdFace(style mdRenderStyle, kind mdSpanKind, size float64, forceBold bool) text.Face {
	if w.fonts == nil {
		return nil
	}
	switch kind {
	case spanCode:
		fam := style.monoFamily
		if fam == "" {
			fam = style.uiFamily
		}
		return w.fonts.face(fam, float64(w.dp(size-0.5)), true, false, false)
	case spanBold:
		return w.fonts.face(style.uiFamily, float64(w.dp(size)), false, true, false)
	case spanItalic:
		return w.fonts.face(style.uiFamily, float64(w.dp(size)), false, forceBold, true)
	default:
		return w.fonts.face(style.uiFamily, float64(w.dp(size)), false, forceBold, false)
	}
}

func (w *EbitengineWindow) measureSpanText(style mdRenderStyle, kind mdSpanKind, size float64, forceBold bool, s string) float64 {
	if s == "" {
		return 0
	}
	face := w.mdFace(style, kind, size, forceBold)
	var tw float64
	if face != nil {
		tw, _ = text.Measure(s, face, 0)
	} else {
		tw = float64(len([]rune(s)) * max(1, w.dp(size*0.6)))
	}
	if kind == spanCode {
		tw += float64(w.dp(8))
	}
	return tw
}

func (w *EbitengineWindow) wrapMarkdownSpans(textVal string, style mdRenderStyle, size float64, forceBold bool, maxWidth int) []mdWrappedLine {
	if maxWidth <= 8 {
		return []mdWrappedLine{{spans: []mdSpan{{kind: spanPlain, text: textVal}}}}
	}
	var result []mdWrappedLine
	for _, hardLine := range strings.Split(textVal, "\n") {
		spans := parseMarkdownSpans(hardLine)
		if len(spans) == 0 {
			result = append(result, mdWrappedLine{})
			continue
		}
		var cur []mdSpan
		curW := 0.0
		flush := func() {
			result = append(result, mdWrappedLine{spans: cur})
			cur = nil
			curW = 0
		}
		for _, sp := range spans {
			if sp.kind == spanCode {
				// Keep short inline code pills intact when possible.
				sw := w.measureSpanText(style, sp.kind, size, forceBold, sp.text)
				if curW > 0 && curW+sw > float64(maxWidth) {
					flush()
				}
				if sw <= float64(maxWidth) {
					cur = append(cur, sp)
					curW += sw
					continue
				}
			}
			// Split span rune-by-rune with word-boundary preference.
			runes := []rune(sp.text)
			start := 0
			for start < len(runes) {
				remW := float64(maxWidth) - curW
				if remW < float64(w.dp(size)) && curW > 0 {
					flush()
					remW = float64(maxWidth)
				}
				end := start + 1
				lastBreak := -1
				for end <= len(runes) {
					r := runes[end-1]
					if unicode.IsSpace(r) {
						lastBreak = end
					}
					segW := w.measureSpanText(style, sp.kind, size, forceBold, string(runes[start:end]))
					if segW > remW {
						if end > start+1 {
							if lastBreak > start {
								end = lastBreak
							} else {
								end--
							}
						} else if curW > 0 {
							// Doesn't fit on current line at all; wrap first.
							flush()
							remW = float64(maxWidth)
							continue
						}
						break
					}
					end++
				}
				if end > len(runes) {
					end = len(runes)
				}
				chunk := string(runes[start:end])
				if curW == 0 {
					chunk = strings.TrimLeft(chunk, " ")
				}
				if chunk != "" {
					cur = append(cur, mdSpan{kind: sp.kind, text: chunk})
					curW += w.measureSpanText(style, sp.kind, size, forceBold, chunk)
				}
				start = end
				if start < len(runes) {
					flush()
				}
			}
		}
		if len(cur) > 0 {
			flush()
		}
	}
	return result
}

type mdLayoutBlock struct {
	block    mdBlock
	size     float64
	bold     bool
	lineH    int
	topGap   int
	indent   int
	lines    []mdWrappedLine
	codeWrap []string
	height   int
}

func (w *EbitengineWindow) layoutMarkdown(src string, style mdRenderStyle, maxWidth int) ([]mdLayoutBlock, int) {
	blocks := parseMarkdownBlocks(src)
	if len(blocks) == 0 {
		return nil, 0
	}
	baseFace := w.mdFace(style, spanPlain, style.baseSize, false)
	baseLineH := w.dp(18)
	if baseFace != nil {
		baseLineH = max(w.dp(18), int(baseFace.Metrics().HAscent+baseFace.Metrics().HDescent)+w.dp(6))
	}
	monoFace := w.mdFace(style, spanCode, style.baseSize, false)
	monoLineH := w.dp(16)
	if monoFace != nil {
		monoLineH = max(w.dp(16), int(monoFace.Metrics().HAscent+monoFace.Metrics().HDescent)+w.dp(4))
	}

	out := make([]mdLayoutBlock, 0, len(blocks))
	totalH := 0
	for idx, b := range blocks {
		lb := mdLayoutBlock{block: b, size: style.baseSize, lineH: baseLineH}
		if idx > 0 {
			switch b.kind {
			case mdHeading:
				lb.topGap = w.dp(10)
			case mdBullet:
				if blocks[idx-1].kind == mdBullet {
					lb.topGap = w.dp(3)
				} else {
					lb.topGap = w.dp(6)
				}
			case mdCodeBlock:
				lb.topGap = w.dp(8)
			default:
				lb.topGap = w.dp(7)
			}
		}
		switch b.kind {
		case mdHeading:
			lb.bold = true
			switch b.level {
			case 1:
				lb.size = style.baseSize + 2
			case 2:
				lb.size = style.baseSize + 1.5
			default:
				lb.size = style.baseSize + 0.5
			}
			hFace := w.mdFace(style, spanBold, lb.size, true)
			if hFace != nil {
				lb.lineH = max(baseLineH, int(hFace.Metrics().HAscent+hFace.Metrics().HDescent)+w.dp(6))
			}
			lb.lines = w.wrapMarkdownSpans(b.text, style, lb.size, true, maxWidth)
			lb.height = len(lb.lines) * lb.lineH
		case mdBullet:
			lb.indent = w.dp(16)
			lb.lines = w.wrapMarkdownSpans(b.text, style, lb.size, false, max(w.dp(40), maxWidth-lb.indent))
			lb.height = len(lb.lines) * lb.lineH
		case mdQuote:
			lb.indent = w.dp(12)
			lb.lines = w.wrapMarkdownSpans(b.text, style, lb.size, false, max(w.dp(40), maxWidth-lb.indent))
			lb.height = len(lb.lines) * lb.lineH
		case mdRule:
			lb.height = w.dp(10)
		case mdCodeBlock:
			lb.lineH = monoLineH
			codeW := max(w.dp(40), maxWidth-w.dp(18))
			for _, cl := range b.lines {
				lb.codeWrap = append(lb.codeWrap, wrapChatText(cl, monoFace, codeW)...)
			}
			if len(lb.codeWrap) == 0 {
				lb.codeWrap = []string{""}
			}
			headerH := 0
			if b.lang != "" {
				headerH = w.dp(15)
			}
			lb.height = w.dp(14) + headerH + len(lb.codeWrap)*monoLineH
		default: // mdParagraph
			lb.lines = w.wrapMarkdownSpans(b.text, style, lb.size, false, maxWidth)
			lb.height = len(lb.lines) * lb.lineH
		}
		totalH += lb.topGap + lb.height
		out = append(out, lb)
	}
	return out, totalH
}

func (w *EbitengineWindow) drawMarkdownBlocks(dst *ebiten.Image, c *WorkspaceClient, blocks []mdLayoutBlock, style mdRenderStyle, x0, x1, y0 int) {
	if dst == nil || len(blocks) == 0 {
		return
	}
	y := y0
	for _, lb := range blocks {
		y += lb.topGap
		switch lb.block.kind {
		case mdRule:
			cy := y + lb.height/2
			nativeRect(dst, image.Rect(x0, cy, x1, cy+1), style.codeBorder)
		case mdCodeBlock:
			box := image.Rect(x0, y, x1, y+lb.height)
			w.round(dst, box, w.dp(7), style.codeBorder)
			w.round(dst, box.Inset(1), w.dp(6), style.codeBg)
			cy := box.Min.Y + w.dp(7)
			if lb.block.lang != "" {
				w.label(dst, c, image.Rect(box.Min.X+w.dp(9), cy, box.Max.X-w.dp(9), cy+w.dp(14)), lb.block.lang, 9.5, style.mutedClr, false)
				cy += w.dp(15)
			}
			monoFace := w.mdFace(style, spanCode, style.baseSize, false)
			for _, cl := range lb.codeWrap {
				if monoFace != nil && cl != "" {
					op := &text.DrawOptions{}
					op.GeoM.Translate(float64(box.Min.X+w.dp(9)), float64(cy))
					op.ColorScale.ScaleWithColor(style.codeFg)
					text.Draw(dst, cl, monoFace, op)
				}
				cy += lb.lineH
			}
		case mdBullet:
			// Draw bullet or number marker on the first line.
			w.label(dst, c, image.Rect(x0+w.dp(2), y, x0+lb.indent, y+lb.lineH), lb.block.marker, lb.size, style.mutedClr, false)
			w.drawMarkdownLines(dst, lb.lines, style, lb.size, lb.bold, style.bodyClr, x0+lb.indent, y, lb.lineH)
		case mdQuote:
			nativeRect(dst, image.Rect(x0+w.dp(2), y+w.dp(2), x0+w.dp(4), y+lb.height-w.dp(2)), style.accentClr)
			w.drawMarkdownLines(dst, lb.lines, style, lb.size, lb.bold, style.mutedClr, x0+lb.indent, y, lb.lineH)
		case mdHeading:
			w.drawMarkdownLines(dst, lb.lines, style, lb.size, true, style.boldClr, x0, y, lb.lineH)
		default:
			w.drawMarkdownLines(dst, lb.lines, style, lb.size, lb.bold, style.bodyClr, x0, y, lb.lineH)
		}
		y += lb.height
	}
}

func (w *EbitengineWindow) drawMarkdownLines(dst *ebiten.Image, lines []mdWrappedLine, style mdRenderStyle, size float64, forceBold bool, defaultClr color.NRGBA, x0, y0, lineH int) {
	if dst == nil {
		return
	}
	y := y0
	for _, ln := range lines {
		x := float64(x0)
		for _, sp := range ln.spans {
			face := w.mdFace(style, sp.kind, size, forceBold)
			if face == nil {
				continue
			}
			tw, _ := text.Measure(sp.text, face, 0)
			clr := defaultClr
			drawX := x
			if sp.kind == spanBold || forceBold {
				clr = style.boldClr
			} else if sp.kind == spanLink {
				clr = style.accentClr
			} else if sp.kind == spanCode {
				clr = style.codeFg
				padX := w.dp(4)
				pill := image.Rect(int(x), y+w.dp(1), int(x+tw)+2*padX, y+lineH-w.dp(3))
				w.round(dst, pill, w.dp(4), style.codeBg)
				drawX = x + float64(padX)
			}
			op := &text.DrawOptions{}
			metrics := face.Metrics()
			textY := float64(y) + (float64(lineH)-metrics.HAscent-metrics.HDescent)/2 - float64(w.dp(1))
			op.GeoM.Translate(drawX, textY)
			op.ColorScale.ScaleWithColor(clr)
			text.Draw(dst, sp.text, face, op)
			if sp.kind == spanCode {
				x += tw + float64(w.dp(8))
			} else {
				x += tw
			}
		}
		y += lineH
	}
}
