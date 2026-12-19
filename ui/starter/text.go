package starter

import (
	"errors"
	"html"
	"strconv"
	"strings"
)

// PageText recognizes only exact starter bodies, including the original poll
// expression. Re-rendering checks every byte outside the editable text too.
func PageText(body string) (kind, text string, ok bool) {
	page := body
	kind, render, label := "waitlist", waitlistPage, "heading"
	if strings.HasPrefix(body, "=") {
		kind, render, label = "poll", pollPage, "question"
		literal, err := strconv.QuotedPrefix(body[1:])
		if err != nil {
			return "", "", false
		}
		page, _ = strconv.Unquote(literal)
	}
	_, tail, _ := strings.Cut(page, "<h1>")
	raw, _, _ := strings.Cut(tail, "</h1>")
	text, err := plainText(html.UnescapeString(raw), label)
	if err != nil || render(text) != body {
		return "", "", false
	}
	return kind, text, true
}

// WithPageText returns a replacement step.respond body, never a whole config.
func WithPageText(body, text string) (string, error) {
	kind, _, ok := PageText(body)
	if !ok {
		return "", errors.New("This page has been customized. Edit its response directly.")
	}
	label, render := "heading", waitlistPage
	if kind == "poll" {
		label, render = "question", pollPage
	}
	text, err := plainText(text, label)
	if err != nil {
		return "", err
	}
	return render(text), nil
}
