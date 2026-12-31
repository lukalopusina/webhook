#!/bin/sh
# RQ1: API latency and delivery outcome of the running stage when every
# endpoint behaves the same way, one endpoint profile at a time.
#
# Each run sets all seeded receivers to one profile (or keeps the seeded mix
# for "mixed"), drives RATE order flows per second for DURATION, waits until
# the pipeline is quiet, and records:
#   API        from the k6 summary: all requests of the order flows
#   delivery   from the database, for deliveries created during the load:
#              failed share, and end-to-end latency (event to the end of the
#              successful attempt) of succeeded deliveries
#   per ID     the reconciliation report (missing events, duplicates)
# Run it in every stage under the same settings to compare them.
#
# Settings (environment):
#   PROFILES="healthy slow unstable down timeout rate-limited mixed"  REPS=3
#   RATE=20 (flows/s, 2 events each)  DURATION=2m  MAX_VUS=1000  DRAIN_TIMEOUT=900
#   PRE_VUS=RATE x 25 (VUs started up front: a flow takes up to 2 x 10 s in
#   stage 1 with the timeout profile; starting VUs mid-run drops iterations)
. "$(dirname "$0")/../lib.sh"

PROFILES=${PROFILES:-healthy slow unstable down timeout rate-limited mixed}
REPS=${REPS:-3}
RATE=${RATE:-20}
DURATION=${DURATION:-2m}
MAX_VUS=${MAX_VUS:-1000}
PRE_VUS=${PRE_VUS:-$(( RATE * 25 < MAX_VUS ? RATE * 25 : MAX_VUS ))}
DRAIN_TIMEOUT=${DRAIN_TIMEOUT:-900}

run_dir responsiveness "PROFILES REPS RATE DURATION MAX_VUS PRE_VUS DRAIN_TIMEOUT"
save_receivers
out=$RUN_DIR/results.csv
echo "stage,profile,rep,$K6_COLUMNS,deliveries,failed_pct,e2e_p50_ms,e2e_p95_ms,e2e_p99_ms,attempts_per_delivery,$RECONCILE_COLUMNS,drained,drain_s" >"$out"

for profile in $PROFILES; do
  for rep in $(seq 1 "$REPS"); do
    if [ "$profile" = mixed ]; then restore_receivers; else all_receivers "{\"profile\":\"$profile\"}"; fi
    log "$STAGE / $profile (rep $rep): $RATE flows/s for $DURATION"
    from=$(db_now)
    LOAD_SUMMARY=$RUN_DIR/k6-$profile-$rep.json run_load baseline RATE="$RATE" DURATION="$DURATION" MAX_VUS="$MAX_VUS" PRE_VUS="$PRE_VUS"
    to=$(db_now)
    drain_from=$(date +%s) drained=1
    wait_until "$DRAIN_TIMEOUT" pipeline_idle "$from" || { drained=0; log "  not quiet after ${DRAIN_TIMEOUT}s; measuring anyway"; }
    drain_s=$(( $(date +%s) - drain_from ))

    delivery=$(sql "SELECT count(*), round(100.0 * count(*) FILTER (WHERE d.status = 'failed') / greatest(count(*), 1), 2),
                           round((1000 * percentile_cont(0.5) WITHIN GROUP (ORDER BY lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1),
                           round((1000 * percentile_cont(0.95) WITHIN GROUP (ORDER BY lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1),
                           round((1000 * percentile_cont(0.99) WITHIN GROUP (ORDER BY lat) FILTER (WHERE d.status = 'succeeded'))::numeric, 1),
                           round(avg(d.attempt_count)::numeric, 2)
                    FROM webhooks.deliveries d JOIN webhooks.events e ON e.id = d.event_id,
                         LATERAL (SELECT extract(epoch FROM d.completed_at - e.occurred_at) AS lat) x
                    WHERE e.occurred_at BETWEEN '$from' AND '$to'" | tr '|' ',')
    reconcile "$from" >"$RUN_DIR/reconcile-$profile-$rep.json"
    row="$STAGE,$profile,$rep,$(k6_row "$RUN_DIR/k6-$profile-$rep.json"),$delivery,$(reconcile_row "$RUN_DIR/reconcile-$profile-$rep.json"),$drained,$drain_s"
    echo "$row" >>"$out"
    log "  API p50/p95/p99 $(echo "$row" | cut -d, -f8-10) ms; failed $(echo "$row" | cut -d, -f13)%"
    # A run that did not drain would leave its backlog to the next one:
    # deliver it to healthy receivers, and cancel what is left of it.
    if [ "$drained" = 0 ]; then
      log "  flushing the backlog with healthy receivers"
      all_receivers '{"profile":"healthy"}'
      wait_until "$DRAIN_TIMEOUT" pipeline_idle "$from" || log "  still not quiet; cancelling open jobs"
      ! has_profile jobs || sql "UPDATE webhooks.deliveries SET status = 'failed', completed_at = now(), next_attempt_at = NULL,
             lease_owner = NULL, last_error = 'cancelled by the responsiveness experiment'
           WHERE created_at >= '$from' AND status IN ('pending', 'retrying')" >/dev/null
    fi
  done
done

summarize "$out" stage,profile >"$RUN_DIR/summary.csv"
show_summary "$out" stage,profile
