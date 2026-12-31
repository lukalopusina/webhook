// Package fault provides test-only crash points. They make failure experiments
// deterministic, for example killing the API after the database commit but
// before the event reaches the broker. Nothing happens unless FAULT_CRASH_AT
// names a point.
package fault

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"

	"go.uber.org/zap"
)

const (
	// AfterDBCommit: the business change is committed, the event is not yet
	// handed to the pipeline. Shows event loss in sync and async-direct modes.
	AfterDBCommit = "after-db-commit"
	// AfterDeliveryBeforeAck: the dispatcher delivered the webhooks but did not
	// acknowledge the broker message. Shows redelivery and duplicate webhooks.
	AfterDeliveryBeforeAck = "after-delivery-before-ack"
	// AfterPublishBeforeMark: the outbox relay published a batch to the broker
	// but did not mark it as published. The batch is published again after a
	// restart; JetStream drops the copies within its duplicate window.
	AfterPublishBeforeMark = "after-publish-before-mark"
	// AfterRecordBeforeSend: the event and its pending deliveries are
	// committed, no webhook is sent yet. With the inbox, the redelivered
	// message is a duplicate that must still resume the pending deliveries.
	AfterRecordBeforeSend = "after-record-before-send"
	// AfterSendBeforeRecord: a delivery worker sent the webhook but did not
	// record the result. The lease expires, another worker claims the job,
	// and the receiver gets the webhook again.
	AfterSendBeforeRecord = "after-send-before-record"
)

var Points = []string{AfterDBCommit, AfterDeliveryBeforeAck, AfterPublishBeforeMark, AfterRecordBeforeSend, AfterSendBeforeRecord}

// exitCode is distinct from normal failures so crashes are easy to spot in
// `docker compose ps`.
const exitCode = 75

var (
	enabled     map[string]bool
	probability float64
	logger      = zap.NewNop()
)

// Configure parses a comma-separated list of points. It must be called once at
// startup, before any Crash call.
func Configure(spec string, p float64, log *zap.Logger) error {
	if p < 0 || p > 1 {
		return fmt.Errorf("FAULT_CRASH_PROBABILITY must be within [0, 1], got %v", p)
	}
	set := map[string]bool{}
	for _, name := range strings.Split(spec, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.Contains(Points, name) {
			return fmt.Errorf("FAULT_CRASH_AT: unknown point %q (valid: %v)", name, Points)
		}
		set[name] = true
	}
	enabled, probability, logger = set, p, log
	if len(set) > 0 {
		log.Warn("fault injection enabled", zap.String("points", spec), zap.Float64("probability", p))
	}
	return nil
}

// Crash terminates the process immediately, without cleanup, when point is
// enabled. Deferred functions do not run, as in a real crash.
func Crash(point string) {
	if !enabled[point] || rand.Float64() >= probability {
		return
	}
	logger.Error("fault injection: crashing", zap.String("point", point))
	_ = logger.Sync()
	os.Exit(exitCode)
}
