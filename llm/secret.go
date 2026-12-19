package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"unicode"
	"unicode/utf16"
)

const redacted = "[REDACTED]"

// Secret is a credential. Every way of printing, logging or serialising it
// shows "[REDACTED]"; the value comes out only through Reveal, at the point
// of use. A config struct holding Secret fields is safe to log and to dump
// with %v, %+v and %#v, and a JSON round trip loses the value instead of
// storing it.
type Secret string

// Reveal returns the credential. Use it only to build a request.
func (s Secret) Reveal() string { return string(s) }

// String implements fmt.Stringer.
func (s Secret) String() string {
	if s == "" {
		return ""
	}
	return redacted
}

// GoString implements fmt.GoStringer (%#v).
func (s Secret) GoString() string { return `"` + s.String() + `"` }

// Format implements fmt.Formatter, so no verb can expose the value.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(s.String())) }

// LogValue implements slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalText implements encoding.TextMarshaler (used by encoding/json).
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// UnmarshalText accepts a credential from a config file, but never the
// redacted marker that MarshalText writes.
func (s *Secret) UnmarshalText(b []byte) error {
	if string(b) == redacted {
		*s = ""
		return nil
	}
	*s = Secret(b)
	return nil
}

// Redact returns text with every occurrence of the given secrets replaced.
// Adapters run provider error text through it, because providers sometimes
// echo part of a credential back.
func Redact(text string, secrets ...Secret) string {
	for _, s := range secrets {
		if s == "" {
			continue
		}
		text = strings.ReplaceAll(text, string(s), redacted)
	}
	return text
}

// Guard refuses requests that contain a secret value (M12, prompt side).
// Build it from the values of every stored secret; it holds them only to
// compare. The zero Guard and a nil *Guard allow everything.
//
// Scope: it catches a secret that reaches a request by accident, verbatim or
// in any form that JSON decoding on the wire turns back into the value
// (escapes, duplicate keys, JSON inside strings). It is not a defense against
// deliberate encoding (base64, splitting, translation) by whoever builds the
// request; such text is not the secret on the wire.
type Guard struct {
	needles []string // each secret plus its JSON-escaped form
}

// NewGuard builds a Guard from secret values. Empty values are ignored.
func NewGuard(secrets ...string) *Guard {
	g := &Guard{}
	seen := map[string]bool{}
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			g.needles = append(g.needles, s)
		}
	}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		add(s)
		// Tool arguments are JSON text, where quotes and backslashes in a
		// value are escaped.
		if b, err := json.Marshal(s); err == nil && len(b) >= 2 {
			add(string(b[1 : len(b)-1]))
		}
	}
	return g
}

// String, GoString and Format keep the held values out of any printout.
func (g *Guard) String() string {
	if g == nil {
		return "llm.Guard(nil)"
	}
	return fmt.Sprintf("llm.Guard(%d patterns)", len(g.needles))
}
func (g *Guard) GoString() string { return g.String() }

// Format implements fmt.Formatter.
func (g *Guard) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(g.String())) }

// LogValue implements slog.LogValuer.
func (g *Guard) LogValue() slog.Value { return slog.StringValue(g.String()) }

func (g *Guard) has(s string) bool {
	if g == nil {
		return false
	}
	for _, n := range g.needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// verdict of a JSON scan.
type verdict int

const (
	clean        verdict = iota
	found                // a guarded value is in the text
	unverifiable         // invalid JSON holding escapes: cannot be checked
)

// scanJSON checks raw JSON text. It matches the raw bytes, then walks every
// token (object keys and string values, duplicates included) with
// json.Decoder.Token, so escapes (unicode, slash, quote) and repeated keys
// cannot hide a value. Strings that themselves hold JSON are walked too.
// Text that is not valid JSON is refused only when its escapes nest deeper
// than hasEscaped decodes.
func (g *Guard) scanJSON(raw []byte) verdict {
	if g == nil || len(g.needles) == 0 || len(raw) == 0 {
		return clean
	}
	if g.hasEscaped(string(raw)) {
		return found
	}
	v := g.tokensVerdict(raw, 0)
	if v == clean && !json.Valid(raw) && !settles(string(raw)) {
		return unverifiable
	}
	return v
}

// maxNesting bounds JSON-in-string recursion and repeated unescaping.
const maxNesting = 4

// tokensVerdict walks the tokens of raw until it ends or fails to decode.
// found wins over unverifiable, which wins over clean.
func (g *Guard) tokensVerdict(raw []byte, depth int) verdict {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	out := clean
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case string:
			switch g.stringVerdict(t, depth) {
			case found:
				return found
			case unverifiable:
				out = unverifiable
			}
		case json.Number:
			if g.has(string(t)) {
				return found
			}
		}
	}
}

// stringVerdict checks one decoded JSON string. Matching is escape-aware, so
// a value that still holds JSON escapes after decoding is seen. A string
// that looks like JSON is walked as JSON. Only text whose escapes nest deeper
// than maxNesting cannot be verified.
func (g *Guard) stringVerdict(s string, depth int) verdict {
	if g.hasEscaped(s) {
		return found
	}
	// hasEscaped matched every decoding of s up to maxNesting passes. Any
	// string whose escapes go deeper than that cannot be verified, whatever
	// it looks like.
	if !settles(s) {
		return unverifiable
	}
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[' && t[0] != '"') {
		return clean
	}
	if depth < maxNesting && json.Valid([]byte(t)) {
		return g.tokensVerdict([]byte(t), depth+1)
	}
	return clean
}

// settles reports whether repeated lenient unescaping of s reaches a fixed
// point within maxNesting passes, so hasEscaped saw every form of it.
func settles(s string) bool {
	for i := 0; i < maxNesting; i++ {
		next := unescape(s)
		if next == s {
			return true
		}
		s = next
	}
	return unescape(s) == s
}

// hasEscaped reports whether s, or s with JSON-style escapes (\uXXXX, \n,
// \", \\ ...) decoded repeatedly up to maxNesting times, holds a guarded
// value. Unlike a JSON decode it never fails, so it works on any text.
func (g *Guard) hasEscaped(s string) bool {
	for i := 0; ; i++ {
		if g.has(s) {
			return true
		}
		if i >= maxNesting || !strings.Contains(s, `\`) {
			return false
		}
		next := unescape(s)
		if next == s {
			return false
		}
		s = next
	}
}

// unescape decodes JSON-style escapes leniently: unknown or malformed
// escapes are kept as they are.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case '"', '\\', '/':
			b.WriteByte(s[i])
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, ok := hex4(s, i+1)
			if !ok {
				b.WriteString(`\u`)
				continue
			}
			i += 4
			if utf16.IsSurrogate(r) && i+6 < len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
				if r2, ok := hex4(s, i+3); ok {
					if d := utf16.DecodeRune(r, r2); d != unicode.ReplacementChar {
						r = d
						i += 6
					}
				}
			}
			b.WriteRune(r)
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// hex4 parses four hex digits of s at i.
func hex4(s string, i int) (rune, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	var r rune
	for _, c := range []byte(s[i : i+4]) {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}

// Check returns an error wrapping ErrSecretInRequest when any string that
// the request would transmit contains a guarded value: the model, system
// text, history text, tool call and result IDs, tool call names and
// arguments, tool definitions (name, description, schema) and the tool
// choice. JSON is decoded before matching. The error names the location by
// index, never the value or the content of the field.
func (g *Guard) Check(req Request) error {
	hit := func(where string, a ...any) error {
		return fmt.Errorf("%w: found in %s", ErrSecretInRequest, fmt.Sprintf(where, a...))
	}
	// jsonHit maps a scan verdict to an error naming the location only.
	jsonHit := func(v verdict, where string, a ...any) error {
		if v == unverifiable {
			return fmt.Errorf("%w: cannot verify %s (invalid JSON with escapes)", ErrSecretInRequest, fmt.Sprintf(where, a...))
		}
		return hit(where, a...)
	}
	if g.has(req.Model) {
		return hit("model")
	}
	if g.has(req.System) {
		return hit("system text")
	}
	for i, m := range req.Messages {
		if g.has(m.Text) {
			return hit("message %d text", i)
		}
		if g.has(m.ToolCallID) {
			return hit("message %d tool result id", i)
		}
		for j, c := range m.ToolCalls {
			switch {
			case g.has(c.ID):
				return hit("message %d tool call %d id", i, j)
			case g.has(c.Name):
				return hit("message %d tool call %d name", i, j)
			}
			if v := g.scanJSON(c.Args); v != clean {
				return jsonHit(v, "message %d tool call %d arguments", i, j)
			}
		}
	}
	for i, t := range req.Tools {
		switch {
		case g.has(t.Name):
			return hit("tool %d name", i)
		case g.has(t.Description):
			return hit("tool %d description", i)
		}
		if v := g.scanJSON(t.Schema); v != clean {
			return jsonHit(v, "tool %d schema", i)
		}
	}
	if g.has(string(req.ToolChoice.Mode)) || g.has(req.ToolChoice.Name) {
		return hit("tool choice")
	}
	return nil
}

// Guarded wraps p so that every request passes g first. A refused request
// returns before p is called, so nothing goes over the network.
func Guarded(p Provider, g *Guard) Provider { return guarded{p: p, g: g} }

type guarded struct {
	p Provider
	g *Guard
}

func (w guarded) Turn(ctx context.Context, req Request, onDelta func(Delta)) (*Result, error) {
	if err := w.g.Check(req); err != nil {
		return nil, err
	}
	return w.p.Turn(ctx, req, onDelta)
}

func (w guarded) Capabilities() Capabilities { return w.p.Capabilities() }
