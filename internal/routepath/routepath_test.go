package routepath_test

import (
	"maps"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/lawzava/schematic/internal/routepath"
)

func mustParse(t *testing.T, p string) routepath.Pattern {
	t.Helper()
	got, err := routepath.Parse(p)
	if err != nil {
		t.Fatalf("Parse(%q): %v", p, err)
	}
	return got
}

func TestParseRefusesWithoutPanicking(t *testing.T) {
	for _, p := range []string{
		"", "orders", "/orders/", "/a//b", "/a/../b", "/a?x", "/a#x", `/a\b`,
		"/{", "/}", "/{}", "/{id", "/id}", "/x{id}", "/{id}x", "/{{id}}", "/{a b}", "/{1d}", "/{id-x}",
		"/{id}/{id}", "/{rest...}", "/{...}", "/{$}", "/a/*", "/a/[b]", "/a%20b",
	} {
		if _, err := routepath.Parse(p); err == nil {
			t.Errorf("Parse(%q) accepted", p)
		}
	}
}

// Every pattern Parse accepts also registers on a real http.ServeMux, so the
// subset is valid Go pattern syntax.
func TestParsedPatternsAreServeMuxPatterns(t *testing.T) {
	for _, p := range []string{"/", "/orders", "/orders/{id}", "/orders/{order}/items/{n}", "/{a}/{_b2}/c", "/Orders/{ид}"} {
		mustParse(t, p)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("ServeMux refused %q: %v", p, r)
				}
			}()
			http.NewServeMux().HandleFunc("GET "+p, func(http.ResponseWriter, *http.Request) {})
		}()
	}
}

func TestOverlaps(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"/orders/{id}", "/orders/{key}", true},
		{"/orders/{id}", "/orders/new", true},
		{"/{kind}/{id}", "/orders/{id}", true},
		{"/{a}/x", "/x/{b}", true},
		{"/Orders", "/orders", true},
		{"/orders/{id}", "/orders/{id}/items", false},
		{"/orders/{id}", "/orders", false},
		{"/orders/{id}", "/items/{id}", false},
		{"/", "/{id}", false},
	} {
		if got := routepath.Overlaps(mustParse(t, c.a), mustParse(t, c.b)); got != c.want {
			t.Errorf("Overlaps(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// Glob is matched by Caddy with path.Match once a pattern has two *; it must
// match exactly one non-empty segment per parameter.
func TestGlobMatchesOneSegment(t *testing.T) {
	g := mustParse(t, "/draft/api/orders/{id}/items/{n}").Glob()
	if g != "/draft/api/orders/?**/items/?**" || strings.Count(g, "*")%2 != 0 {
		t.Fatalf("glob = %q", g)
	}
	for req, want := range map[string]bool{
		"/draft/api/orders/42/items/7":   true,
		"/draft/api/orders/a-b/items/xy": true,
		"/draft/api/orders//items/7":     false,
		"/draft/api/orders/4/2/items/7":  false,
		"/draft/api/orders/42/items/":    false,
		"/draft/api/orders/42/items/7/8": false,
	} {
		if got, _ := path.Match(g, req); got != want {
			t.Errorf("path.Match(%q, %q) = %v", g, req, got)
		}
	}
	if g := mustParse(t, "/draft/api/orders").Glob(); g != "/draft/api/orders" {
		t.Fatalf("literal glob = %q", g)
	}
}

func TestValuesAlignFromTheEnd(t *testing.T) {
	p := mustParse(t, "/draft/api/orders/{id}/items/{n}")
	want := map[string]string{"id": "42", "n": "7"}
	for _, req := range []string{"/draft/api/orders/42/items/7", "/api/orders/42/items/7", "/draft//api/orders/42/items/7", "/API/Orders/42/items/7"} {
		got, ok := p.Values(req)
		if !ok || !maps.Equal(got, want) {
			t.Errorf("Values(%q) = %v, %v", req, got, ok)
		}
	}
	for _, req := range []string{"/draft/api/orders/42/items/7/8", "/draft/api/other/42/items/7", "/draft/api/orders/42/items/7/", "/7", "/"} {
		if got, ok := p.Values(req); ok {
			t.Errorf("Values(%q) = %v, want no match", req, got)
		}
	}
}
