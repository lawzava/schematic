package auth

import (
	"sync"
	"time"
)

// Limits bound sign-in and sign-up attempts. Counters live in memory: a
// restart clears them, which only ever helps a legitimate user.
type Limits struct {
	// SigninPerEmail and SigninPerClient count sign-in attempts inside Window.
	// An attempt counts before the password is checked, whether or not the
	// email exists, so the limit is no existence oracle. A good sign-in gives
	// its attempt back and clears the email's counter.
	SigninPerEmail  int
	SigninPerClient int
	Window          time.Duration
	// SignupPerClient counts sign-up attempts inside SignupWindow.
	SignupPerClient int
	SignupWindow    time.Duration
}

func defaultLimits() Limits {
	return Limits{SigninPerEmail: 5, SigninPerClient: 20, Window: 15 * time.Minute, SignupPerClient: 20, SignupWindow: time.Hour}
}

func (l Limits) withDefaults() Limits {
	d := defaultLimits()
	if l.SigninPerEmail > 0 {
		d.SigninPerEmail = l.SigninPerEmail
	}
	if l.SigninPerClient > 0 {
		d.SigninPerClient = l.SigninPerClient
	}
	if l.Window > 0 {
		d.Window = l.Window
	}
	if l.SignupPerClient > 0 {
		d.SignupPerClient = l.SignupPerClient
	}
	if l.SignupWindow > 0 {
		d.SignupWindow = l.SignupWindow
	}
	return d
}

// maxBuckets bounds the limiter's memory. When it is full of live buckets a new
// key is refused: the limiter fails closed.
const maxBuckets = 50_000

type bucket struct {
	count  int
	start  time.Time
	window time.Duration
}

type limiter struct {
	now     func() time.Time
	mu      sync.Mutex
	buckets map[string]*bucket
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, buckets: map[string]*bucket{}}
}

// take counts one attempt on key. It reports whether the attempt is allowed
// and, when it is not, how long until the window ends.
func (l *limiter) take(key string, limit int, window time.Duration) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b != nil && !now.Before(b.start.Add(b.window)) {
		delete(l.buckets, key)
		b = nil
	}
	if b == nil {
		if len(l.buckets) >= maxBuckets {
			l.purgeLocked(now)
			if len(l.buckets) >= maxBuckets {
				return false, window
			}
		}
		b = &bucket{start: now, window: window}
		l.buckets[key] = b
	}
	if b.count >= limit {
		return false, b.start.Add(b.window).Sub(now)
	}
	b.count++
	return true, 0
}

// refund gives one attempt back.
func (l *limiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.buckets[key]; b != nil && b.count > 0 {
		b.count--
	}
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, key)
}

func (l *limiter) purgeLocked(now time.Time) {
	for k, b := range l.buckets {
		if !now.Before(b.start.Add(b.window)) {
			delete(l.buckets, k)
		}
	}
}
