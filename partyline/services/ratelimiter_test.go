package services

import (
	"testing"
	"time"
)

// TestRateLimiterPrunesElapsedWindows asserts the limiter does not keep a
// window for every key it has ever seen (task 25.2, PR-5): once a window has
// elapsed, the next record sweeps it out, so spoofed or one-off keys cannot
// grow the map without bound.
func TestRateLimiterPrunesElapsedWindows(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	now := start
	l := newLoginRateLimiter(5, time.Minute, func() time.Time { return now })

	for _, ip := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		l.record(ip)
	}
	if got := len(l.windows); got != 3 {
		t.Fatalf("windows = %d, want 3", got)
	}

	now = start.Add(time.Minute)
	l.record("198.51.100.4")
	if got := len(l.windows); got != 1 {
		t.Fatalf("windows after the window elapsed = %d, want 1 (only the live key)", got)
	}
	if _, ok := l.windows["198.51.100.4"]; !ok {
		t.Fatal("the live key was pruned")
	}
}
