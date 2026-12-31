#!/bin/sh
# RQ4: delivery throughput as delivery workers are added.
#
# Method (backlog drain): with the workers stopped, the normal pipeline (k6 ->
# API -> outbox -> relay -> dispatcher) builds a backlog of delivery jobs
# once. Each run resets that same backlog to "due", starts the workers, and
# measures how fast they empty it, so every run drains an identical workload
# and the API, relay, and dispatcher cannot limit the result.
#
# Receiver latency is fixed, so the ideal throughput is
# workers x CONCURRENCY / LATENCY. Where the measured curve leaves that line,
# another component (PostgreSQL, host CPU, the simulator) has become the
# limit; the CSV has their CPU use. Series keep one variable at a time:
#   A  workers vary, each with CONNS database connections (total grows)
#   B  workers vary, sharing POOL_BUDGET connections (POOL_BUDGET / n each,
#      at least 2, at most CONCURRENCY): adding workers does not add connections
#   E  WORKERS_E workers, CONCURRENCIES goroutines each, CONNS connections:
#      more goroutines in one process instead of more processes
#
# Settings (environment):
#   SERIES="A B E"  WORKERS="1 2 4 8 16 24"  REPS=3
#   CONCURRENCY=16 (A, B)  CONNS=8 (A, E)  POOL_BUDGET=64 (B)
#   WORKERS_E=4  CONCURRENCIES="4 8 16 32 64" (E)
#   WORKER_CPUS=0.5  LATENCY_MS=200
#   BACKLOG_RATE=200 (flows/s, 2 jobs each)  BACKLOG_DURATION=1m
. "$(dirname "$0")/../lib.sh"

SERIES=${SERIES:-A B E}
WORKERS=${WORKERS:-1 2 4 8 16 24}
REPS=${REPS:-3}
CONCURRENCY=${CONCURRENCY:-16}
CONNS=${CONNS:-8}
POOL_BUDGET=${POOL_BUDGET:-64}
WORKERS_E=${WORKERS_E:-4}
CONCURRENCIES=${CONCURRENCIES:-4 8 16 32 64}
WORKER_CPUS=${WORKER_CPUS:-0.5}
LATENCY_MS=${LATENCY_MS:-200}
BACKLOG_RATE=${BACKLOG_RATE:-200}
BACKLOG_DURATION=${BACKLOG_DURATION:-1m}

require_mode durable-jobs
run_dir scaling "SERIES WORKERS REPS CONCURRENCY CONNS POOL_BUDGET WORKERS_E CONCURRENCIES WORKER_CPUS LATENCY_MS BACKLOG_RATE BACKLOG_DURATION"
. "$(dirname "$0")/drain.sh"

out=$RUN_DIR/results.csv
echo "series,$DRAIN_COLUMNS" >"$out"
for series in $SERIES; do
  case $series in
    A | B)
      for n in $WORKERS; do
        if [ "$series" = A ]; then conns=$CONNS; else
          conns=$((POOL_BUDGET / n)); [ "$conns" -lt 2 ] && conns=2; [ "$conns" -gt "$CONCURRENCY" ] && conns=$CONCURRENCY
        fi
        for rep in $(seq 1 "$REPS"); do measure "$series" "$n" "$CONCURRENCY" "$conns" "$rep"; done
      done ;;
    E)
      for c in $CONCURRENCIES; do
        for rep in $(seq 1 "$REPS"); do measure E "$WORKERS_E" "$c" "$CONNS" "$rep"; done
      done ;;
    *) log "unknown series $series"; exit 1 ;;
  esac
done

summarize "$out" series,workers,concurrency,conns_per_worker,conns_total >"$RUN_DIR/summary.csv"
show_summary "$out" series,workers,concurrency,conns_per_worker,conns_total
