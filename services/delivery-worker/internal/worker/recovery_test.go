package worker

import (
	"fmt"
	"testing"
	"time"
)

func TestRecoveryLimiterAdmitsHealthyEndpoints(t *testing.T) {
	l := NewRecoveryLimiter(2, 30*time.Second)
	now := time.Now()
	for i := range 100 {
		if wait := l.Admit(fmt.Sprint(i), "ep", now); wait != 0 {
			t.Fatalf("delivery %d waits %s on an endpoint that never failed", i, wait)
		}
	}
}

func TestRecoveryLimiterSpacesBacklog(t *testing.T) {
	l := NewRecoveryLimiter(2, 30*time.Second)
	now := time.Now()
	l.Failed("ep", now)
	var waits []time.Duration
	for i := range 6 {
		waits = append(waits, l.Admit(fmt.Sprint(i), "ep", now))
	}
	want := []time.Duration{0, 0, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 2 * time.Second}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits = %v, want %v", waits, want)
		}
	}
	if wait := l.Admit("other", "ep2", now); wait != 0 {
		t.Fatalf("another endpoint waits %s", wait)
	}
	// A deferred delivery that comes back uses its reservation.
	if wait := l.Admit("3", "ep", now.Add(time.Second)); wait != 0 {
		t.Fatalf("reserved delivery waits %s", wait)
	}
}

func TestRecoveryLimiterWindowEnds(t *testing.T) {
	l := NewRecoveryLimiter(1, 10*time.Second)
	now := time.Now()
	l.Failed("ep", now)
	l.Admit("a", "ep", now)
	if wait := l.Admit("b", "ep", now); wait == 0 {
		t.Fatal("second request within the window was not limited")
	}
	later := now.Add(11 * time.Second)
	if wait := l.Admit("c", "ep", later); wait != 0 {
		t.Fatalf("request after the window waits %s", wait)
	}
	l.Forget(later, time.Second)
	if len(l.reserved) != 0 || len(l.endpoints) != 0 {
		t.Fatalf("Forget kept %d reservations and %d endpoints", len(l.reserved), len(l.endpoints))
	}
}
