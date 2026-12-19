package logic

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// Run statuses.
const (
	StatusOK      = "ok"
	StatusError   = "error"
	StatusTimeout = "timeout"
	// StatusRejected marks an event that was dropped because too many event
	// runs were already running or waiting.
	StatusRejected = "rejected"
	// StatusSkipped marks a schedule fire that belonged to an older model.
	StatusSkipped = "skipped"
)

// Run is the record of one execution of a graph. It holds timings and error
// messages, never request bodies, payloads, step outputs or secrets.
type Run struct {
	ID          string    `json:"id"`
	Block       string    `json:"block"`
	Trigger     string    `json:"trigger"`
	TriggerKind string    `json:"triggerKind"`
	Status      string    `json:"status"`
	Error       string    `json:"error,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	EndedAt     time.Time `json:"endedAt"`
	DurationMS  int64     `json:"durationMs"`
	Steps       []StepRun `json:"steps"`
}

// StepRun is the timing of one step. Attempts is above 1 when the step was
// retried.
type StepRun struct {
	Node   string `json:"node"`
	Slug   string `json:"slug,omitempty"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	// ErrorClass sorts a failed code step: build, timeout, memory, output,
	// input, panic, code, host or unavailable. Empty for other steps.
	ErrorClass string `json:"errorClass,omitempty"`
	Attempts   int    `json:"attempts"`
	DurationMS int64  `json:"durationMs"`
}

// runLog keeps the newest runs of each block in a bounded ring, in the order
// they finished, and apart from the ring each block's latest outcome: its last
// finished run that is not a skipped schedule fire. The outcome outlives the
// ring, so a failure stays the outcome however many skipped fires follow it.
// retain drops the blocks a new model no longer has.
type runLog struct {
	mu    sync.Mutex
	limit int
	rings map[string]*ring
	last  map[string]Run
}

type ring struct {
	buf  []Run
	next int
	full bool
}

func newRunLog(limit int) *runLog {
	return &runLog{limit: limit, rings: map[string]*ring{}, last: map[string]Run{}}
}

func (l *runLog) add(r Run) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.Status != StatusSkipped {
		l.last[r.Block] = r
	}
	rg := l.rings[r.Block]
	if rg == nil {
		rg = &ring{buf: make([]Run, 0, min(l.limit, 16))}
		l.rings[r.Block] = rg
	}
	if len(rg.buf) < l.limit {
		rg.buf = append(rg.buf, r)
		return
	}
	rg.buf[rg.next] = r
	rg.next = (rg.next + 1) % l.limit
	rg.full = true
}

// retain drops the records of every other block. It does not refuse later
// records: a run that was on its way when its block went, or that finishes in
// the moment a new model is published, is kept until the next retain. Refusing
// by membership would lose the first runs of a block that was just added.
func (l *runLog) retain(blocks map[string]bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for b := range l.rings {
		if !blocks[b] {
			delete(l.rings, b)
		}
	}
	for b := range l.last {
		if !blocks[b] {
			delete(l.last, b)
		}
	}
}

// list returns the runs of a block, the last finished first.
func (l *runLog) list(block string) []Run {
	l.mu.Lock()
	defer l.mu.Unlock()
	rg := l.rings[block]
	out := []Run{}
	if rg == nil {
		return out
	}
	for i := range rg.buf {
		r := rg.at(i)
		r.Steps = append([]StepRun{}, r.Steps...)
		out = append(out, r)
	}
	return out
}

// at returns the i-th newest run of the ring.
func (rg *ring) at(i int) Run {
	// The newest entry sits just before next once the ring has wrapped, and
	// at the end before that.
	n := len(rg.buf)
	idx := n - 1 - i
	if rg.full {
		idx = ((rg.next-1-i)%n + n) % n
	}
	return rg.buf[idx]
}

// latest returns the latest outcome of every block, ordered by block ID.
func (l *runLog) latest() []Run {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Run, 0, len(l.last))
	for _, r := range l.last {
		r.Steps = append([]StepRun{}, r.Steps...)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Run) int { return strings.Compare(a.Block, b.Block) })
	return out
}
