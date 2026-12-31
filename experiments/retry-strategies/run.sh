#!/bin/sh
# RQ3: retry strategies through a receiver failure (stage 5 or 6).
#
# All receivers are healthy, then fail for OUTAGE seconds starting
# OUTAGE_START seconds into the load, then recover. The failure is 503 (down)
# unless a series says otherwise. Series:
#   budget   the same parameters for every strategy (RETRY_BASE=1s,
#            RETRY_MAX=1m, 8 attempts): fixed retries for 7 s in total,
#            exponential for 123 s, exponential with full jitter for about
#            61.5 s on average. Answers "same settings, different strategy".
#   horizon  the same total waiting time over 8 attempts, about 123 s:
#            fixed RETRY_BASE=17.5s; exponential 1s/1m; full jitter 2s/2m
#            (mean of 2+4+...+64+120 halved). Answers "same retry window,
#            different spacing", so fixed is not penalised for retrying for
#            only 7 s.
#   faults   budget settings, every strategy, under each failure in FAULTS:
#            unstable (30 % of requests 500), rate-limited (429 above
#            RATE_LIMIT requests/s, Retry-After 1 s) and timeout (the request
#            hangs until WEBHOOK_TIMEOUT).
#   retry-after  exponential-jitter under rate-limited, for each
#            <honour>:<seconds> in RETRY_AFTER_CASES: Retry-After honoured
#            (on) or ignored (off), with that value (0: no header).
#   timeout  exponential-jitter under timeout, one run per WEBHOOK_TIMEOUT in
#            TIMEOUTS.
#   limited  budget settings, every strategy, under 503, with the per-endpoint
#            recovery limit ENDPOINT_RECOVERY_RATE=RECOVERY_RATE requests/s.
# For deliveries created during the load: success and exhaustion, attempts
# per delivery, time until the last delivery affected by the failure
# succeeded (after recovery), and the request rate to the receivers: the
# peak per second after recovery relative to the offered rate, in total and
# for the busiest endpoint. A per-second attempt timeline is written for each
# run (timeline-*.csv).
#
# Settings (environment):
#   SERIES="budget horizon faults retry-after timeout limited"
#   STRATEGIES="fixed exponential exponential-jitter"  REPS=3
#   RATE=10 (flows/s)  DURATION=3m  OUTAGE_START=30  OUTAGE=60  DRAIN_TIMEOUT=900
#   FAULTS="unstable rate-limited timeout"  RATE_LIMIT=2
#   RETRY_AFTER_CASES="on:1 off:1 on:10 off:10"  TIMEOUTS="2s 5s 10s"  RECOVERY_RATE=10
. "$(dirname "$0")/../lib.sh"

SERIES=${SERIES:-budget horizon faults retry-after timeout limited}
STRATEGIES=${STRATEGIES:-fixed exponential exponential-jitter}
REPS=${REPS:-3}
RATE=${RATE:-10}
DURATION=${DURATION:-3m}
OUTAGE_START=${OUTAGE_START:-30}
OUTAGE=${OUTAGE:-60}
DRAIN_TIMEOUT=${DRAIN_TIMEOUT:-900}
FAULTS=${FAULTS:-unstable rate-limited timeout}
RATE_LIMIT=${RATE_LIMIT:-2}
RETRY_AFTER_CASES=${RETRY_AFTER_CASES:-on:1 off:1 on:10 off:10}
TIMEOUTS=${TIMEOUTS:-2s 5s 10s}
RECOVERY_RATE=${RECOVERY_RATE:-10}

require_mode durable-jobs
run_dir retry-strategies "SERIES STRATEGIES REPS RATE DURATION OUTAGE_START OUTAGE DRAIN_TIMEOUT FAULTS RATE_LIMIT RETRY_AFTER_CASES TIMEOUTS RECOVERY_RATE"
save_receivers
at_exit "workers 1"

# retry_settings <series> <strategy>: RETRY_BASE and RETRY_MAX.
retry_settings() {
  case $1:$2 in
    budget:* | faults:* | limited:* | retry-after:* | timeout:*) echo "RETRY_BASE=1s RETRY_MAX=1m" ;;
    horizon:fixed) echo "RETRY_BASE=17.5s RETRY_MAX=1m" ;;
    horizon:exponential) echo "RETRY_BASE=1s RETRY_MAX=1m" ;;
    horizon:exponential-jitter) echo "RETRY_BASE=2s RETRY_MAX=2m" ;;
    *) log "unknown series/strategy $1/$2"; exit 1 ;;
  esac
}

# fault_json <fault> [retry-after seconds]: the receivers' profile during the failure.
fault_json() {
  case $1 in
    down | unstable | timeout) echo "{\"profile\":\"$1\"}" ;;
    rate-limited) echo "{\"profile\":\"rate-limited\",\"rate_limit_per_second\":$RATE_LIMIT,\"retry_after_seconds\":${2:-1}}" ;;
    *) log "unknown fault $1"; exit 1 ;;
  esac
}

# cases <series>: one line per configuration: strategy, variant, fault,
# retry-after seconds, and extra worker settings (comma-separated).
cases() {
  case $1 in
    budget | horizon) for st in $STRATEGIES; do echo "$st - down 1 -"; done ;;
    faults) for f in $FAULTS; do for st in $STRATEGIES; do echo "$st - $f 1 -"; done; done ;;
    retry-after)
      for c in $RETRY_AFTER_CASES; do
        honour=true; [ "${c%%:*}" = on ] || honour=false
        echo "exponential-jitter $c rate-limited ${c#*:} RETRY_HONOR_RETRY_AFTER=$honour"
      done ;;
    timeout) for t in $TIMEOUTS; do echo "exponential-jitter $t timeout 1 WEBHOOK_TIMEOUT=$t"; done ;;
    limited) for st in $STRATEGIES; do echo "$st $RECOVERY_RATE/s down 1 ENDPOINT_RECOVERY_RATE=$RECOVERY_RATE"; done ;;
    *) log "unknown series $1"; exit 1 ;;
  esac
}

out=$RUN_DIR/results.csv
echo "series,strategy,variant,fault,rep,retry_base,retry_max,deliveries,succeeded_pct,failed_pct,open,attempts_per_delivery,affected,affected_p50_s,affected_p95_s,recovered_after_s,offered_per_s,peak_after_recovery_per_s,peak_ratio,endpoint_offered_per_s,endpoint_peak_per_s,endpoint_peak_ratio" >"$out"
for series in $SERIES; do
  # The list is read from fd 3: the commands in the loop read stdin.
  cases "$series" >"$RUN_DIR/.cases"
  while read -r strategy variant fault retry_after extra <&3; do
    [ "$extra" != - ] || extra=""
    settings="RETRY_STRATEGY=$strategy $(retry_settings "$series" "$strategy") DELIVERY_MAX_ATTEMPTS=8 $(echo "$extra" | tr ',' ' ')"
    failing=$(fault_json "$fault" "$retry_after")
    for rep in $(seq 1 "$REPS"); do
      all_receivers '{"profile":"healthy"}'
      workers 1 $settings
      log "$series / $strategy / $variant / $fault (rep $rep): $settings"
      from=$(db_now)
      (sleep "$OUTAGE_START"; db_now >"$RUN_DIR/.outage-start"; all_receivers "$failing"
       sleep "$OUTAGE"; all_receivers '{"profile":"healthy"}'; db_now >"$RUN_DIR/.outage-end") &
      outage_pid=$!
      run_load baseline RATE="$RATE" DURATION="$DURATION"
      wait "$outage_pid"
      to=$(db_now)
      o0=$(cat "$RUN_DIR/.outage-start") o1=$(cat "$RUN_DIR/.outage-end")
      wait_until "$DRAIN_TIMEOUT" pipeline_idle "$from" || log "  not quiet after ${DRAIN_TIMEOUT}s"

      window="d.created_at BETWEEN '$from' AND '$to'"
      # Affected: deliveries with at least one failed attempt.
      stats=$(sql "WITH d AS (SELECT d.*, EXISTS (SELECT 1 FROM webhooks.delivery_attempts a WHERE a.delivery_id = d.id
                                                 AND (a.error IS NOT NULL OR a.status_code >= 300)) AS affected
                              FROM webhooks.deliveries d WHERE $window)
                   SELECT count(*),
                          round(100.0 * count(*) FILTER (WHERE status = 'succeeded') / greatest(count(*), 1), 2),
                          round(100.0 * count(*) FILTER (WHERE status = 'failed') / greatest(count(*), 1), 2),
                          count(*) FILTER (WHERE status IN ('pending', 'retrying')),
                          round(avg(attempt_count)::numeric, 2),
                          count(*) FILTER (WHERE affected),
                          round(percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM completed_at - created_at))
                                FILTER (WHERE affected AND status = 'succeeded')::numeric, 2),
                          round(percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM completed_at - created_at))
                                FILTER (WHERE affected AND status = 'succeeded')::numeric, 2),
                          round(extract(epoch FROM max(completed_at) FILTER (WHERE affected AND status = 'succeeded')
                                - '$o1'::timestamptz)::numeric, 2)
                   FROM d" | tr '|' ',')
      timeline=$RUN_DIR/timeline-$series-$strategy-$(echo "$variant" | tr ':/' '-_')-$fault-$rep.csv
      echo "second,attempts,failed" >"$timeline"
      sql "SELECT floor(extract(epoch FROM a.started_at - '$from'::timestamptz))::int AS s, count(*),
                  count(*) FILTER (WHERE a.error IS NOT NULL OR a.status_code >= 300)
           FROM webhooks.delivery_attempts a JOIN webhooks.deliveries d ON d.id = a.delivery_id
           WHERE $window GROUP BY s ORDER BY s" | tr '|' ',' >>"$timeline"
      offered=$(sql "SELECT round(count(*) / greatest(extract(epoch FROM '$o0'::timestamptz - '$from'::timestamptz), 1), 1)
                     FROM webhooks.deliveries d WHERE d.created_at BETWEEN '$from' AND '$o0'")
      peak=$(sql "SELECT COALESCE(max(n), 0) FROM (SELECT count(*) AS n FROM webhooks.delivery_attempts a
                    JOIN webhooks.deliveries d ON d.id = a.delivery_id
                    WHERE $window AND a.started_at >= '$o1' GROUP BY date_trunc('second', a.started_at)) x")
      ratio=$(python3 -c "print(round($peak / max($offered, 0.1), 2))")
      endpoints=$(sql "SELECT count(DISTINCT endpoint_id) FROM webhooks.deliveries d WHERE $window")
      ep_offered=$(python3 -c "print(round($offered / max($endpoints, 1), 2))")
      ep_peak=$(sql "SELECT COALESCE(max(n), 0) FROM (SELECT count(*) AS n FROM webhooks.delivery_attempts a
                       JOIN webhooks.deliveries d ON d.id = a.delivery_id
                       WHERE $window AND a.started_at >= '$o1' GROUP BY d.endpoint_id, date_trunc('second', a.started_at)) x")
      ep_ratio=$(python3 -c "print(round($ep_peak / max($ep_offered, 0.1), 2))")
      base=$(echo "$settings" | sed 's/.*RETRY_BASE=\([^ ]*\).*/\1/') max=$(echo "$settings" | sed 's/.*RETRY_MAX=\([^ ]*\).*/\1/')
      echo "$series,$strategy,$variant,$fault,$rep,$base,$max,$stats,$offered,$peak,$ratio,$ep_offered,$ep_peak,$ep_ratio" >>"$out"
      log "  $(echo "$stats" | cut -d, -f2)% succeeded, recovered $(echo "$stats" | cut -d, -f9) s after the outage, peak x$ratio"
      rm -f "$RUN_DIR/.outage-start" "$RUN_DIR/.outage-end"
    done
  done 3<"$RUN_DIR/.cases"
  rm -f "$RUN_DIR/.cases"
done

summarize "$out" series,strategy,variant,fault,retry_base,retry_max >"$RUN_DIR/summary.csv"
show_summary "$out" series,strategy,variant,fault,retry_base,retry_max
