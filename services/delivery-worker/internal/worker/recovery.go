package worker

import (
	"sync"
	"time"
)

// RecoveryLimiter limits the request rate to an endpoint for Window after
// its last failed attempt, so the backlog that built up while it was failing
// reaches it at Rate requests per second instead of all at once when it
// recovers. The limit holds per worker process: N workers send up to N x
// Rate. A job over the limit is not sent but deferred to the time the
// limiter has reserved for it, without using up an attempt.
type RecoveryLimiter struct {
	Rate   float64
	Window time.Duration

	mu        sync.Mutex
	endpoints map[string]*recoveryState
	reserved  map[string]time.Time
}

type recoveryState struct {
	lastFailure time.Time
	tokens      float64
	updated     time.Time
}

func NewRecoveryLimiter(rate float64, window time.Duration) *RecoveryLimiter {
	return &RecoveryLimiter{Rate: rate, Window: window,
		endpoints: map[string]*recoveryState{}, reserved: map[string]time.Time{}}
}

func (l *RecoveryLimiter) burst() float64 { return max(1, l.Rate) }

// Admit reports how long the delivery must wait before it may be sent to the
// endpoint; 0 means now. A positive wait reserves that slot for the
// delivery, so it is admitted without a new reservation when it comes back.
func (l *RecoveryLimiter) Admit(deliveryID, endpointID string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.reserved[deliveryID]; ok {
		delete(l.reserved, deliveryID)
		return 0
	}
	e := l.endpoints[endpointID]
	if e == nil || now.Sub(e.lastFailure) > l.Window {
		return 0
	}
	e.tokens = min(l.burst(), e.tokens+now.Sub(e.updated).Seconds()*l.Rate)
	e.updated = now
	e.tokens--
	if e.tokens >= 0 {
		return 0
	}
	wait := time.Duration(-e.tokens / l.Rate * float64(time.Second))
	l.reserved[deliveryID] = now.Add(wait)
	return wait
}

// Failed starts or extends the endpoint's recovery window.
func (l *RecoveryLimiter) Failed(endpointID string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.endpoints[endpointID]
	if e == nil || now.Sub(e.lastFailure) > l.Window {
		e = &recoveryState{tokens: l.burst(), updated: now}
		l.endpoints[endpointID] = e
	}
	e.lastFailure = now
}

// Forget drops reservations that are past by more than grace (their job
// was claimed by another worker) and endpoints out of their window.
func (l *RecoveryLimiter) Forget(now time.Time, grace time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, at := range l.reserved {
		if now.Sub(at) > grace {
			delete(l.reserved, id)
		}
	}
	for id, e := range l.endpoints {
		if now.Sub(e.lastFailure) > l.Window {
			delete(l.endpoints, id)
		}
	}
}
