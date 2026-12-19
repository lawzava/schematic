package promptmodel

import (
	"strings"
	"unicode"
)

// The model's text is Markdown more often than not, even when asked for plain
// text. Rich splits it into a small safe subset: bold, inline code, lines,
// bullet and numbered lists, with heading markers turned into bold. The UI
// builds an element per piece and sets only its text, so model text never
// becomes markup.

// Span is a run of text with one style.
type Span struct {
	Text string
	Bold bool
	Code bool
}

// Block is a paragraph ("p", its lines shown with line breaks) or a list
// ("ul", "ol", one line per item).
type Block struct {
	Kind  string
	Lines [][]Span
}

// Rich splits text into blocks. Blank lines end a block.
func Rich(text string) []Block {
	var out []Block
	var cur *Block
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			cur = nil
			continue
		}
		kind, body := lineKind(line)
		if cur == nil || cur.Kind != kind {
			out = append(out, Block{Kind: kind})
			cur = &out[len(out)-1]
		}
		cur.Lines = append(cur.Lines, Inline(body))
	}
	return out
}

// lineKind tells a list item or heading from a paragraph line and strips its
// marker.
func lineKind(line string) (kind, body string) {
	for _, m := range []string{"- ", "* ", "• "} {
		if strings.HasPrefix(line, m) {
			return "ul", strings.TrimSpace(line[len(m):])
		}
	}
	if i := strings.IndexFunc(line, func(r rune) bool { return !unicode.IsDigit(r) }); i > 0 && i <= 3 &&
		(strings.HasPrefix(line[i:], ". ") || strings.HasPrefix(line[i:], ") ")) {
		return "ol", strings.TrimSpace(line[i+2:])
	}
	if h := strings.TrimLeft(line, "#"); len(h) < len(line) && len(line)-len(h) <= 6 && strings.HasPrefix(h, " ") {
		return "p", "**" + strings.TrimSpace(h) + "**"
	}
	return "p", line
}

// Inline splits one line into spans: `code`, **bold** and __bold__. A marker
// without its closing pair stays as text. Line breaks become spaces.
func Inline(text string) []Span {
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " ")
	var out []Span
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			out = append(out, Span{Text: plain.String()})
			plain.Reset()
		}
	}
	for i := 0; i < len(text); {
		switch {
		case text[i] == '`':
			if j := strings.IndexByte(text[i+1:], '`'); j > 0 {
				flush()
				out = append(out, Span{Text: text[i+1 : i+1+j], Code: true})
				i += j + 2
				continue
			}
		case strings.HasPrefix(text[i:], "**") || strings.HasPrefix(text[i:], "__"):
			m := text[i : i+2]
			if j := strings.Index(text[i+2:], m); j > 0 {
				flush()
				out = append(out, Span{Text: text[i+2 : i+2+j], Bold: true})
				i += j + 4
				continue
			}
		}
		plain.WriteByte(text[i])
		i++
	}
	flush()
	return out
}
