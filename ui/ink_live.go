//go:build js

package main

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/lawzava/schematic/ui/proj"
)

// queueInk is called with the canvas lock held, exactly like drop. Pending
// serializes it with layout writes; the frame kicks the pump after unlocking.
func (l *live) queueInk(typ string, args json.RawMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pend.Enqueue(typ, args)
}

func (l *live) writeInk(s proj.Send, key string, baseRev int64) {
	fail := func(why string) {
		l.hook.AddError(s.Type + ": " + why)
		consoleError(s.Type+":", why)
		if s.Type == "ink.remove" || s.Type == "ink.add" {
			var args struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(s.Args, &args) == nil {
				if sink, ok := l.sink.(interface{ inkFailed(string, string) }); ok {
					sink.inkFailed(s.Type, args.ID)
				}
			}
		}
		l.refresh()
	}
	body, err := s.Change(l.session, key, baseRev)
	if err != nil {
		fail(err.Error())
		return
	}
	for attempt := 0; ; attempt++ {
		status, text, err := fetchJSON("POST", l.apiPath("/changes"), string(body))
		if err == nil && status == 200 {
			// Refresh also covers a committed change whose event has not yet been
			// logged; the usual SSE stream continues to deliver remote annotations.
			l.refresh()
			return
		}
		why := "server said " + strconv.Itoa(status) + ": " + text
		if err != nil {
			why = err.Error()
		}
		if (err != nil || status >= 500) && attempt+1 < writeAttempts {
			time.Sleep(proj.Backoff(attempt))
			continue
		}
		fail(why)
		return
	}
}
