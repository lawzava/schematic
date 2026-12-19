package form

import "strings"

// Edit is one queued change from the inspector. What it sends is built by the
// caller when the edit is released (see Queue.Next), so it is made from the
// state of that moment, not of the moment it was typed.
type Edit struct {
	// Key identifies the control that made it, and always includes the block:
	// "<blockID>|config:/db/engine". A problem is shown next to that control.
	Key string
	// Scope lists the fields the change writes, as "<blockID>/config/tables",
	// "<blockID>/intent", "<blockID>/name". Two scopes overlap when they are
	// equal or one is an ancestor of the other. Without a scope the Key is the
	// scope.
	Scope []string
	// Coalesce lets a newer edit with exactly the same Key replace this one while
	// it has not been sent (typing sends the last text, not each pause).
	Coalesce bool
	// Tag is the caller's own reference, unique per edit.
	Tag string
}

// Queue schedules the inspector's writes. Writes to different scopes may be in
// flight together, but there is at most one per overlapping scope: a later edit
// to a scope waits until the earlier write is accepted and a snapshot at or
// past that revision has been shown (Synced). Only then does it send, with a
// base revision taken from what the controls show (BaseFor), so a remote write
// that came between is never skipped over. An edit never overtakes an earlier
// one it overlaps.
//
// It is not safe for concurrent use.
type Queue struct {
	pending  []Edit
	inflight []Edit
	waiting  map[string]int64 // scope -> revision of an accepted write no snapshot has shown yet
	synced   int64            // newest snapshot revision shown
}

func scopesOf(e Edit) []string {
	if len(e.Scope) > 0 {
		return e.Scope
	}
	return []string{e.Key}
}

// Push queues an edit. A coalescing edit replaces an unsent edit with the same
// Key; it goes to the end of the queue.
func (q *Queue) Push(e Edit) {
	if e.Coalesce {
		for i := range q.pending {
			if q.pending[i].Coalesce && q.pending[i].Key == e.Key {
				q.pending = append(q.pending[:i], q.pending[i+1:]...)
				break
			}
		}
	}
	q.pending = append(q.pending, e)
}

// Next releases the oldest edit that nothing in its way: no write in flight or
// waiting for a snapshot on an overlapping scope, and no earlier queued edit on
// one. It reports false when there is none.
func (q *Queue) Next() (Edit, bool) {
	var held []string // scopes of earlier edits that could not go
	for i, e := range q.pending {
		if q.blocked(e, held) {
			held = append(held, scopesOf(e)...)
			continue
		}
		q.pending = append(q.pending[:i], q.pending[i+1:]...)
		q.inflight = append(q.inflight, e)
		return e, true
	}
	return Edit{}, false
}

func (q *Queue) blocked(e Edit, held []string) bool {
	for _, s := range scopesOf(e) {
		for _, h := range held {
			if scopesOverlap(s, h) {
				return true
			}
		}
		for _, f := range q.inflight {
			for _, fs := range scopesOf(f) {
				if scopesOverlap(s, fs) {
					return true
				}
			}
		}
		for w := range q.waiting {
			if scopesOverlap(s, w) {
				return true
			}
		}
	}
	return false
}

func (q *Queue) release(e Edit) {
	for i, f := range q.inflight {
		if f.Tag == e.Tag {
			q.inflight = append(q.inflight[:i], q.inflight[i+1:]...)
			return
		}
	}
}

// Done ends the write of e that the server accepted at revision rev. Its scopes
// stay closed until Synced reports a snapshot at or past rev.
func (q *Queue) Done(e Edit, rev int64) {
	q.release(e)
	if rev <= q.synced {
		return
	}
	if q.waiting == nil {
		q.waiting = map[string]int64{}
	}
	for _, s := range scopesOf(e) {
		q.waiting[s] = max(q.waiting[s], rev)
	}
}

// Failed ends the write of e that was rejected or never arrived. Its scopes
// open at once.
func (q *Queue) Failed(e Edit) { q.release(e) }

// Synced reports that the controls now show the snapshot at revision rev.
func (q *Queue) Synced(rev int64) {
	q.synced = max(q.synced, rev)
	for s, w := range q.waiting {
		if w <= q.synced {
			delete(q.waiting, s)
		}
	}
}

// Len is the number of edits not sent yet.
func (q *Queue) Len() int { return len(q.pending) }

func scopesOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
