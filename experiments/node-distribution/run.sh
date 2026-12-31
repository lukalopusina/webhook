#!/bin/sh
# RQ4 on Kubernetes: does spreading the same workers over more nodes change
# delivery throughput? The backlog drain of the scaling experiment
# (scaling/drain.sh) with a fixed number of workers, limited to the nodes in
# each NODE_SETS entry (bench/node label values joined by "+"; the chart's
# WORKER_NODES). The workers spread evenly over the allowed nodes; the
# placement of every run is in placement.csv.
#
# Settings (environment):
#   NODE_SETS="1 1+2 1+2+3"  N_WORKERS=8  REPS=3
#   CONCURRENCY=16  CONNS=8  WORKER_CPUS=0.5  LATENCY_MS=200
#   BACKLOG_RATE=200 (flows/s, 2 jobs each)  BACKLOG_DURATION=1m
. "$(dirname "$0")/../lib.sh"

NODE_SETS=${NODE_SETS:-1 1+2 1+2+3}
N_WORKERS=${N_WORKERS:-8}
REPS=${REPS:-3}
CONCURRENCY=${CONCURRENCY:-16}
CONNS=${CONNS:-8}
WORKER_CPUS=${WORKER_CPUS:-0.5}
LATENCY_MS=${LATENCY_MS:-200}
BACKLOG_RATE=${BACKLOG_RATE:-200}
BACKLOG_DURATION=${BACKLOG_DURATION:-1m}

is_k8s || { log "node-distribution needs EXP_TARGET=k8s (or k3d)"; exit 1; }
require_mode durable-jobs
run_dir node-distribution "NODE_SETS N_WORKERS REPS CONCURRENCY CONNS WORKER_CPUS LATENCY_MS BACKLOG_RATE BACKLOG_DURATION"
. "$(dirname "$0")/../scaling/drain.sh"

out=$RUN_DIR/results.csv
echo "nodes,$DRAIN_COLUMNS" >"$out"
for set in $NODE_SETS; do
  for rep in $(seq 1 "$REPS"); do
    measure "$set" "$N_WORKERS" "$CONCURRENCY" "$CONNS" "$rep" WORKER_NODES="$(echo "$set" | tr '+' ',')"
  done
done

summarize "$out" nodes,workers,concurrency,conns_per_worker,conns_total >"$RUN_DIR/summary.csv"
show_summary "$out" nodes,workers,concurrency,conns_per_worker,conns_total
