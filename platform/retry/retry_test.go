package retry

import (
	"testing"
	"time"
)

func TestDelay(t *testing.T) {
	exp := Policy{Strategy: Exponential, Base: time.Second, Max: 30 * time.Second, MaxAttempts: 8}
	for n, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 5: 16 * time.Second, 6: 30 * time.Second, 100: 30 * time.Second} {
		if got := exp.Delay(n, 0); got != want {
			t.Errorf("exponential attempt %d: got %v, want %v", n, got, want)
		}
	}

	fixed := exp
	fixed.Strategy = Fixed
	if got := fixed.Delay(7, 0); got != time.Second {
		t.Errorf("fixed: got %v", got)
	}

	jitter := exp
	jitter.Strategy = ExponentialJitter
	for range 1000 {
		if got := jitter.Delay(3, 0); got < 0 || got > 4*time.Second {
			t.Fatalf("jitter attempt 3 out of [0, 4s]: %v", got)
		}
	}

	honor := exp
	honor.HonorRetryAfter = true
	if got := honor.Delay(1, 5*time.Second); got != 5*time.Second {
		t.Errorf("Retry-After honoured: got %v", got)
	}
	if got := honor.Delay(1, time.Hour); got != 30*time.Second {
		t.Errorf("Retry-After capped: got %v", got)
	}
	if got := exp.Delay(1, 5*time.Second); got != time.Second {
		t.Errorf("Retry-After ignored: got %v", got)
	}
}

func TestRetryable(t *testing.T) {
	for code, want := range map[int]bool{0: true, 500: true, 503: true, 429: true, 408: true, 400: false, 401: false, 404: false, 410: false} {
		if got := Retryable(code); got != want {
			t.Errorf("Retryable(%d) = %v, want %v", code, got, want)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":                              0,
		"3":                             3 * time.Second,
		"abc":                           0,
		"1.5":                           0,
		"Mon, 21 Dec 2026 12:00:10 GMT": 10 * time.Second,
		"Mon, 21 Dec 2026 11:00:00 GMT": 0,
	}
	for v, want := range cases {
		if got := ParseRetryAfter(v, now); got != want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}
