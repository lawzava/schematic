package model

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// crockford is the ULID alphabet.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// ulidGen makes ULIDs that sort by creation time. Within one millisecond it
// increments the previous random part, so IDs from one generator are strictly
// increasing.
type ulidGen struct {
	mu      sync.Mutex
	lastMS  uint64
	lastRnd [10]byte
	rand    func([]byte) error
}

func newULIDGen() *ulidGen {
	return &ulidGen{rand: func(b []byte) error { _, err := rand.Read(b); return err }}
}

// next returns a new ULID for time t.
func (g *ulidGen) next(t time.Time) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ms := uint64(t.UnixMilli())
	if ms < g.lastMS {
		ms = g.lastMS // the clock went back; stay monotonic
	}
	if ms == g.lastMS && g.lastMS != 0 {
		inc(&g.lastRnd)
	} else if err := g.rand(g.lastRnd[:]); err != nil {
		return "", err
	}
	g.lastMS = ms
	return encodeULID(ms, g.lastRnd), nil
}

// inc adds one to a big-endian 80-bit counter, wrapping on overflow.
func inc(b *[10]byte) {
	for i := len(b) - 1; i >= 0; i-- {
		b[i]++
		if b[i] != 0 {
			return
		}
	}
}

func encodeULID(ms uint64, rnd [10]byte) string {
	var out [26]byte
	for i := 9; i >= 0; i-- {
		out[i] = crockford[ms&31]
		ms >>= 5
	}
	// 80 random bits become 16 base32 characters.
	var acc uint64
	var bits uint
	n := 10
	for _, by := range rnd {
		acc = acc<<8 | uint64(by)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[n] = crockford[(acc>>bits)&31]
			n++
		}
	}
	return string(out[:])
}

var errBadID = errors.New("not a ULID")

// ValidID reports whether id looks like a ULID: 26 Crockford base32
// characters, the first at most '7' so the value fits in 128 bits.
func ValidID(id string) bool { return checkID(id) == nil }

func checkID(id string) error {
	if len(id) != 26 {
		return fmt.Errorf("%w: want 26 characters, got %d", errBadID, len(id))
	}
	for i := 0; i < len(id); i++ {
		if !strings.ContainsRune(crockford, rune(id[i])) {
			return fmt.Errorf("%w: bad character %q", errBadID, id[i])
		}
	}
	if id[0] > '7' {
		return fmt.Errorf("%w: overflow", errBadID)
	}
	return nil
}
