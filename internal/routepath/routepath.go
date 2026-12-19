// Package routepath parses the path patterns of HTTP triggers
// (docs/block-catalog-and-model.md section 3.1). A pattern is a clean absolute
// path whose segments are literal text or a parameter {name}, the single
// segment wildcard of Go's http.ServeMux pattern syntax. The multi-segment
// wildcard {name...} and the end anchor {$} are refused: a trigger path
// always matches exactly, segment for segment.
//
// kinds checks patterns when a trigger is saved and compiles them, the Caddy
// adapter turns them into path matchers, and the logic executor reads the
// parameter values from the request path. Nothing here registers a pattern on
// a live http.ServeMux, which panics on a malformed or conflicting one. The
// package does no I/O and depends on nothing in this module.
package routepath

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
)

// Segment is one segment of a pattern: Param is set for {name}, Literal
// otherwise.
type Segment struct {
	Literal string
	Param   string
}

// Pattern is a parsed path pattern.
type Pattern struct {
	Segments []Segment
}

// Parse checks a pattern. Its errors name the problem but not the pattern.
func Parse(p string) (Pattern, error) {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.ContainsAny(p, "?#\\") {
		return Pattern{}, errors.New("HTTP trigger path must be a clean absolute path.")
	}
	if strings.ContainsAny(p, "*[]%") {
		return Pattern{}, errors.New("HTTP trigger path cannot contain *, [, ] or %; use {name} for a segment that varies.")
	}
	var out Pattern
	if p == "/" {
		return out, nil
	}
	seen := map[string]bool{}
	for _, s := range strings.Split(p[1:], "/") {
		if !strings.ContainsAny(s, "{}") {
			out.Segments = append(out.Segments, Segment{Literal: s})
			continue
		}
		name, ok := strings.CutPrefix(s, "{")
		if ok {
			name, ok = strings.CutSuffix(name, "}")
		}
		switch {
		case !ok || strings.ContainsAny(name, "{}"):
			return Pattern{}, errors.New("A path parameter must be a whole segment written {name}.")
		case name == "$":
			return Pattern{}, errors.New("{$} is not supported: a trigger path always matches exactly.")
		case strings.HasSuffix(name, "..."):
			return Pattern{}, errors.New("{name...} is not supported: a parameter matches one segment.")
		case !identifier(name):
			return Pattern{}, fmt.Errorf("A path parameter name must be a letter or _ followed by letters, digits or _.")
		case seen[name]:
			return Pattern{}, fmt.Errorf("Path parameter %q appears twice.", name)
		}
		seen[name] = true
		out.Segments = append(out.Segments, Segment{Param: name})
	}
	return out, nil
}

func identifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

// HasBraces reports whether a path is written as a pattern with parameters.
// The compiler, the Caddy adapter and the executor parse only such paths and
// keep any other path as the exact path it was before parameters existed, so
// a model stored earlier compiles and routes as it did. Edit-time validation
// parses every path.
func HasBraces(p string) bool { return strings.ContainsAny(p, "{}") }

// Overlaps reports whether some request path matches both patterns: the same
// number of segments, and in each position a parameter or equal literals.
// Literals compare without case, as Caddy's path matcher does.
func Overlaps(a, b Pattern) bool {
	if len(a.Segments) != len(b.Segments) {
		return false
	}
	for i, s := range a.Segments {
		t := b.Segments[i]
		if s.Param == "" && t.Param == "" && !strings.EqualFold(s.Literal, t.Literal) {
			return false
		}
	}
	return true
}

// Glob is the pattern as a Caddy path matcher: each parameter becomes ?**,
// one or more characters other than /. Caddy matches a pattern with a * that
// is not its only wildcard, or not at its start or end, with path.Match, so
// this matches exactly one non-empty segment. Parse already refused the other
// glob characters.
func (p Pattern) Glob() string {
	if len(p.Segments) == 0 {
		return "/"
	}
	var b strings.Builder
	for _, s := range p.Segments {
		b.WriteByte('/')
		if s.Param != "" {
			b.WriteString("?**")
		} else {
			b.WriteString(s.Literal)
		}
	}
	return b.String()
}

// Values reads the parameters from a request path that Caddy matched with
// Glob. Caddy may have matched the path without the environment prefix (host
// routing), so the path is aligned with the pattern from its end. It returns
// false when the path cannot be such a match: more segments than the pattern,
// an empty segment, or a literal that differs. Like Caddy, it merges repeated
// slashes and resolves dot segments first.
func (p Pattern) Values(requestPath string) (map[string]string, bool) {
	out := map[string]string{}
	if strings.HasSuffix(requestPath, "/") && requestPath != "/" {
		return nil, false
	}
	clean := path.Clean("/" + requestPath)
	var segs []string
	if clean != "/" {
		segs = strings.Split(clean[1:], "/")
	}
	n, m := len(p.Segments), len(segs)
	if m > n {
		return nil, false
	}
	for i := 1; i <= m; i++ {
		s, v := p.Segments[n-i], segs[m-i]
		switch {
		case v == "":
			return nil, false
		case s.Param != "":
			out[s.Param] = v
		case !strings.EqualFold(s.Literal, v):
			return nil, false
		}
	}
	for _, s := range p.Segments[:n-m] {
		if s.Param != "" {
			return nil, false
		}
	}
	return out, true
}
