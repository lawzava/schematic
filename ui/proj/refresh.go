package proj

import (
	"encoding/json"
	"fmt"
	"time"
)

// Refresher decides when the canvas refetches the snapshot. Events carry
// sequence numbers; a snapshot carries the sequence it contains.
//
// A resync (the server lost events, or the log was replaced and restarted at
// a lower number) or a reconnect starts a new generation. Sequence numbers
// are only comparable within one generation, so applied (the sequence of the
// snapshot on screen) and highest (the newest event heard of) belong to the
// current generation and start over at a resync. Every fetch records the
// generation it started in and passes it back to Fetched; an answer from an
// older generation is dropped, never applied and never counted, and a new
// fetch follows. Within a generation:
//
//   - an event newer than the applied snapshot needs a fetch;
//   - only one fetch runs at a time, and events that arrive meanwhile are
//     covered by a follow-up fetch unless the snapshot already includes them.
//
// It is not safe for concurrent use; the caller serialises access.
type Refresher struct {
	gen      int64
	applied  int64 // sequence of the snapshot on screen, in this generation
	highest  int64 // newest event sequence heard of, in this generation
	fresh    bool  // a snapshot of this generation is on screen
	inflight bool
}

// Gen is the current generation. Read it when a fetch starts and pass it to
// Fetched.
func (r *Refresher) Gen() int64 { return r.gen }

// Applied is the sequence of the snapshot on screen, or 0 when none of the
// current generation is.
func (r *Refresher) Applied() int64 { return r.applied }

// Event reports that the server announced sequence seq (resync: events were
// lost or the log restarted). It returns true when the caller must start a
// fetch now; the caller then calls Fetched when the fetch ends.
func (r *Refresher) Event(seq int64, resync bool) bool {
	if resync {
		r.gen++
		r.applied, r.highest, r.fresh = 0, seq, false
	} else {
		if r.fresh && seq <= r.applied {
			return false // already in the snapshot on screen
		}
		r.highest = max(r.highest, seq)
	}
	if r.inflight {
		return false
	}
	r.inflight = true
	return true
}

// Fetched reports that the running fetch, started in generation gen, ended
// with a snapshot containing sequence snapSeq. apply says whether the
// snapshot may go on screen; again says that another fetch must start now.
func (r *Refresher) Fetched(snapSeq, gen int64) (apply, again bool) {
	if gen != r.gen {
		return false, true // a resync overtook this fetch: fetch again
	}
	r.applied = max(r.applied, snapSeq)
	r.fresh = true
	if r.highest > r.applied {
		return true, true
	}
	r.inflight = false
	return true, false
}

// Backoff is the wait before retry number attempt (0 based): 0.5 s doubling
// to 10 s.
func Backoff(attempt int) time.Duration {
	attempt = min(max(attempt, 0), 5)
	return min(500*time.Millisecond<<attempt, 10*time.Second)
}

// Event is a decoded server-sent event.
type Event struct {
	// Known is false for event types the canvas ignores.
	Known    bool
	Seq      int64
	Revision int64
	Resync   bool
	Semantic bool
	// Session is the session of the actor that made the change, if any.
	Session string
}

// ParseEvent decodes the data of an SSE event of the given type ("change" or
// "resync").
func ParseEvent(typ, data string) (Event, error) {
	switch typ {
	case "change":
		var c struct {
			Seq      int64 `json:"seq"`
			Revision int64 `json:"revision"`
			Semantic bool  `json:"semantic"`
			Actor    struct {
				Session string `json:"session"`
			} `json:"actor"`
		}
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			return Event{}, fmt.Errorf("change event: %w", err)
		}
		return Event{Known: true, Seq: c.Seq, Revision: c.Revision, Semantic: c.Semantic, Session: c.Actor.Session}, nil
	case "resync":
		var c struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			return Event{}, fmt.Errorf("resync event: %w", err)
		}
		return Event{Known: true, Seq: c.Seq, Resync: true}, nil
	}
	return Event{}, nil
}
