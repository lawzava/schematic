package inkmodel

// MaxSamples bounds the bridge backlog, including lifecycle events.
// Reserve an end event for every admitted contact; if a backlog contains only
// lifecycle events, reject new contacts until the frame drains it. Ordinary
// overload discards the oldest move, never an admitted contact's down/up.
const MaxSamples = 1024

// MaxContacts also bounds pointer state when frames keep draining but a
// broken input source continually starts contacts without ending them.
const MaxContacts = 32

// Queue is owned by the bridge under its mutex, independently of frames.
type Queue struct {
	samples []Sample
	active  map[int]bool
}

// Push reports whether the event was admitted. Callers capture only admitted
// downs. Blur supersedes the backlog, cancelling every contact in the frame.
func (q *Queue) Push(s Sample) bool {
	if s.Kind == "blur" {
		q.samples = []Sample{s}
		clear(q.active)
		return true
	}
	reserve := len(q.active)
	switch s.Kind {
	case "pointerdown":
		if q.active[s.ID] || reserve >= MaxContacts {
			return false
		}
		reserve++
	case "pointermove":
		if !q.active[s.ID] {
			return false
		}
	case "pointerup", "pointercancel", "lostpointercapture":
		if !q.active[s.ID] {
			return false
		}
		reserve--
	default:
		return false
	}
	for len(q.samples)+1+reserve > MaxSamples {
		oldest := -1
		for i, e := range q.samples {
			if e.Kind == "pointermove" {
				oldest = i
				break
			}
		}
		if oldest < 0 {
			return false
		}
		copy(q.samples[oldest:], q.samples[oldest+1:])
		q.samples = q.samples[:len(q.samples)-1]
	}
	if s.Kind == "pointerdown" {
		if q.active == nil {
			q.active = map[int]bool{}
		}
		q.active[s.ID] = true
	} else if s.Kind != "pointermove" {
		delete(q.active, s.ID)
	}
	q.samples = append(q.samples, s)
	return true
}

// Take drains the backlog but preserves the physical contact lifetimes.
func (q *Queue) Take() []Sample {
	samples := q.samples
	q.samples = nil
	return samples
}
