package chromemodel

import (
	"encoding/json"
	"fmt"
)

const (
	TimelinePageSize = 100
	TimelineLimit    = 500
)

type TimelineRequest struct {
	Before     int64
	generation uint64
}

func (t *Timeline) Open(open bool) {
	t.generation++
	t.open, t.Loading = open, false
	if open {
		t.Items, t.Before, t.More = nil, 0, false
	}
}

func (t *Timeline) CanLoadOlder() bool {
	return t.More && len(t.Items) < TimelineLimit
}

// Request reserves one bounded page. Ordinary SSE changes append directly;
// only opening, Refresh, resync or an explicit older request need a fetch.
func (t *Timeline) Request(older bool) (TimelineRequest, bool) {
	if !t.open || t.Loading || (older && !t.CanLoadOlder()) {
		return TimelineRequest{}, false
	}
	t.generation++
	t.Loading = true
	before := int64(0)
	if older {
		before = t.Before
	}
	return TimelineRequest{before, t.generation}, true
}

func (t *Timeline) Current(req TimelineRequest) bool {
	return t.open && t.Loading && req.generation == t.generation
}

func (t *Timeline) Failed(req TimelineRequest) bool {
	if !t.Current(req) {
		return false
	}
	t.Loading = false
	return true
}

func (t *Timeline) Loaded(req TimelineRequest, p Page) error {
	if !t.Failed(req) {
		return nil
	}
	if p.More && (p.Next <= 0 || (req.Before > 0 && p.Next >= req.Before)) {
		return fmt.Errorf("timeline page did not advance")
	}
	if req.Before == 0 && len(p.Items) > 0 {
		// A latest reload starts a new contiguous window. Keep overlapping
		// entries and SSE arrivals newer than the response, not a stale tail.
		oldest := p.Items[0].ID
		for _, e := range p.Items {
			oldest = min(oldest, e.ID)
		}
		for id := range t.Items {
			if id < oldest {
				delete(t.Items, id)
			}
		}
	}
	t.merge(p.Items)
	t.Before, t.More = p.Next, p.More
	return nil
}

// Event always returns attribution for badges, but retains history only while
// open. Operation IDs deduplicate SSE replays and overlapping page responses.
func (t *Timeline) Event(data []byte) ([]Entry, error) {
	var ev struct {
		Actor     Actor   `json:"actor"`
		CreatedAt string  `json:"createdAt"`
		Rationale string  `json:"rationale"`
		Ops       []Entry `json:"ops"`
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, err
	}
	for i := range ev.Ops {
		ev.Ops[i].Actor, ev.Ops[i].CreatedAt, ev.Ops[i].Rationale = ev.Actor, ev.CreatedAt, ev.Rationale
	}
	if t.open {
		t.merge(ev.Ops)
	}
	return ev.Ops, nil
}
