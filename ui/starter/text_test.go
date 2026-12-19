package starter

import (
	"strings"
	"testing"
)

func TestCanonicalStarterText(t *testing.T) {
	const old = `&lt; " \ '🍵' </h1> + string(input) + `
	for kind, render := range map[string]func(string) string{"poll": pollPage, "waitlist": waitlistPage} {
		body := render(strings.TrimSpace(old))
		got, text, ok := PageText(body)
		if !ok || got != kind || text != strings.TrimSpace(old) {
			t.Fatalf("%s: %v %q %q", kind, ok, got, text)
		}
		if next, err := WithPageText(body, " New & <title> "); err != nil || next != render("New & <title>") {
			t.Fatalf("%s: %q, %v", kind, next, err)
		}
		for _, bad := range []string{"", "a\nb", strings.Repeat("x", 121)} {
			if _, err := WithPageText(body, bad); err == nil {
				t.Errorf("accepted %q", bad)
			}
		}
		for _, custom := range []string{body + " ", strings.Replace(body, "main", "article", 1), render("<b>") + "!"} {
			if _, _, ok := PageText(custom); ok {
				t.Error("recognized customized page")
			}
			if _, err := WithPageText(custom, "New"); err == nil {
				t.Error("replaced customized page")
			}
		}
	}
}
