#!/bin/sh
# RQ2: what the transactional outbox costs without failures, healthy receivers.
#
# In stage 2 (async-direct) it measures the reference: the API publishes
# after the commit, no outbox. In stages 3+ it measures each relay
# configuration in CONFIGS: a polling interval, optionally with
# LISTEN/NOTIFY ("+notify"), which wakes the relay on every insert, and
# optionally its own batch size ("100ms@20"; default BATCH): a batch-size
# sweep needs a RATE at which one polling round fills a batch.
# Per run:
#   API              latency from the k6 summary (the extra insert is in it)
#   publication      published_at - created_at of the outbox rows, both
#                    taken by the database clock (clock_timestamp()): from
#                    the insert, the last statement before the business
#                    commit, to the relay's mark after the broker's ack
#   backlog          most unpublished rows seen (sampled every second)
#   database         commits per second (pg_stat_database) and CPU; relay CPU
# The relay's throughput limit is BATCH / round time; the capacity
# experiment measures where the whole pipeline saturates.
#
# Settings (environment):
#   CONFIGS="10ms 50ms 100ms 250ms 500ms 500ms+notify"  BATCH=100  REPS=3
#   RATE=50 (flows/s)  DURATION=2m
. "$(dirname "$0")/../lib.sh"

CONFIGS=${CONFIGS:-10ms 50ms 100ms 250ms 500ms 500ms+notify}
BATCH=${BATCH:-100}
REPS=${REPS:-3}
RATE=${RATE:-50}
DURATION=${DURATION:-2m}

has_profile async || { log "needs stage 2 or later (NATS)"; exit 1; }
has_profile outbox || CONFIGS=direct
run_dir outbox-cost "CONFIGS BATCH REPS RATE DURATION"
save_receivers
all_receivers '{"profile":"healthy"}'
restore_relay() {
  if has_profile outbox; then service_up platform outbox-relay; service_up platform commerce-api; fi
}
at_exit restore_relay

commits() { sql "SELECT xact_commit FROM pg_stat_database WHERE datname = 'webhooks'"; }

out=$RUN_DIR/results.csv
echo "stage,config,poll_interval,notify,batch,rep,$K6_COLUMNS,published,publish_p50_ms,publish_p95_ms,publish_p99_ms,publish_max_ms,max_unpublished,db_commits_per_s,postgres_cpu,relay_cpu,api_cpu" >"$out"
for config in $CONFIGS; do
  batch=$BATCH relay=$config
  case $config in *@*) batch=${config#*@} relay=${config%@*} ;; esac
  poll=${relay%+notify} notify=false
  [ "$relay" = "$poll" ] || notify=true
  if [ "$config" != direct ]; then
    service_up platform outbox-relay OUTBOX_POLL_INTERVAL="$poll" OUTBOX_BATCH_SIZE="$batch" OUTBOX_NOTIFY="$notify"
    service_up platform commerce-api OUTBOX_NOTIFY="$notify"
  fi
  for rep in $(seq 1 "$REPS"); do
    log "$STAGE / $config (rep $rep): $RATE flows/s for $DURATION"
    from=$(db_now)
    c0=$(commits) t0=$(date +%s)
    : >"$RUN_DIR/.unpublished"
    (while :; do sql "SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL" >>"$RUN_DIR/.unpublished"; sleep 1; done) &
    sampler=$!
    LOAD_SUMMARY=$RUN_DIR/k6-$config-$rep.json run_load baseline RATE="$RATE" DURATION="$DURATION"
    c1=$(commits) t1=$(date +%s)
    kill "$sampler"; wait "$sampler" 2>/dev/null || true
    to=$(db_now)
    wait_until 300 pipeline_idle "$from" || true

    pub=$(sql "SELECT count(*),
                      round(1000 * percentile_cont(0.5) WITHIN GROUP (ORDER BY d)::numeric, 2),
                      round(1000 * percentile_cont(0.95) WITHIN GROUP (ORDER BY d)::numeric, 2),
                      round(1000 * percentile_cont(0.99) WITHIN GROUP (ORDER BY d)::numeric, 2),
                      round(1000 * max(d)::numeric, 2)
               FROM (SELECT extract(epoch FROM published_at - created_at) AS d FROM commerce.outbox
                     WHERE created_at BETWEEN '$from' AND '$to' AND published_at IS NOT NULL) x" | tr '|' ',')
    maxq=$(sort -n "$RUN_DIR/.unpublished" | tail -1)
    w="$((t1 - t0))s"
    rate=$(python3 -c "print(round(($c1 - $c0) / max($t1 - $t0, 1), 1))")
    row="$STAGE,$config,$poll,$notify,$batch,$rep,$(k6_row "$RUN_DIR/k6-$config-$rep.json"),$pub,${maxq:-0},$rate,$(cpu_cores postgres "$w" "$t1"),$(cpu_cores outbox-relay "$w" "$t1"),$(cpu_cores commerce-api "$w" "$t1")"
    echo "$row" >>"$out"
    log "  API p50 $(echo "$row" | cut -d, -f11) ms; publication p50/p99 $(echo "$pub" | cut -d, -f2) / $(echo "$pub" | cut -d, -f4) ms"
  done
done
rm -f "$RUN_DIR/.unpublished"

summarize "$out" stage,config,poll_interval,notify,batch >"$RUN_DIR/summary.csv"
show_summary "$out" stage,config,poll_interval,notify,batch
