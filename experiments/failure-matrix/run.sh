#!/bin/sh
# RQ2/RQ3: what each failure does to the running stage, counted per ID.
#
# Every case runs RATE flows/s for DURATION against healthy receivers while
# one failure is injected repeatedly, then removes the failure, waits until
# the pipeline is quiet, and reconciles the run (tools/reconcile): committed
# changes without an event (lost), deliveries never accepted by the receiver,
# and duplicates by kind. Cases (CASES, default: those that apply to the stage):
#   none                         no failure, the reference row
#   <service>:<crash point>      the service exits (code 75) at that point with
#                                probability CRASH_PROBABILITY per pass and is
#                                restarted by Docker; services: api, relay,
#                                dispatcher, worker
#   nats-outage:<seconds>        NATS stopped for that long, once, mid-load;
#                                recovery_s is the time from its restart until
#                                the pipeline is quiet
#   worker-kill                  every KILL_EVERY s one worker is killed
#                                (SIGKILL) and started again 2 s later
#   worker-pause                 one worker frozen for PAUSE_S (longer than
#                                WORKER_LEASE), once, mid-load, then resumed
#                                (kill and pause: receivers answer in HOLD_MS,
#                                so the worker has requests in flight)
# Stage 5 runs WORKERS workers so another one can take over expired leases.
#
# Settings (environment):
#   CASES=(per stage)  REPS=3  RATE=20  DURATION=1m  DRAIN_TIMEOUT=600
#   CRASH_PROBABILITY=(per point, about one crash per 10 s at RATE=20)
#   WORKERS=2  WORKER_LEASE=10s  KILL_EVERY=15  PAUSE_S=25  HOLD_MS=500
. "$(dirname "$0")/../lib.sh"

mode=$(curl -sf "$API/v1/config" | python3 -c 'import json,sys; print(json.load(sys.stdin)["pipeline_mode"])')
case $mode in
  sync) default_cases="none api:after-db-commit api:after-record-before-send" ;;
  async-direct) default_cases="none api:after-db-commit nats-outage:30 dispatcher:after-record-before-send
                               dispatcher:after-delivery-before-ack" ;;
  outbox | outbox-inbox) default_cases="none api:after-db-commit nats-outage:30 relay:after-publish-before-mark
                                        dispatcher:after-record-before-send dispatcher:after-delivery-before-ack" ;;
  durable-jobs) default_cases="none api:after-db-commit nats-outage:30 relay:after-publish-before-mark
                               dispatcher:after-delivery-before-ack worker:after-send-before-record
                               worker-kill worker-pause" ;;
esac
CASES=${CASES:-$default_cases}
REPS=${REPS:-3}
RATE=${RATE:-20}
DURATION=${DURATION:-1m}
DRAIN_TIMEOUT=${DRAIN_TIMEOUT:-600}
CRASH_PROBABILITY=${CRASH_PROBABILITY:-}
WORKERS=${WORKERS:-2}
WORKER_LEASE=${WORKER_LEASE:-10s}
KILL_EVERY=${KILL_EVERY:-15}
PAUSE_S=${PAUSE_S:-25}
HOLD_MS=${HOLD_MS:-500}

run_dir failure-matrix "CASES REPS RATE DURATION DRAIN_TIMEOUT CRASH_PROBABILITY WORKERS WORKER_LEASE KILL_EVERY PAUSE_S HOLD_MS"
save_receivers

# Role, Compose service and variable prefix of the short service names.
target() {
  case $1 in
    api) echo "platform commerce-api API" ;;
    relay) echo "platform outbox-relay RELAY" ;;
    dispatcher) echo "platform webhook-dispatcher DISPATCHER" ;;
    worker) echo "platform delivery-worker WORKER" ;;
    *) log "unknown service $1"; exit 1 ;;
  esac
}
# Crashes per pass that give about one crash per 10 s at RATE=20 (40 events/s;
# the relay passes about 10 batches/s).
default_probability() {
  case $1 in
    after-publish-before-mark) echo 0.01 ;;
    *) echo 0.0025 ;;
  esac
}

jobs_mode() { [ "$mode" = durable-jobs ]; }
# Back to the stage's settings: no fault, default workers.
reset_platform() {
  for s in commerce-api webhook-dispatcher outbox-relay; do
    if has_service "$s"; then service_up platform "$s"; fi
  done
  if jobs_mode; then workers "$WORKERS" WORKER_LEASE="$WORKER_LEASE"; fi
}
has_service() {
  case $1 in
    webhook-dispatcher) has_profile async ;;
    outbox-relay) has_profile outbox ;;
    *) true ;;
  esac
}
restore_platform() {
  for s in commerce-api webhook-dispatcher outbox-relay; do
    if has_service "$s"; then service_up platform "$s"; fi
  done
  if jobs_mode; then workers 1; fi
}
at_exit restore_platform

out=$RUN_DIR/results.csv
echo "stage,case,rep,crashes,recovery_s,stale_results,$RECONCILE_COLUMNS" >"$out"
for case in $CASES; do
  for rep in $(seq 1 "$REPS"); do
    reset_platform
    log "$STAGE / $case (rep $rep): $RATE flows/s for $DURATION"
    crash_service="" recovery="" helper=""
    case $case in
      none) ;;
      *:after-*)
        set -- $(target "${case%%:*}")
        crash_role=$1 crash_service=$2 prefix=$3 point=${case#*:}
        p=${CRASH_PROBABILITY:-$(default_probability "$point")}
        settings="${prefix}_FAULT_CRASH_AT=$point ${prefix}_FAULT_CRASH_PROBABILITY=$p"
        if [ "$crash_service" = delivery-worker ]; then
          workers "$WORKERS" WORKER_LEASE="$WORKER_LEASE" $settings
        else
          service_up "$crash_role" "$crash_service" $settings
        fi
        ;;
    esac

    # A worker only holds jobs while requests are in flight; with fast
    # receivers it is idle most of the time when it is killed or frozen.
    case $case in
      worker-kill | worker-pause)
        all_receivers "{\"profile\":\"healthy\",\"latency_min_ms\":$HOLD_MS,\"latency_max_ms\":$HOLD_MS}" ;;
      *) all_receivers '{"profile":"healthy"}' ;;
    esac

    from=$(db_now)
    t0=$(date +%s)
    case $case in
      nats-outage:*)
        # recovery_s: from the restart of NATS until no event committed
        # before it is still unpublished or unacknowledged.
        outage=${case#*:}
        (sleep 15; quiet compose_on nats stop nats; sleep "$outage"; quiet compose_on nats start nats
         back=$(db_now); t=$(date +%s)
         until [ "$(sql "SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL AND created_at < '$back'")" = 0 ] &&
               [ "$(sql "SELECT count(*) FROM webhooks.deliveries d JOIN webhooks.events e ON e.id = d.event_id
                         WHERE e.occurred_at < '$back' AND e.occurred_at >= '$from' AND d.status IN ('pending', 'retrying')")" = 0 ]; do
           [ $(( $(date +%s) - t )) -lt "$DRAIN_TIMEOUT" ] || break
           sleep 1
         done
         echo $(( $(date +%s) - t )) >"$RUN_DIR/.recovery") &
        helper=$! ;;
      worker-kill)
        : >"$RUN_DIR/.kills"
        (sleep 5
         while :; do
           worker_kill >>"$RUN_DIR/.kills"
           sleep "$KILL_EVERY"
         done) &
        helper=$! ;;
      worker-pause)
        (sleep 15; worker_pause "$PAUSE_S") &
        helper=$! ;;
    esac

    run_load baseline RATE="$RATE" DURATION="$DURATION"
    if [ -n "$helper" ]; then
      case $case in worker-kill) kill "$helper" 2>/dev/null || true ;; esac
      wait "$helper" 2>/dev/null || true
    fi
    crashes=0
    [ -z "$crash_service" ] || crashes=$(restarts platform "$crash_service")
    [ "$case" != worker-kill ] || crashes=$(wc -l <"$RUN_DIR/.kills" | tr -d ' ')
    case $case in nats-outage:* | worker-pause) crashes=1 ;; esac
    sleep 6 # one metric export interval
    stale=$(vm "sum(increase(webhook_worker_stale_results_total[$(( $(date +%s) - t0 + 30 ))s]))" "$(date +%s)")

    # Remove the failure, so the pipeline can finish what it has.
    reset_platform
    wait_until "$DRAIN_TIMEOUT" pipeline_idle "$from" || log "  not quiet after ${DRAIN_TIMEOUT}s; reconciling anyway"
    if [ -f "$RUN_DIR/.recovery" ]; then recovery=$(cat "$RUN_DIR/.recovery"); fi
    rm -f "$RUN_DIR/.recovery" "$RUN_DIR/.kills"

    reconcile "$from" >"$RUN_DIR/reconcile-$(echo "$case" | tr ':' '_')-$rep.json"
    row="$STAGE,$case,$rep,$crashes,$recovery,${stale:-0},$(reconcile_row "$RUN_DIR/reconcile-$(echo "$case" | tr ':' '_')-$rep.json")"
    echo "$row" >>"$out"
    log "  crashes $crashes; missing events $(echo "$row" | cut -d, -f9); not delivered $(echo "$row" | cut -d, -f28)"
  done
done

summarize "$out" stage,case >"$RUN_DIR/summary.csv"
show_summary "$out" stage,case
