package inkmodel

import "crypto/rand"

// NewID returns a client-generated ULID-compatible identifier. Random IDs do
// not need a timestamp ordering: writes are serialized by the pending queue.
func NewID() string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	var b [26]byte
	rand.Read(b[:])
	for i := range b {
		mask := byte(31)
		if i == 0 {
			mask = 7 // 26 base32 digits must fit in 128 bits
		}
		b[i] = alphabet[b[i]&mask]
	}
	return string(b[:])
}

// LocalStroke is completed ink awaiting a matching snapshot, or a failed
// write retained on the canvas in the failure colour.
type LocalStroke struct {
	Stroke Stroke
	Failed bool
}

// Local retains completed ink until the snapshot confirms its client ID.
type Local map[string]LocalStroke

func (l *Local) Keep(id string, s Stroke) {
	if *l == nil {
		*l = Local{}
	}
	(*l)[id] = LocalStroke{Stroke: s}
}

func (l Local) Fail(id string) {
	if s, ok := l[id]; ok {
		s.Failed = true
		l[id] = s
	}
}

func (l Local) Settle(present map[string]bool) {
	for id := range l {
		if present[id] {
			delete(l, id)
		}
	}
}
