// Package isolation decides how many due jobs each merchant may start in one
// claim round (stage 6, RQ5). The decision uses the global state of the job
// table, so it holds across all worker replicas.
package isolation

import (
	"fmt"
	"slices"
)

const (
	// None claims the oldest due jobs regardless of merchant.
	None = "none"
	// Concurrency caps the deliveries in flight per merchant.
	Concurrency = "concurrency"
	// Fair gives every merchant with work a max-min fair share of the slots.
	Fair = "fair"
)

var Modes = []string{None, Concurrency, Fair}

func Valid(m string) bool { return slices.Contains(Modes, m) }

// Load is one merchant's state: due jobs (counted up to the claim limit) and
// jobs in flight on any worker.
type Load struct {
	MerchantID string
	Due        int
	InFlight   int
}

// Allocate returns how many jobs to claim per merchant, at most free in
// total. maxInFlight applies to Concurrency.
//
// Fair computes a max-min fair split of the capacity visible to this claim
// (all jobs in flight plus this worker's free slots) over each merchant's
// demand (in flight plus due), then grants each merchant its share minus
// what it already runs. A merchant that needs little keeps all it needs; the
// rest is shared equally among the merchants that want more, so a slow
// merchant cannot hold more slots than any other busy merchant.
func Allocate(mode string, loads []Load, free, maxInFlight int) (map[string]int, error) {
	alloc := map[string]int{}
	switch mode {
	case Concurrency:
		for _, l := range loads {
			if n := min(l.Due, maxInFlight-l.InFlight); n > 0 {
				alloc[l.MerchantID] = n
			}
		}
	case Fair:
		capacity := free
		demand := make([]int, len(loads))
		for i, l := range loads {
			capacity += l.InFlight
			demand[i] = l.InFlight + l.Due
		}
		share := waterFill(demand, capacity)
		for i, l := range loads {
			if n := min(l.Due, share[i]-l.InFlight); n > 0 {
				alloc[l.MerchantID] = n
			}
		}
	default:
		return nil, fmt.Errorf("isolation mode %q has no per-merchant allocation", mode)
	}
	return trim(loads, alloc, free), nil
}

// waterFill splits capacity one slot at a time, round robin over the
// demands that are not yet met: the integer form of max-min fairness.
func waterFill(demand []int, capacity int) []int {
	share := make([]int, len(demand))
	for capacity > 0 {
		gave := false
		for i := range demand {
			if capacity > 0 && share[i] < demand[i] {
				share[i]++
				capacity--
				gave = true
			}
		}
		if !gave {
			break
		}
	}
	return share
}

// trim lowers alloc to at most free jobs in total, taking one job per
// merchant per round so the cut is spread evenly.
func trim(loads []Load, alloc map[string]int, free int) map[string]int {
	total := 0
	for _, n := range alloc {
		total += n
	}
	if total <= free {
		return alloc
	}
	out := map[string]int{}
	for left := free; left > 0; {
		gave := false
		for _, l := range loads {
			if left > 0 && out[l.MerchantID] < alloc[l.MerchantID] {
				out[l.MerchantID]++
				left--
				gave = true
			}
		}
		if !gave {
			break
		}
	}
	return out
}
