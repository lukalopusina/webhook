#!/bin/sh
# RQ2: what the transactional inbox costs, and what its retention period
# means (stage 4; in stage 3 the same run shows the behaviour without it).
#
# Every run starts from an empty inbox table (deleted and VACUUM FULL), once
# for each retention in RETENTIONS, REPS times.
# 1. Table growth: the dispatcher runs with INBOX_RETENTION=<retention> while
#    RATE flows/s arrive for the retention plus EXTRA. Inbox rows and table
#    size are sampled every SAMPLE_EVERY seconds (timeline.csv). By Little's
#    law the steady row count is the message rate times the time a row
#    stays: the retention plus, on average, half the cleanup interval
#    (PURGE_INTERVAL, 1 minute), since expired rows wait for the next cleanup
#    round. The CSV compares the measured count with both rate x retention
#    and rate x (retention + interval / 2); comparing retentions tests the
#    proportionality directly. When the load ends, pgstattuple measures the
#    table: live rows, bytes per live row (tuple only, and with the table's
#    pages and indexes), dead rows and free space.
# 2. Late duplicates: LATE_N already delivered events are published again
#    (their outbox rows are marked unpublished, so the relay republishes
#    them with the same message ID) in two groups, both older than the
#    broker's 2-minute duplicate window:
#      recent  younger than the retention: the inbox still has their rows
#              (needs a retention of at least 4m, to be older than the window)
#      expired older than the retention: their rows have been purged
#    For each group: copies the inbox recognised, and deliveries sent again.
#
# Settings (environment):
#   RETENTIONS="4m 6m 8m"  REPS=3  RATE=20 (flows/s)  EXTRA=3m (load beyond the retention)
#   SAMPLE_EVERY=10  LATE_N=20  PURGE_INTERVAL=60
. "$(dirname "$0")/../lib.sh"

RETENTIONS=${RETENTIONS:-4m 6m 8m}
REPS=${REPS:-3}
RATE=${RATE:-20}
EXTRA=${EXTRA:-3m}
SAMPLE_EVERY=${SAMPLE_EVERY:-10}
LATE_N=${LATE_N:-20}
PURGE_INTERVAL=${PURGE_INTERVAL:-60}

has_profile outbox || { log "needs stage 3 or later (outbox)"; exit 1; }
seconds() { python3 -c "import re,sys; v=sys.argv[1]; m={'s':1,'m':60,'h':3600}; print(sum(int(n)*m[u] for n,u in re.findall(r'(\d+)([smh])', v)))" "$1"; }
extra_s=$(seconds "$EXTRA")
[ "$extra_s" -gt 150 ] || { log "EXTRA must be more than 2.5 minutes"; exit 1; }

run_dir inbox-cost "RETENTIONS REPS RATE EXTRA SAMPLE_EVERY LATE_N PURGE_INTERVAL"
save_receivers
all_receivers '{"profile":"healthy"}'
at_exit "service_up platform webhook-dispatcher"
sql "CREATE EXTENSION IF NOT EXISTS pgstattuple" >/dev/null

timeline=$RUN_DIR/timeline.csv
echo "retention_s,rep,t,inbox_rows,inbox_bytes" >"$timeline"
out=$RUN_DIR/results.csv
echo "stage,retention_s,rep,events_per_s,steady_rows,expected_rows,expected_rows_with_purge,rows_ratio,inbox_bytes_end,live_rows,tuple_bytes_per_row,total_bytes_per_row,dead_rows,free_bytes,group,republished,recognised,resent" >"$out"

for retention in $RETENTIONS; do
  ret_s=$(seconds "$retention") dur_s=$(( $(seconds "$retention") + extra_s ))
  for rep in $(seq 1 "$REPS"); do
    service_up platform webhook-dispatcher INBOX_RETENTION="$retention"
    sql "DELETE FROM webhooks.inbox" >/dev/null
    sql "VACUUM FULL webhooks.inbox" >/dev/null

    from=$(db_now)
    t0=$(date +%s)
    (while :; do
       echo "$ret_s,$rep,$(( $(date +%s) - t0 )),$(sql "SELECT count(*) || ',' || pg_total_relation_size('webhooks.inbox') FROM webhooks.inbox")" >>"$timeline"
       sleep "$SAMPLE_EVERY"
     done) &
    sampler=$!
    log "$STAGE: $RATE flows/s for ${dur_s}s, INBOX_RETENTION=$retention (rep $rep)"
    LOAD_SUMMARY=$RUN_DIR/k6-$ret_s-$rep.json run_load baseline RATE="$RATE" DURATION="${dur_s}s"
    to=$(db_now)
    set -- $(sql "SELECT s.tuple_count, round(s.tuple_len::numeric / greatest(s.tuple_count, 1), 1),
                         round(pg_total_relation_size('webhooks.inbox')::numeric / greatest(s.tuple_count, 1), 1),
                         s.dead_tuple_count, s.free_space
                  FROM pgstattuple('webhooks.inbox') s" | tr '|' ' ')
    tuples="$1,$2,$3,$4,$5"
    wait_until 300 pipeline_idle "$from" || true
    sleep 70 # one more purge round
    kill "$sampler"; wait "$sampler" 2>/dev/null || true

    events_per_s=$(sql "SELECT round(count(*) / extract(epoch FROM '$to'::timestamptz - '$from'::timestamptz), 2)
                        FROM webhooks.events WHERE recorded_at BETWEEN '$from' AND '$to'")
    # Steady state: samples from one retention period after the start until the load ended.
    steady=$(python3 - "$timeline" "$ret_s" "$dur_s" "$rep" <<'EOF'
import csv, sys
ret, dur, rep = float(sys.argv[2]), float(sys.argv[3]), sys.argv[4]
rows = [r for r in csv.DictReader(open(sys.argv[1]))
        if float(r["retention_s"]) == ret and r["rep"] == rep and ret + 60 <= float(r["t"]) <= dur]
print(round(sum(float(r["inbox_rows"]) for r in rows) / len(rows)) if rows else "")
EOF
)
    bytes=$(sql "SELECT pg_total_relation_size('webhooks.inbox')")
    expected=$(python3 -c "print(round($events_per_s * $ret_s))")
    expected_purge=$(python3 -c "print(round($events_per_s * ($ret_s + $PURGE_INTERVAL / 2)))")
    ratio=$(python3 -c "print(round(${steady:-0} / max($expected_purge, 1), 3))")

    # Late duplicates. Both groups are older than the broker's duplicate window.
    pick() { sql "SELECT string_agg(quote_literal(id), ',') FROM (SELECT e.id FROM webhooks.events e
                  JOIN webhooks.deliveries d ON d.event_id = e.id AND d.status = 'succeeded'
                  WHERE e.recorded_at BETWEEN '$from' AND '$to' AND $1 ORDER BY e.recorded_at LIMIT $LATE_N) x"; }
    expired=$(pick "e.recorded_at < now() - make_interval(secs => $ret_s + 90)")
    recent=$(pick "e.recorded_at BETWEEN now() - make_interval(secs => $ret_s - 60) AND now() - interval '150 seconds'")
    for group in recent expired; do
      ids=$(eval echo "\$$group")
      [ -n "$ids" ] || { log "no events for the $group group"; continue; }
      before=$(sql "SELECT COALESCE(sum(duplicates), 0) FROM webhooks.inbox WHERE message_id IN ($ids)")
      t=$(db_now)
      n=$(sql "WITH u AS (UPDATE commerce.outbox SET published_at = NULL WHERE event_id IN ($ids) RETURNING 1) SELECT count(*) FROM u")
      wait_until 120 pipeline_idle "$from" || true
      sleep 5
      recognised=$(( $(sql "SELECT COALESCE(sum(duplicates), 0) FROM webhooks.inbox WHERE message_id IN ($ids)") - before ))
      resent=$(sql "SELECT count(DISTINCT a.delivery_id) FROM webhooks.delivery_attempts a JOIN webhooks.deliveries d ON d.id = a.delivery_id
                    WHERE d.event_id IN ($ids) AND a.started_at >= '$t'")
      echo "$STAGE,$ret_s,$rep,$events_per_s,$steady,$expected,$expected_purge,$ratio,$bytes,$tuples,$group,$n,$recognised,$resent" >>"$out"
      log "  $group: republished $n, recognised by the inbox $recognised, sent again $resent"
    done
  done
done

summarize "$out" stage,retention_s,group >"$RUN_DIR/summary.csv"
show_summary "$out" stage,retention_s,group
