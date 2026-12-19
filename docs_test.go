package schematic_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// mdLink is an inline Markdown link or image target: ](target) or
// ](target "title").
var mdLink = regexp.MustCompile(`\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

// localLinks returns the relative link targets of a Markdown file, without
// their #fragment. Web, mail and same-page links are left out, and so are
// links inside fenced code blocks.
func localLinks(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	fenced := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
			target := m[1]
			if strings.HasPrefix(target, "#") || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			target, _, _ = strings.Cut(target, "#")
			out = append(out, target)
		}
	}
	return out
}

// TestM58DocLinksResolve checks that every relative link in README.md and in
// docs/*.md names a file or directory of the repository, and that README links
// the install and tester guides (M5.8).
func TestM58DocLinksResolve(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	files = append([]string{"README.md"}, files...)
	for _, f := range files {
		for _, target := range localLinks(t, f) {
			p := filepath.Join(filepath.Dir(f), filepath.FromSlash(target))
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s links %q, which does not resolve: %v", f, target, err)
			}
		}
	}
	readme := map[string]bool{}
	for _, target := range localLinks(t, "README.md") {
		readme[filepath.Clean(target)] = true
	}
	for _, want := range []string{"docs/install.md", "docs/tester-guide.md"} {
		if !readme[filepath.Clean(want)] {
			t.Errorf("README.md does not link %s", want)
		}
	}
}
