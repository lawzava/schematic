// Package capturemodel is the model of the Captures panel (M4.5): what the
// draft environment would have sent, as the API lists it. It parses the API's
// answers, pages them and turns an item into the plain fields the panel
// shows. It has no browser, network or clock dependency, so go test covers it.
//
// The panel shows every value as text. Captured mail and request bodies come
// from running code and are untrusted: nothing here produces markup.
package capturemodel

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Item kinds, as the API names them.
const (
	KindEmail   = "email"
	KindRequest = "request"
)

// Env is the environment the panel reads.
const Env = "draft"

// PageSize is how many items one request asks for; Limit is how many the
// panel keeps before it stops offering older ones.
const (
	PageSize = 50
	Limit    = 500
)

// Email is a captured message.
type Email struct {
	From      string              `json:"from"`
	To        []string            `json:"to"`
	Cc        []string            `json:"cc"`
	Bcc       []string            `json:"bcc"`
	ReplyTo   string              `json:"replyTo"`
	Subject   string              `json:"subject"`
	Text      string              `json:"text"`
	HTML      string              `json:"html"`
	Headers   map[string][]string `json:"headers"`
	Truncated bool                `json:"truncated"`
}

// Request is a recorded outbound request.
type Request struct {
	Method    string              `json:"method"`
	URL       string              `json:"url"`
	Headers   map[string][]string `json:"headers"`
	Body      string              `json:"body"`
	BodySize  int                 `json:"bodySize"`
	Truncated bool                `json:"truncated"`
	Note      string              `json:"note"`
	Outcome   string              `json:"outcome"`
	Status    int                 `json:"status"`
	Error     string              `json:"error"`
}

// Item is an inbox entry; a list holds summaries, a read holds the body.
type Item struct {
	ID      int64     `json:"id"`
	Kind    string    `json:"kind"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Title   string    `json:"title"`
	Size    int       `json:"size"`
	Email   *Email    `json:"email"`
	Request *Request  `json:"request"`
}

// Page is one page of summaries, newest first. Next is the Before of the
// following page, or zero.
type Page struct {
	Items []Item `json:"items"`
	Next  int64  `json:"next"`
}

func (i Item) check() error {
	if i.ID < 1 {
		return fmt.Errorf("a capture has no ID")
	}
	if i.Kind != KindEmail && i.Kind != KindRequest {
		return fmt.Errorf("unknown capture kind %q", i.Kind)
	}
	return nil
}

// ParseList reads the answer of the list endpoint.
func ParseList(body []byte) (Page, error) {
	var p Page
	if err := json.Unmarshal(body, &p); err != nil {
		return Page{}, fmt.Errorf("unreadable capture list: %w", err)
	}
	for _, it := range p.Items {
		if err := it.check(); err != nil {
			return Page{}, err
		}
	}
	return p, nil
}

// ParseItem reads the answer of the read endpoint.
func ParseItem(body []byte) (Item, error) {
	var it Item
	if err := json.Unmarshal(body, &it); err != nil {
		return Item{}, fmt.Errorf("unreadable capture: %w", err)
	}
	if err := it.check(); err != nil {
		return Item{}, err
	}
	if (it.Kind == KindEmail && it.Email == nil) || (it.Kind == KindRequest && it.Request == nil) {
		return Item{}, fmt.Errorf("the capture has no %s", it.Kind)
	}
	return it, nil
}

func base(project string) string {
	return "/api/projects/" + url.PathEscape(project) + "/environments/" + Env + "/captures"
}

// ListPath is the URL of a page: kind may be empty, before zero.
func ListPath(project, kind string, before int64, limit int) string {
	q := url.Values{}
	if kind != "" {
		q.Set("kind", kind)
	}
	if before > 0 {
		q.Set("before", fmt.Sprint(before))
	}
	q.Set("limit", fmt.Sprint(limit))
	return base(project) + "?" + q.Encode()
}

// ItemPath is the URL of one capture.
func ItemPath(project string, id int64) string { return fmt.Sprintf("%s/%d", base(project), id) }

// Size renders a byte count: 999 B, 1.5 KB, 2.5 MB.
func Size(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d B", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1f KB", float64(n)/1000)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/1_000_000)
}

func ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return "time unavailable"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// Meta is the line under a list row: source, age and size.
func Meta(it Item, now time.Time) string {
	var parts []string
	if it.Source != "" {
		parts = append(parts, it.Source)
	}
	return strings.Join(append(parts, ago(it.At, now), Size(it.Size)), " · ")
}

// Field is a labelled value of the detail view.
type Field struct{ Name, Value string }

// Section is a block of text of the detail view, such as a body.
type Section struct{ Title, Body string }

// DetailView is what the detail view shows for one capture.
type DetailView struct {
	Heading  string
	Status   string
	Fields   []Field
	Sections []Section
	Note     string
}

func headerFields(h map[string][]string) []Field {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]Field, 0, len(names))
	for _, k := range names {
		out = append(out, Field{k, strings.Join(h[k], ", ")})
	}
	return out
}

// Detail turns a whole capture into the fields the panel shows.
func Detail(it Item) DetailView {
	d := DetailView{Heading: it.Title}
	add := func(name, value string) {
		if value != "" {
			d.Fields = append(d.Fields, Field{name, value})
		}
	}
	switch {
	case it.Email != nil:
		m := it.Email
		d.Status = "Captured, not delivered"
		add("From", m.From)
		add("To", strings.Join(m.To, ", "))
		add("Cc", strings.Join(m.Cc, ", "))
		add("Bcc", strings.Join(m.Bcc, ", "))
		add("Reply-To", m.ReplyTo)
		add("Source", it.Source)
		d.Fields = append(d.Fields, headerFields(m.Headers)...)
		if m.Text != "" {
			d.Sections = append(d.Sections, Section{"Text", m.Text})
		}
		if m.HTML != "" {
			d.Sections = append(d.Sections, Section{"HTML source (shown as text, not rendered)", m.HTML})
		}
		if m.Truncated {
			d.Note = "A long part was cut when this message was stored."
		}
	case it.Request != nil:
		q := it.Request
		switch q.Outcome {
		case "passed":
			d.Status = fmt.Sprintf("Sent to an allowlisted host, answer %d", q.Status)
		case "failed":
			d.Status = "Failed: " + q.Error
		default:
			d.Status = "Recorded, not sent"
		}
		add("Method", q.Method)
		add("URL", q.URL)
		add("Source", it.Source)
		d.Fields = append(d.Fields, headerFields(q.Headers)...)
		if q.Body != "" {
			d.Sections = append(d.Sections, Section{"Body (" + Size(q.BodySize) + ")", q.Body})
		}
		if q.Truncated {
			d.Note = "The body was cut when this request was recorded."
		}
		if q.Note != "" {
			d.Note = q.Note + " (" + Size(q.BodySize) + ")."
		}
	}
	return d
}

// InboxRequest reserves one page request.
type InboxRequest struct {
	Before int64
	gen    uint64
}

// Inbox is the paged list the panel holds. Like the timeline, it takes one
// request at a time and ignores an answer that arrives after the panel closed
// or the filter changed.
type Inbox struct {
	Kind    string // "", KindEmail or KindRequest
	Items   []Item
	Next    int64
	Loading bool
	open    bool
	gen     uint64
}

// Open opens or closes the inbox; opening starts from an empty window.
func (b *Inbox) Open(open bool) {
	b.gen++
	b.open, b.Loading = open, false
	if open {
		b.Items, b.Next = nil, 0
	}
}

// SetKind changes the filter and starts from an empty window.
func (b *Inbox) SetKind(kind string) {
	b.gen++
	b.Kind, b.Loading = kind, false
	b.Items, b.Next = nil, 0
}

// More reports whether an older page can be requested.
func (b *Inbox) More() bool { return b.Next > 0 && len(b.Items) < Limit }

// Request reserves the next page: the newest one, or the one before the
// oldest item held.
func (b *Inbox) Request(older bool) (InboxRequest, bool) {
	if !b.open || b.Loading || (older && !b.More()) {
		return InboxRequest{}, false
	}
	b.gen++
	b.Loading = true
	before := int64(0)
	if older {
		before = b.Next
	}
	return InboxRequest{Before: before, gen: b.gen}, true
}

// Current reports whether req is still the request the inbox waits for.
func (b *Inbox) Current(req InboxRequest) bool { return b.open && b.Loading && req.gen == b.gen }

// Failed ends a request that did not produce a page.
func (b *Inbox) Failed(req InboxRequest) bool {
	if !b.Current(req) {
		return false
	}
	b.Loading = false
	return true
}

// Loaded applies a page. A newest-page answer replaces the window, an older
// one extends it. It reports false for a stale answer.
func (b *Inbox) Loaded(req InboxRequest, p Page) bool {
	if !b.Failed(req) {
		return false
	}
	if req.Before == 0 {
		b.Items = nil
	}
	have := map[int64]bool{}
	for _, it := range b.Items {
		have[it.ID] = true
	}
	for _, it := range p.Items {
		if !have[it.ID] && len(b.Items) < Limit {
			b.Items = append(b.Items, it)
		}
	}
	b.Next = p.Next
	return true
}
