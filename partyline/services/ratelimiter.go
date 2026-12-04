package services

import (
	"sync"
	"time"
)

// Default per-IP login rate-limit policy. The key space is only acceptable for
// a demo when paired with hash-only storage and per-IP throttling, so the
// budget is deliberately small and the window short enough to stay
// demo-friendly while still blunting brute-force attempts.
const (
	// defaultLoginBudget is the number of login attempts permitted per client
	// IP within one window before further attempts are throttled.
	defaultLoginBudget = 5
	// defaultLoginWindow is the rolling window over which the budget applies.
	defaultLoginWindow = 1 * time.Minute

	// defaultCreateHomeBudget and defaultCreateHomeWindow limit how many homes
	// one client IP can create. Create home is unauthenticated and costs a
	// bcrypt hash plus an insert, so a script must not loop it. The budget is
	// well above one docker-tagged integration run (about 14 homes) so a few
	// back-to-back runs from one IP still pass.
	defaultCreateHomeBudget = 60
	defaultCreateHomeWindow = 10 * time.Minute
)

// loginRateLimiter is an in-memory, per-IP fixed-window limiter. It is
// intentionally simple (a demo-scoped allocator, not a distributed limiter):
// each client IP accrues attempts within a window and is throttled once the
// budget is exceeded, with the window resetting after it elapses.
//
// The clock is injectable so unit tests (task 2.3) can advance time to exercise
// both the throttle and the post-window reset without sleeping.
type loginRateLimiter struct {
	budget int
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	windows map[string]*limiterWindow
	// lastSweep is when record last dropped elapsed windows. Sweeping at most
	// once per window keeps the cost amortized while bounding the map to the
	// keys seen in roughly the last two windows.
	lastSweep time.Time
}

// limiterWindow tracks the attempt count for one client IP within the current
// fixed window that began at start.
type limiterWindow struct {
	start time.Time
	count int
}

// newLoginRateLimiter builds a limiter with the given budget, window, and
// clock. A nil clock defaults to time.Now; a non-positive budget or window
// falls back to the defaults so a misconfigured caller still gets protection.
func newLoginRateLimiter(budget int, window time.Duration, now func() time.Time) *loginRateLimiter {
	if budget <= 0 {
		budget = defaultLoginBudget
	}
	if window <= 0 {
		window = defaultLoginWindow
	}
	if now == nil {
		now = time.Now
	}
	return &loginRateLimiter{
		budget:  budget,
		window:  window,
		now:     now,
		windows: map[string]*limiterWindow{},
	}
}

// exceeded reports whether the client IP has already used its full attempt
// budget within the current window. It is a pure read: it rolls a stale window
// closed (so an IP whose window has elapsed is no longer throttled) but does
// not consume any budget. An empty ip is treated as its own bucket.
func (l *loginRateLimiter) exceeded(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	w := l.windows[ip]
	if w == nil {
		return false
	}
	if l.now().Sub(w.start) >= l.window {
		// The window has elapsed; attempts are permitted again.
		delete(l.windows, ip)
		return false
	}
	return w.count >= l.budget
}

// record charges one attempt against the client IP's current window, opening a
// fresh window if none is active or the previous one has elapsed. It is called
// after exceeded returns false so each permitted attempt is counted. An empty
// ip is treated as its own bucket. At most once per window it also drops every
// elapsed window, so keys that are never seen again do not accumulate.
func (l *loginRateLimiter) record(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if now.Sub(l.lastSweep) >= l.window {
		for k, w := range l.windows {
			if now.Sub(w.start) >= l.window {
				delete(l.windows, k)
			}
		}
		l.lastSweep = now
	}
	w := l.windows[ip]
	if w == nil || now.Sub(w.start) >= l.window {
		l.windows[ip] = &limiterWindow{start: now, count: 1}
		return
	}
	w.count++
}
