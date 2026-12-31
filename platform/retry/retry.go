// Package retry decides whether a failed delivery attempt is retried and when.
// The strategies are the ones compared in the retry-strategies experiment.
package retry

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"
)

const (
	Fixed             = "fixed"
	Exponential       = "exponential"
	ExponentialJitter = "exponential-jitter"
)

var Strategies = []string{Fixed, Exponential, ExponentialJitter}

type Policy struct {
	Strategy    string
	Base        time.Duration
	Max         time.Duration
	MaxAttempts int
	// HonorRetryAfter uses the receiver's Retry-After (429, 503) instead of
	// the computed delay, capped at Max.
	HonorRetryAfter bool
}

func (p Policy) Validate() error {
	switch {
	case !slices.Contains(Strategies, p.Strategy):
		return fmt.Errorf("RETRY_STRATEGY must be one of %v", Strategies)
	case p.Base <= 0 || p.Max < p.Base:
		return fmt.Errorf("retry delays must satisfy 0 < RETRY_BASE <= RETRY_MAX")
	case p.MaxAttempts < 1:
		return fmt.Errorf("DELIVERY_MAX_ATTEMPTS must be >= 1")
	}
	return nil
}

// Delay is the wait before the next attempt after attempt number n (1-based)
// failed. Full jitter draws uniformly from [0, exponential delay], which
// spreads retries of a shared outage over the whole interval.
func (p Policy) Delay(n int, retryAfter time.Duration) time.Duration {
	if p.HonorRetryAfter && retryAfter > 0 {
		return min(retryAfter, p.Max)
	}
	if p.Strategy == Fixed {
		return p.Base
	}
	d := p.Max
	if shift := n - 1; shift < 62 && p.Base<<shift > 0 && p.Base<<shift < p.Max {
		d = p.Base << shift
	}
	if p.Strategy == ExponentialJitter {
		return rand.N(d + 1)
	}
	return d
}

// Retryable reports whether a failed attempt may succeed later: network
// errors, timeouts, 408, 425, 429, and 5xx. Other 4xx responses mean the
// request itself is rejected; they fail terminally and can be replayed
// manually after the merchant fixes the endpoint.
func Retryable(statusCode int) bool {
	switch {
	case statusCode == 0:
		return true
	case statusCode >= 500:
		return true
	default:
		return statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooEarly ||
			statusCode == http.StatusTooManyRequests
	}
}

// ParseRetryAfter reads delay-seconds or an HTTP date; 0 means absent or invalid.
func ParseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	var secs int
	if _, err := fmt.Sscanf(v, "%d", &secs); err == nil && fmt.Sprint(secs) == v {
		return max(time.Duration(secs)*time.Second, 0)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}
