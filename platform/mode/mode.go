// Package mode names the pipeline stages of the thesis. Every service reads
// the stage from PIPELINE_MODE and uses it as the "mode" metric label, so one
// dashboard and one query set cover all stages.
package mode

import "slices"

const (
	Sync        = "sync"
	AsyncDirect = "async-direct"
	Outbox      = "outbox"
	OutboxInbox = "outbox-inbox"
	DurableJobs = "durable-jobs"
)

var All = []string{Sync, AsyncDirect, Outbox, OutboxInbox, DurableJobs}

func Valid(m string) bool { return slices.Contains(All, m) }

// UsesBroker reports whether events travel through NATS in mode m.
func UsesBroker(m string) bool { return m != Sync }

// UsesOutbox reports whether the API writes events to the transactional
// outbox (stage 3 and later) instead of handing them off itself.
func UsesOutbox(m string) bool { return m == Outbox || m == OutboxInbox || m == DurableJobs }

// UsesInbox reports whether the dispatcher deduplicates messages through the
// transactional inbox (stage 4 and later).
func UsesInbox(m string) bool { return m == OutboxInbox || m == DurableJobs }

// UsesJobs reports whether deliveries are durable jobs sent by the delivery
// workers (stage 5 and later).
func UsesJobs(m string) bool { return m == DurableJobs }

// APIPublishes reports whether the API itself publishes to NATS (stage 2).
func APIPublishes(m string) bool { return m == AsyncDirect }
