#!/bin/sh
# RQ5: how well each ISOLATION_MODE protects healthy merchants from a noisy
# neighbour that shares the delivery workers.
#
# Scenarios (the noisy merchant's receiver):
#   healthy  no noisy merchant: every merchant healthy at the same rate (reference)
#   slow     1-3 s responses: each of its jobs holds a slot for seconds
#   volume   healthy, but VOLUME_RATE flows/s, far above everyone else
#   outage   returns 503: its jobs fail fast and come back as retries
#   hang     accepts the connection and never answers: each of its jobs holds
#            a slot until WEBHOOK_TIMEOUT (10 s), then comes back as a retry
# Capacity is deliberately small (WORKERS x CONCURRENCY slots), so the noisy
# merchant alone can use all of it; that is the overload being isolated.
#
# For deliveries created during the load, per group (healthy, noisy), at the
# cut-off GRACE seconds after the load: deliveries; completed (succeeded) and
# their share; latency percentiles from business event to success over
# completed deliveries only; unfinished deliveries (open or terminally
# failed) and the age of the oldest open one. cdf.csv has the share of all
# deliveries completed within fixed latencies, so starvation shows as a
# curve that stays low rather than as a percentile of unfinished work.
# Open jobs are cancelled after each run so the next one starts empty.
# A mode with the suffix -poll (e.g. concurrency-poll) runs that mode with
# WORKER_WAKE_ON_FREE=false: the worker waits for the next poll instead of
# claiming again as soon as a slot frees. claims.csv has the claim-duration
# p95 from the histogram and from every claim the workers logged.
#
# Settings (environment):
#   MODES="none concurrency concurrency-poll fair"  SCENARIOS="healthy slow volume outage hang"  REPS=3
#   NOISY="Legacy Furniture"  WORKERS=1  CONCURRENCY=4  MAX_IN_FLIGHT=2 (concurrency mode)
#   (WORKERS > 1 shares the claim query between processes; claims.csv has
#   claim-duration p95, lock waits and, on Kubernetes, the workers' nodes)
#   RATE=6 (healthy flows/s in total)  SLOW_RATE=5  VOLUME_RATE=50  OUTAGE_RATE=5  HANG_RATE=5 (noisy flows/s)
#   DURATION=1m  GRACE=30
. "$(dirname "$0")/../lib.sh"

MODES=${MODES:-none concurrency concurrency-poll fair}
SCENARIOS=${SCENARIOS:-healthy slow volume outage hang}
REPS=${REPS:-3}
NOISY=${NOISY:-Legacy Furniture}
WORKERS=${WORKERS:-1}
CONCURRENCY=${CONCURRENCY:-4}
MAX_IN_FLIGHT=${MAX_IN_FLIGHT:-2}
RATE=${RATE:-6}
SLOW_RATE=${SLOW_RATE:-5}
VOLUME_RATE=${VOLUME_RATE:-50}
OUTAGE_RATE=${OUTAGE_RATE:-5}
HANG_RATE=${HANG_RATE:-5}
DURATION=${DURATION:-1m}
GRACE=${GRACE:-30}

require_mode durable-jobs
noisy_line=$(merchant_receivers | grep -F " $NOISY" | head -1)
[ -n "$noisy_line" ] || { log "no merchant named \"$NOISY\" with a simulator receiver; run make seed"; exit 1; }
noisy_id=$(echo "$noisy_line" | awk '{print $1}')
noisy_receiver=$(echo "$noisy_line" | awk '{print $2}')

run_dir tenant-isolation "MODES SCENARIOS REPS NOISY WORKERS CONCURRENCY MAX_IN_FLIGHT RATE SLOW_RATE VOLUME_RATE OUTAGE_RATE HANG_RATE DURATION GRACE"
save_receivers
at_exit "workers 1"

CDF_BOUNDS="0.1 0.2 0.5 1 2 3 5 10 15 20 30 45 60 90"
out=$RUN_DIR/results.csv
cdf=$RUN_DIR/cdf.csv
echo "scenario,mode,rep,group,deliveries,completed,completed_pct,unfinished,failed,oldest_open_s,p50_s,p95_s,p99_s,max_s,completed_per_s" >"$out"
echo "scenario,mode,rep,group,$(echo "$CDF_BOUNDS" | sed 's/\([^ ]*\)/le_\1s/g; s/ /,/g')" >"$cdf"
fair=$RUN_DIR/fairness.csv
echo "scenario,mode,rep,merchants,jain" >"$fair"
claims=$RUN_DIR/claims.csv
echo "scenario,mode,rep,workers,merchants,claim_p95_ms,claims,claim_p95_raw_ms,lock_wait_sessions,placement" >"$claims"
merchants=$(merchant_receivers | wc -l | tr -d ' ')
cdf_cols=$(for b in $CDF_BOUNDS; do printf ', round(100.0 * count(*) FILTER (WHERE ok AND lat <= %s) / count(*), 1)' "$b"; done)

for scenario in $SCENARIOS; do
  case $scenario in
    healthy) noisy_profile=healthy noisy_rate=0 ;;
    slow) noisy_profile=slow noisy_rate=$SLOW_RATE ;;
    volume) noisy_profile=healthy noisy_rate=$VOLUME_RATE ;;
    outage) noisy_profile=down noisy_rate=$OUTAGE_RATE ;;
    hang) noisy_profile=timeout noisy_rate=$HANG_RATE ;;
    *) log "unknown scenario $scenario"; exit 1 ;;
  esac
  for mode in $MODES; do
    isolation=${mode%-poll} wake=true
    [ "$isolation" = "$mode" ] || wake=false
    for rep in $(seq 1 "$REPS"); do
      all_receivers '{"profile":"healthy"}'
      receiver_set "$noisy_receiver" "{\"profile\":\"$noisy_profile\"}"
      log "$scenario / $mode (rep $rep): $WORKERS worker(s) x $CONCURRENCY slots, healthy $RATE flows/s, noisy $noisy_rate flows/s"
      workers "$WORKERS" WORKER_CONCURRENCY="$CONCURRENCY" ISOLATION_MODE="$isolation" MERCHANT_MAX_IN_FLIGHT="$MAX_IN_FLIGHT" \
        WORKER_WAKE_ON_FREE="$wake" WORKER_LOG_CLAIMS=true
      from=$(db_now)
      if [ "$scenario" = healthy ]; then
        run_load baseline RATE="$RATE" DURATION="$DURATION"
      else
        run_load noisy NOISY="$noisy_id" RATE="$RATE" NOISY_RATE="$noisy_rate" DURATION="$DURATION"
      fi
      to=$(db_now)
      where=$(placement delivery-worker)
      sleep "$GRACE"
      cutoff=$(db_now)
      t0=$(sql "SELECT extract(epoch FROM '$from'::timestamptz)::bigint")
      t1=$(date +%s)
      w="$(sql "SELECT ceil(extract(epoch FROM '$cutoff'::timestamptz - '$from'::timestamptz))::int")s"
      claim=$(vm "histogram_quantile(0.95, sum by (le) (increase(webhook_worker_claim_duration_seconds_bucket[$w]))) * 1000" "$t1")
      locks=$(vm "avg_over_time(postgresql_active_sessions{wait=\"Lock\"}[$w])" "$t1")
      sleep "$CLAIM_LOG_DELAY"
      raw=$(claim_stats "$t0" "$t1")
      echo "$scenario,$mode,$rep,$WORKERS,$merchants,$claim,$raw,${locks:-0},$where" >>"$claims"

      rows="FROM webhooks.deliveries d JOIN webhooks.events e ON e.id = d.event_id,
              LATERAL (SELECT CASE WHEN d.merchant_id = '$noisy_id' THEN 'noisy' ELSE 'healthy' END AS grp,
                              d.status = 'succeeded' AND d.completed_at <= '$cutoff' AS ok,
                              extract(epoch FROM d.completed_at - e.occurred_at) AS lat) x
            WHERE d.created_at BETWEEN '$from' AND '$to'"
      sql "SELECT '$scenario', '$mode', $rep, grp, count(*),
                  count(*) FILTER (WHERE ok),
                  round(100.0 * count(*) FILTER (WHERE ok) / count(*), 1),
                  count(*) FILTER (WHERE NOT ok),
                  count(*) FILTER (WHERE d.status = 'failed'),
                  COALESCE(round(max(extract(epoch FROM '$cutoff'::timestamptz - e.occurred_at))
                    FILTER (WHERE NOT ok AND d.status <> 'failed')::numeric, 1), 0),
                  round(percentile_cont(0.5) WITHIN GROUP (ORDER BY lat) FILTER (WHERE ok)::numeric, 3),
                  round(percentile_cont(0.95) WITHIN GROUP (ORDER BY lat) FILTER (WHERE ok)::numeric, 3),
                  round(percentile_cont(0.99) WITHIN GROUP (ORDER BY lat) FILTER (WHERE ok)::numeric, 3),
                  round(max(lat) FILTER (WHERE ok)::numeric, 3),
                  round((count(*) FILTER (WHERE ok) / extract(epoch FROM '$cutoff'::timestamptz - '$from'::timestamptz))::numeric, 1)
           $rows GROUP BY grp ORDER BY grp" | tr '|' ',' | tee -a "$out" >&2
      sql "SELECT '$scenario', '$mode', $rep, grp $cdf_cols $rows GROUP BY grp ORDER BY grp" | tr '|' ',' >>"$cdf"
      # Jain's index over merchants, x_i = the merchant's share of its deliveries completed.
      sql "SELECT '$scenario', '$mode', $rep, count(*), round((sum(x) ^ 2 / (count(*) * sum(x ^ 2)))::numeric, 3)
           FROM (SELECT count(*) FILTER (WHERE ok)::float8 / count(*) AS x $rows GROUP BY d.merchant_id) m
           HAVING sum(x ^ 2) > 0" | tr '|' ',' >>"$fair"

      # Cancel what is left, so the next run starts from an empty queue.
      workers 0
      sql "UPDATE webhooks.deliveries SET status = 'failed', completed_at = now(), next_attempt_at = NULL,
             lease_owner = NULL, last_error = 'cancelled by the tenant-isolation experiment'
           WHERE created_at >= '$from' AND status IN ('pending', 'retrying')" >/dev/null
    done
  done
done

summarize "$out" scenario,mode,group >"$RUN_DIR/summary.csv"
summarize "$cdf" scenario,mode,group >"$RUN_DIR/cdf-summary.csv"
summarize "$fair" scenario,mode >"$RUN_DIR/fairness-summary.csv"
summarize "$claims" scenario,mode,workers,merchants >"$RUN_DIR/claims-summary.csv"
show_summary "$out" scenario,mode,group
