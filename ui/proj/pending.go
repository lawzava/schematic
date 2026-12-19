package proj

import "encoding/json"

// Geom is a block rectangle in world dp.
type Geom struct{ X, Y, W, H float64 }

type pend struct {
	g     Geom
	n     uint64
	acked bool
	seq   int64
}

// Send is one layout or ink write handed out by Next.
type Send struct {
	ID    string
	Geom  Geom
	Token uint64
	// Type and Args are set for presentation writes other than layout.
	Type string
	Args json.RawMessage
}

// Pending holds drags that were released but that the server's snapshots do
// not show yet, and the queue that writes them. Without the first, a
// snapshot fetched before the layout change committed would move the block
// back for a moment. The queue makes writes one at a time, in drop order,
// with one write per block carrying its latest position, so the server never
// commits an older drop after a newer one. It is not safe for concurrent
// use; the caller serialises access.
type Pending struct {
	m        map[string]pend
	n        uint64
	queue    []Send // layout drops and other presentation writes, oldest first
	inflight bool
}

// Drop records a released drag, queues it for writing and returns its token.
// A newer drop of the same block replaces the older one: if the older is
// still queued it keeps its place with the new position, unless an ink write
// separates the drops. Ink is an ordering barrier. An in-flight drop also
// forces the new one to be queued afterwards.
func (p *Pending) Drop(id string, x, y, w, h float64) uint64 {
	if p.m == nil {
		p.m = map[string]pend{}
	}
	p.n++
	p.m[id] = pend{g: Geom{x, y, w, h}, n: p.n}
	s := Send{ID: id, Geom: p.m[id].g, Token: p.n}
	for i := len(p.queue) - 1; i >= 0; i-- {
		q := p.queue[i]
		if q.Type != "" {
			break
		}
		if q.ID == id {
			p.queue[i] = s
			return p.n
		}
	}
	p.queue = append(p.queue, s)
	return p.n
}

// Next hands out the next write, or false while one is in flight or nothing
// is queued. Call Finished when the write ends, whatever its result.
func (p *Pending) Next() (Send, bool) {
	if p.inflight || len(p.queue) == 0 {
		return Send{}, false
	}
	s := p.queue[0]
	p.queue = p.queue[1:]
	p.inflight = true
	return s, true
}

// Finished ends the write that Next handed out.
func (p *Pending) Finished() { p.inflight = false }

// Get returns the pending geometry of a block. It is safe to call on a nil
// Pending.
func (p *Pending) Get(id string) (Geom, bool) {
	if p == nil {
		return Geom{}, false
	}
	e, ok := p.m[id]
	return e.g, ok
}

// Acked records that the server accepted drop n; its event has sequence seq
// (0 when the event is not recorded yet). The drop stays visible until a
// snapshot at or past seq is applied. An ack of an older drop is ignored.
func (p *Pending) Acked(id string, n uint64, seq int64) {
	if e, ok := p.m[id]; ok && e.n == n {
		e.acked, e.seq = true, seq
		p.m[id] = e
	}
}

// Failed forgets drop n after the server refused it or could not be reached,
// and reports whether it removed an override (the caller then rebuilds the
// scene). A newer drop of the block stays.
func (p *Pending) Failed(id string, n uint64) bool {
	if e, ok := p.m[id]; ok && e.n == n {
		delete(p.m, id)
		return true
	}
	return false
}

// Settle forgets the acknowledged drops that the snapshot with sequence
// snapSeq already contains, and reports whether it removed any (the caller
// then rebuilds the scene from the latest snapshot).
func (p *Pending) Settle(snapSeq int64) bool {
	removed := false
	for id, e := range p.m {
		if e.acked && e.seq <= snapSeq {
			delete(p.m, id)
			removed = true
		}
	}
	return removed
}
