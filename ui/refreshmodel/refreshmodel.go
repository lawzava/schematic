// Package refreshmodel holds what the canvas shows about refreshing draft data
// from prod (M5.4): the confirmation dialog, with the server's wording of what
// is replaced and what is kept, and the answers to the refresh request. It
// has no browser, Gio or network dependencies.
package refreshmodel

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Preview is GET .../environments/draft/refresh.
type Preview struct {
	Available  bool     `json:"available"`
	Generation int64    `json:"generation"`
	Title      string   `json:"title"`
	Text       string   `json:"text"`
	Notes      []string `json:"notes"`
}

// ParsePreview decodes a preview. An available refresh must name the prod
// generation it copies.
func ParsePreview(data []byte) (Preview, error) {
	var p Preview
	if err := json.Unmarshal(data, &p); err != nil {
		return Preview{}, fmt.Errorf("refresh preview: %w", err)
	}
	if p.Available && p.Generation < 1 {
		return Preview{}, errors.New("refresh preview: no prod generation")
	}
	if p.Title == "" {
		p.Title = "Refresh draft data from prod"
	}
	return p, nil
}

// ConfirmBody is the body of the refresh request: the user actor, the
// confirmation and the generation the dialog showed.
func ConfirmBody(session string, generation int64) string {
	raw, _ := json.Marshal(map[string]any{
		"actor":      map[string]string{"type": "user", "session": session},
		"confirm":    true,
		"generation": generation,
	})
	return string(raw)
}

// View is what the dialog shows.
type View struct {
	Open           bool
	Title, Text    string
	Notes          []string
	ConfirmEnabled bool
	ConfirmLabel   string
	Busy           bool
	Error, Result  string
}

// Dialog is the state of the refresh dialog. The zero value is closed.
type Dialog struct {
	open, busy  bool
	p           Preview
	err, result string
}

// Open shows a freshly fetched preview.
func (d *Dialog) Open(p Preview) {
	*d = Dialog{open: true, p: p}
}

// Close hides the dialog.
func (d *Dialog) Close() { d.open = false }

// IsOpen reports whether the dialog is shown.
func (d *Dialog) IsOpen() bool { return d.open }

func (d *Dialog) canConfirm() bool {
	return d.open && d.p.Available && !d.busy && d.result == ""
}

// Begin starts the refresh shown and returns the generation to send. It
// returns false when the button is not allowed now.
func (d *Dialog) Begin() (int64, bool) {
	if !d.canConfirm() {
		return 0, false
	}
	d.busy, d.err = true, ""
	return d.p.Generation, true
}

// Finish records the answer to the refresh request. Status 0 is a transport
// failure. A stale answer carries the current preview, which replaces the one
// on screen so the user confirms what they read.
func (d *Dialog) Finish(status int, body string) {
	d.busy = false
	var e struct {
		Error   string   `json:"error"`
		Code    string   `json:"code"`
		Refresh *Preview `json:"refresh"`
		Plan    struct {
			State string `json:"state"`
		} `json:"plan"`
	}
	_ = json.Unmarshal([]byte(body), &e)
	switch {
	case status == 200:
		d.result = fmt.Sprintf("Draft data is now a copy of prod generation %d.", d.p.Generation)
		if e.Plan.State == "waiting" {
			d.result += " A step that removes data waits for you to confirm it."
		}
	case e.Code == "stale_refresh":
		if e.Refresh != nil && (!e.Refresh.Available || e.Refresh.Generation > 0) {
			title := d.p.Title
			d.p = *e.Refresh
			if d.p.Title == "" {
				d.p.Title = title
			}
		}
		d.err = "Prod changed since you opened this. Review the new text, then confirm again."
	case e.Error != "":
		d.err = e.Error
	case status == 0:
		d.err = "Cannot reach the server."
	default:
		d.err = fmt.Sprintf("The server said %d.", status)
	}
}

// View derives the dialog.
func (d *Dialog) View() View {
	v := View{Open: d.open, Busy: d.busy, Error: d.err, Result: d.result}
	if !d.open {
		return v
	}
	v.Title, v.Text, v.Notes = d.p.Title, d.p.Text, d.p.Notes
	v.ConfirmEnabled = d.canConfirm()
	v.ConfirmLabel = "Replace draft data"
	if d.busy {
		v.ConfirmLabel = "Refreshing…"
	}
	return v
}
