# Backlog drain shared by scaling and node-distribution (sourced after
# lib.sh and run_dir): builds one backlog of delivery jobs with the workers
# stopped, then measure() resets it to "due" and times the workers emptying it.
# Uses LATENCY_MS, BACKLOG_RATE, BACKLOG_DURATION and WORKER_CPUS.
save_receivers
at_exit "workers 1"
all_receivers "{\"profile\":\"healthy\",\"latency_min_ms\":$LATENCY_MS,\"latency_max_ms\":$LATENCY_MS}"

log "building the backlog: workers stopped, $BACKLOG_RATE flows/s for $BACKLOG_DURATION"
workers 0
from=$(db_now)
run_load baseline RATE="$BACKLOG_RATE" DURATION="$BACKLOG_DURATION"
# Every committed event has its jobs once the outbox and JetStream are empty.
drained() { [ "$(sql "SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL")" = 0 ] && [ "$(nats_pending)" = 0 ]; }
wait_until 600 drained
to=$(db_now)
backlog="created_at BETWEEN '$from' AND '$to'"
jobs=$(sql "SELECT count(*) FROM webhooks.deliveries WHERE $backlog")
log "backlog: $jobs jobs"

open_jobs() { [ "$(sql "SELECT count(*) FROM webhooks.deliveries WHERE $backlog AND status IN ('pending', 'retrying')")" = 0 ]; }

# measure <key> <workers> <concurrency> <connections> <rep> [worker settings...]:
# one drain of the backlog; appends "<key>,<DRAIN_COLUMNS>" to $out and the
# workers' nodes to placement.csv. claim_p95_ms is from the histogram,
# claim_p95_raw_ms from every claim the workers logged.
DRAIN_COLUMNS=workers,concurrency,conns_per_worker,conns_total,rep,latency_ms,jobs,seconds,deliveries_per_s,ideal_per_s,attempt_p50_ms,claim_p95_ms,claims,claim_p95_raw_ms,postgres_cpu,workers_cpu,simulator_cpu,lock_wait_sessions
measure() {
  m_s=$1 m_n=$2 m_c=$3 m_conns=$4 m_rep=$5; shift 5
  sql "DELETE FROM webhooks.delivery_attempts WHERE delivery_id IN (SELECT id FROM webhooks.deliveries WHERE $backlog)" >/dev/null
  sql "UPDATE webhooks.deliveries SET status = 'pending', next_attempt_at = now(), lease_owner = NULL,
         completed_at = NULL, attempts_base = attempt_count, last_status_code = NULL, last_error = NULL
       WHERE $backlog" >/dev/null
  sql "VACUUM ANALYZE webhooks.deliveries" >/dev/null
  sql "VACUUM ANALYZE webhooks.delivery_attempts" >/dev/null

  log "$m_s: $m_n workers x $m_c slots, $m_conns DB connections each (rep $m_rep)"
  workers "$m_n" WORKER_CONCURRENCY="$m_c" WORKER_DB_MAX_CONNS="$m_conns" WORKER_CPUS="$WORKER_CPUS" TRACE_SAMPLER=always_off \
    WORKER_LOG_CLAIMS=true "$@"
  [ -f "$RUN_DIR/placement.csv" ] || echo "key,workers,concurrency,rep,placement" >"$RUN_DIR/placement.csv"
  echo "$m_s,$m_n,$m_c,$m_rep,$(placement delivery-worker)" >>"$RUN_DIR/placement.csv"
  wait_until 3600 open_jobs
  workers 0
  sleep "$CLAIM_LOG_DELAY" # one more metric export interval, and the claim logs

  set -- $(sql "SELECT extract(epoch FROM min(a.started_at))::bigint, extract(epoch FROM max(d.completed_at))::bigint,
                       round(extract(epoch FROM max(d.completed_at) - min(a.started_at))::numeric, 2)
                FROM webhooks.deliveries d JOIN webhooks.delivery_attempts a ON a.delivery_id = d.id
                WHERE d.$backlog" | tr '|' ' ')
  t0=$1 t1=$2 secs=$3
  w="$((t1 - t0 + 1))s"
  rate=$(python3 -c "print(round($jobs / max($secs, 0.01), 1))")
  ideal=$(python3 -c "print(round($m_n * $m_c * 1000 / $LATENCY_MS, 1))")
  p50=$(vm "histogram_quantile(0.5, sum by (le) (increase(webhook_delivery_attempt_duration_seconds_bucket{mode=\"durable-jobs\"}[$w]))) * 1000" "$t1")
  claim=$(vm "histogram_quantile(0.95, sum by (le) (increase(webhook_worker_claim_duration_seconds_bucket[$w]))) * 1000" "$t1")
  claims=$(claim_stats "$t0" "$((t1 + 1))")
  locks=$(vm "avg_over_time(postgresql_active_sessions{wait=\"Lock\"}[$w])" "$t1")
  echo "$m_s,$m_n,$m_c,$m_conns,$((m_n * m_conns)),$m_rep,$LATENCY_MS,$jobs,$secs,$rate,$ideal,$p50,$claim,$claims,$(cpu_cores postgres "$w" "$t1"),$(cpu_cores delivery-worker "$w" "$t1"),$(cpu_cores merchant-simulator "$w" "$t1"),${locks:-0}" >>"$out"
  log "  $rate deliveries/s (ideal $ideal) in ${secs}s"
}

