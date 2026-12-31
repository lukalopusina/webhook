#!/bin/sh
# End-to-end capacity of the running stage: a step ramp of the offered rate
# through the whole pipeline (API -> outbox -> relay -> NATS -> dispatcher ->
# jobs -> workers -> receivers), with healthy receivers.
#
# Each step runs RATE flows/s for STEP_DURATION while the backlog of every
# queue is sampled every SAMPLE_EVERY seconds (timeline.csv): unpublished
# outbox rows, JetStream messages not yet acknowledged, due jobs, retrying
# jobs, and leased jobs. A step is sustainable when the queues stay short
# (at most 2 s of arrivals at the end) or grow slowly (backlog_slope, items/s
# from a least-squares fit, under 2 % of the arrival rate), k6 drops under
# 1 % of iterations, and the pipeline is quiet again within DRAIN_TIMEOUT
# after the step. The ramp
# stops after the first unsustainable step (CONTINUE=1 runs all steps). The
# ramp is repeated REPS times; between ramps the pipeline drains first.
# latency.csv has the delivery latency of every step (event to accepted
# webhook, over completed deliveries), and the claim p95, waiting database
# sessions and k6 CPU that show which component is near its limit.
# Rates are flows/s; every flow is 2 events and 2 deliveries per subscribed
# endpoint (one per seeded merchant).
#
# Settings (environment):
#   RATES="25 50 100 200 300 400 800"  STEP_DURATION=2m  SAMPLE_EVERY=5
#   DRAIN_TIMEOUT=300  WORKERS=(stage default: 1)  WORKER_CONCURRENCY=32  MAX_VUS=3000  CONTINUE=0
#   REPS=3
. "$(dirname "$0")/../lib.sh"

RATES=${RATES:-25 50 100 200 300 400 800}
STEP_DURATION=${STEP_DURATION:-2m}
SAMPLE_EVERY=${SAMPLE_EVERY:-5}
DRAIN_TIMEOUT=${DRAIN_TIMEOUT:-300}
WORKERS=${WORKERS:-1}
WORKER_CONCURRENCY=${WORKER_CONCURRENCY:-32}
MAX_VUS=${MAX_VUS:-3000}
CONTINUE=${CONTINUE:-0}
REPS=${REPS:-3}

run_dir capacity "RATES STEP_DURATION SAMPLE_EVERY DRAIN_TIMEOUT WORKERS WORKER_CONCURRENCY MAX_VUS CONTINUE REPS"
save_receivers
all_receivers '{"profile":"healthy"}'
if has_profile jobs; then
  workers "$WORKERS" WORKER_CONCURRENCY="$WORKER_CONCURRENCY"
  at_exit "workers 1"
fi

timeline=$RUN_DIR/timeline.csv
echo "rate,rep,t,outbox_unpublished,jetstream_pending,jobs_due,jobs_retrying,jobs_leased" >"$timeline"
out=$RUN_DIR/results.csv
echo "stage,rate,rep,$K6_COLUMNS,committed_per_s,recorded_per_s,delivered_per_s,backlog_end,backlog_slope_per_s,drain_s,sustainable,api_cpu,relay_cpu,dispatcher_cpu,workers_cpu,postgres_cpu,nats_cpu,simulator_cpu" >"$out"
lat=$RUN_DIR/latency.csv
echo "stage,workers,rate,rep,deliveries,completed,p50_ms,p95_ms,p99_ms,max_ms,claim_p95_ms,lock_sessions,lwlock_sessions,io_sessions,k6_cpu" >"$lat"

for rep in $(seq 1 "$REPS"); do
  if [ "$rep" -gt 1 ]; then
    log "waiting for the pipeline to drain before ramp $rep"
    wait_until 1800 pipeline_idle "$ramp_from" || log "  not quiet after 1800s; starting anyway"
  fi
  ramp_from=$(db_now)
  for rate in $RATES; do
    log "$STAGE: $rate flows/s for $STEP_DURATION (ramp $rep)"
    from=$(db_now)
    t0=$(date +%s)
    (while :; do echo "$rate,$rep,$(( $(date +%s) - t0 )),$(backlog)" >>"$timeline"; sleep "$SAMPLE_EVERY"; done) &
    sampler=$!
    LOAD_SUMMARY=$RUN_DIR/k6-$rate-$rep.json run_load baseline RATE="$rate" DURATION="$STEP_DURATION" MAX_VUS="$MAX_VUS" \
      PRE_VUS="$(( rate * 2 > 50 ? rate * 2 : 50 ))"
    to=$(db_now)
    t1=$(date +%s)
    kill "$sampler"; wait "$sampler" 2>/dev/null || true
    end=$(backlog)

    drain=""
    d0=$(date +%s)
    if wait_until "$DRAIN_TIMEOUT" pipeline_idle "$from"; then drain=$(( $(date +%s) - d0 )); fi

    set -- $(sql "SELECT round((SELECT COALESCE(sum(version), 0) FROM commerce.orders WHERE created_at BETWEEN '$from' AND '$to')
                          / extract(epoch FROM '$to'::timestamptz - '$from'::timestamptz), 1),
                         round((SELECT count(*) FROM webhooks.events WHERE recorded_at BETWEEN '$from' AND '$to')
                          / extract(epoch FROM '$to'::timestamptz - '$from'::timestamptz), 1),
                         round((SELECT count(*) FROM webhooks.deliveries WHERE status = 'succeeded' AND completed_at BETWEEN '$from' AND '$to')
                          / extract(epoch FROM '$to'::timestamptz - '$from'::timestamptz), 1)" | tr '|' ' ')
    committed=$1 recorded=$2 delivered=$3
    total_end=$(echo "$end" | awk -F, '{ print $1 + $2 + $3 + $4 + $5 }')
    slope=$(python3 - "$timeline" "$rate" "$rep" <<'EOF'
import csv, sys
pts = [(float(r["t"]), sum(float(r[k]) for k in r if k not in ("rate", "rep", "t")))
       for r in csv.DictReader(open(sys.argv[1])) if r["rate"] == sys.argv[2] and r["rep"] == sys.argv[3]]
n = len(pts)
if n < 2:
    print(0); sys.exit()
mt, mb = sum(t for t, _ in pts) / n, sum(b for _, b in pts) / n
var = sum((t - mt) ** 2 for t, _ in pts)
print(round(sum((t - mt) * (b - mb) for t, b in pts) / var, 2) if var else 0)
EOF
  )
    k6=$(k6_row "$RUN_DIR/k6-$rate-$rep.json")
    dropped=$(echo "$k6" | cut -d, -f3) iterations=$(echo "$k6" | cut -d, -f1)
    # Sustainable: no dropped iterations beyond 1 %, quiet again within the
    # drain timeout, and the queues either ended short (at most 2 s of
    # arrivals) or grew by less than 2 % of the arrival rate.
    sustainable=$(python3 -c "print(int('$drain' != '' and $dropped <= 0.01 * max($iterations, 1)
                                        and ($total_end <= 2 * $committed or $slope <= 0.02 * $committed)))")
    w="$((t1 - t0))s"
    cpus=""
    for s in commerce-api outbox-relay webhook-dispatcher delivery-worker postgres nats merchant-simulator; do
      cpus="$cpus,$(cpu_cores "$s" "$w" "$t1")"
    done
    latency=$(sql "SELECT count(*), count(*) FILTER (WHERE d.status = 'succeeded'),
                          round((1000 * percentile_cont(0.5) WITHIN GROUP (ORDER BY lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1),
                          round((1000 * percentile_cont(0.95) WITHIN GROUP (ORDER BY lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1),
                          round((1000 * percentile_cont(0.99) WITHIN GROUP (ORDER BY lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1),
                          round((1000 * max(lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1)
                   FROM webhooks.deliveries d JOIN webhooks.events e ON e.id = d.event_id,
                        LATERAL (SELECT extract(epoch FROM d.completed_at - e.occurred_at) AS lat) x
                   WHERE e.occurred_at BETWEEN '$from' AND '$to'" | tr '|' ',')
    claim=$(vm "histogram_quantile(0.95, sum by (le) (increase(webhook_worker_claim_duration_seconds_bucket[$w]))) * 1000" "$t1")
    # k6 runs as a one-off container, so it is found by its name.
    k6_cpu=$(vm "sum(rate(container_cpu_usage_nanoseconds_total{container_name=~\".*-k6-run-.*\"}[$w])) / 1e9" "$t1")
    waits=""
    for t in Lock LWLock IO; do
      n=$(vm "avg_over_time(postgresql_active_sessions{wait=\"$t\"}[$w])" "$t1")
      waits="$waits,${n:-0}"
    done
    echo "$STAGE,$WORKERS,$rate,$rep,$latency,$claim$waits,$k6_cpu" >>"$lat"
    echo "$STAGE,$rate,$rep,$k6,$committed,$recorded,$delivered,$total_end,$slope,$drain,$sustainable$cpus" >>"$out"
    log "  committed $committed/s, delivered $delivered/s, latency p50/p95/p99 $(echo "$latency" | cut -d, -f3-5 | tr ',' '/') ms, backlog slope $slope/s, drain ${drain:-timeout}s"
    if [ "$sustainable" = 0 ] && [ "$CONTINUE" != 1 ]; then
      log "  not sustainable; stopping the ramp (CONTINUE=1 runs all steps)"
      break
    fi
  done
done

summarize "$out" stage,rate >"$RUN_DIR/summary.csv"
summarize "$lat" stage,workers,rate >"$RUN_DIR/latency-summary.csv"
show_summary "$out" stage,rate
