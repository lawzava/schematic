//go:build js

package main

import (
	"time"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/proj"
)

// The inspector's semantic writes (config, intent, name, notes, reset) have
// their own queue (form.Queue), apart from the canvas's layout and ink writes
// (proj.Pending). Independent ordering is safe: layout and ink touch no field,
// never raise the revision and are last-writer-wins on the server, so they can
// neither conflict with nor be reordered against a field edit of the same
// block. api.TestLayoutAndFieldEditsOfOneBlockDoNotConflict pins that. Both
// queues draw idempotency keys from the same live.keys counter.
//
// sendEdit posts one change from this tab's user actor and returns the status
// and body of the answer. A network error or a 5xx answer is retried with the
// same idempotency key, which the server treats as a replay, never a second
// write. The caller (the inspector's queue) sends one change at a time.
func (l *live) sendEdit(ops []form.Op, baseRev int64) (int, string, error) {
	l.mu.Lock()
	key := l.keys.Next(l.session)
	l.mu.Unlock()
	body, err := form.BuildChange(l.session, key, baseRev, ops...)
	if err != nil {
		return 0, "", err
	}
	for attempt := 0; ; attempt++ {
		status, text, err := fetchJSON("POST", l.apiPath("/changes"), string(body))
		if (err == nil && status < 500) || attempt+1 >= writeAttempts {
			return status, text, err
		}
		time.Sleep(proj.Backoff(attempt))
	}
}
