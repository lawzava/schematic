package feedback

import (
	"crypto/rand"
	"sync"
	"time"
)

// IDs are ULIDs: 48 bits of Unix milliseconds then 80 bits of entropy, in 26
// Crockford base32 characters. They sort by creation time as plain strings.
// The generator is monotonic: IDs made within one millisecond still increase.

const (
	idLen      = 26
	idAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

var idDecode = func() (t [256]int8) {
	for i := range t {
		t[i] = -1
	}
	for i := 0; i < len(idAlphabet); i++ {
		t[idAlphabet[i]] = int8(i)
	}
	return t
}()

type idGenerator struct {
	now func() time.Time

	mu      sync.Mutex
	lastMs  uint64
	entropy [10]byte
}

func newIDGenerator(now func() time.Time) *idGenerator {
	return &idGenerator{now: now}
}

// New returns the next ID.
func (g *idGenerator) New() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	ms := uint64(g.now().UnixMilli())
	if ms > g.lastMs {
		g.lastMs = ms
		if _, err := rand.Read(g.entropy[:]); err != nil {
			panic("feedback: crypto/rand failed: " + err.Error())
		}
		// Leave headroom so the in-millisecond counter cannot wrap.
		g.entropy[0] &= 0x7f
	} else {
		ms = g.lastMs
		for i := len(g.entropy) - 1; i >= 0; i-- {
			g.entropy[i]++
			if g.entropy[i] != 0 {
				break
			}
		}
	}
	return encodeID(ms, g.entropy)
}

func encodeID(ms uint64, e [10]byte) string {
	var out [idLen]byte
	for i := 9; i >= 0; i-- {
		out[i] = idAlphabet[ms&0x1f]
		ms >>= 5
	}
	// 80 bits of entropy -> 16 groups of 5 bits.
	var acc uint32
	var bits uint
	pos := 10
	for _, b := range e {
		acc = acc<<8 | uint32(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[pos] = idAlphabet[(acc>>bits)&0x1f]
			pos++
		}
	}
	return string(out[:])
}

// validID reports whether s is a canonical ID. It also guards every path
// built from an ID against traversal.
func validID(s string) bool {
	if len(s) != idLen || s[0] > '7' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if idDecode[s[i]] < 0 {
			return false
		}
	}
	return true
}

// idTime returns the creation time encoded in id.
func idTime(id string) (time.Time, bool) {
	if !validID(id) {
		return time.Time{}, false
	}
	var ms uint64
	for i := 0; i < 10; i++ {
		ms = ms<<5 | uint64(idDecode[id[i]])
	}
	return time.UnixMilli(int64(ms)).UTC(), true
}
