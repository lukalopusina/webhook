#!/bin/sh
# RQ2/RQ3 on Kubernetes: what pod and node failures do to the delivery
# workers, counted per ID as in failure-matrix. Every case runs RATE flows/s
# for DURATION against healthy receivers that answer in HOLD_MS (so workers
# have requests in flight), injects one failure 15 s into the load, then
# waits until the pipeline is quiet and reconciles the run. Cases:
#   none             no failure, the reference row
#   pod-delete       one worker pod deleted (SIGTERM, 35 s grace period)
#   pod-force        one worker pod deleted with --grace-period=0 --force
#   rollout-restart  kubectl rollout restart of the workers
#   drain            kubectl drain of node DRAIN_NODE (workers and any other
#                    platform pod there move), uncordoned after the load
#   node-stop        node DRAIN_NODE powered off (EC2 force stop; k3d: docker
#                    stop), started again after the load
# Columns besides reconcile: restarts (container restarts by the kubelet),
# detected_s (from the failure until fewer than WORKERS workers are ready on
# Ready nodes), replicas_back_s (until WORKERS are ready again)
# and recovery_s (from the failure until every delivery created before it is
# finished; jobs of a worker that died hold their lease until WORKER_LEASE).
# After drain and node-stop the platform is restarted so the next run starts
# from the usual placement.
#
# Settings (environment):
#   CASES="none pod-delete pod-force rollout-restart drain node-stop"  REPS=3
#   RATE=20  DURATION=1m  WORKERS=6  WORKER_LEASE=10s  HOLD_MS=500
#   DRAIN_NODE=3 (bench/node label value)  DRAIN_TIMEOUT=600
. "$(dirname "$0")/../lib.sh"

CASES=${CASES:-none pod-delete pod-force rollout-restart drain node-stop}
REPS=${REPS:-3}
RATE=${RATE:-20}
DURATION=${DURATION:-1m}
WORKERS=${WORKERS:-6}
WORKER_LEASE=${WORKER_LEASE:-10s}
HOLD_MS=${HOLD_MS:-500}
DRAIN_NODE=${DRAIN_NODE:-3}
DRAIN_TIMEOUT=${DRAIN_TIMEOUT:-600}

is_k8s || { log "k8s-failures needs EXP_TARGET=k8s (or k3d)"; exit 1; }
require_mode durable-jobs
run_dir k8s-failures "CASES REPS RATE DURATION WORKERS WORKER_LEASE HOLD_MS DRAIN_NODE DRAIN_TIMEOUT"
save_receivers
at_exit "workers 1"

node=$(kube get nodes -l "bench/node=$DRAIN_NODE" -o name | sed 's#^node/##')
[ -n "$node" ] || { log "no node labelled bench/node=$DRAIN_NODE"; exit 1; }

# ready_workers: worker pods that are ready on a node that is Ready (a
# stopped node's pods look ready until the node is marked NotReady).
ready_workers() {
  python3 - "$(kube get nodes -o json)" "$(pods_json delivery-worker)" <<'EOF2'
import json, sys
nodes, pods = json.loads(sys.argv[1])["items"], json.loads(sys.argv[2])["items"]
ready = {n["metadata"]["name"] for n in nodes
         if any(c["type"] == "Ready" and c["status"] == "True" for c in n["status"]["conditions"])}
print(sum(1 for p in pods if not p["metadata"].get("deletionTimestamp") and p["spec"].get("nodeName") in ready
          and p["status"].get("phase") == "Running"
          and all(c.get("ready") for c in p["status"].get("containerStatuses", [{}]))))
EOF2
}

# Back to WORKERS workers on all nodes, spread as after a fresh rollout.
reset_platform() {
  for d in commerce-api webhook-dispatcher outbox-relay delivery-worker; do quiet kube rollout restart "deploy/$d"; done
  for d in commerce-api webhook-dispatcher outbox-relay delivery-worker; do quiet kube rollout status "deploy/$d" --timeout=600s; done
  wait_pods delivery-worker
}

# inject <case>: the failure, run in the background 15 s into the load.
inject() {
  case $1 in
    pod-delete) quiet kube delete pod "$(containers_of platform delivery-worker | head -1)" --wait=false ;;
    pod-force) quiet kube delete pod "$(containers_of platform delivery-worker | head -1)" --grace-period=0 --force ;;
    rollout-restart) quiet kube rollout restart deploy/delivery-worker ;;
    drain) quiet kube drain "$node" --ignore-daemonsets --delete-emptydir-data --timeout=300s ;;
    node-stop) stop_node "$node" ;;
  esac
}

all_receivers "{\"profile\":\"healthy\",\"latency_min_ms\":$HOLD_MS,\"latency_max_ms\":$HOLD_MS}"
out=$RUN_DIR/results.csv
echo "case,rep,restarts,detected_s,replicas_back_s,recovery_s,placement_before,placement_after,$RECONCILE_COLUMNS" >"$out"
for case in $CASES; do
  for rep in $(seq 1 "$REPS"); do
    workers "$WORKERS" WORKER_LEASE="$WORKER_LEASE"
    before=$(placement delivery-worker)
    restarts0=$(restarts platform delivery-worker)
    log "$case (rep $rep): $WORKERS workers ($before), $RATE flows/s for $DURATION"

    from=$(db_now)
    rm -f "$RUN_DIR/.failed_at" "$RUN_DIR/.detected" "$RUN_DIR/.back"
    if [ "$case" != none ]; then
      (sleep 15
       db_now >"$RUN_DIR/.failed_at"; t=$(date +%s)
       inject "$case"
       # The failure first takes workers away (a stopped node only once it is
       # marked NotReady), then the replicas come back.
       until [ "$(ready_workers)" -lt "$WORKERS" ]; do
         [ $(( $(date +%s) - t )) -lt 120 ] || break
         sleep 1
       done
       echo $(( $(date +%s) - t )) >"$RUN_DIR/.detected"
       until [ "$(ready_workers)" -ge "$WORKERS" ]; do
         [ $(( $(date +%s) - t )) -lt "$DRAIN_TIMEOUT" ] || break
         sleep 1
       done
       echo $(( $(date +%s) - t )) >"$RUN_DIR/.back") &
      helper=$!
    fi
    run_load baseline RATE="$RATE" DURATION="$DURATION"
    [ "$case" = none ] || wait "$helper" 2>/dev/null || true
    after=$(placement delivery-worker)

    case $case in
      drain) quiet kube uncordon "$node" ;;
      node-stop)
        start_node "$node"
        until kube get node "$node" -o json | python3 -c '
import json, sys
n = json.load(sys.stdin)
sys.exit(0 if any(c["type"] == "Ready" and c["status"] == "True" for c in n["status"]["conditions"]) else 1)'; do sleep 2; done ;;
    esac
    wait_until "$DRAIN_TIMEOUT" pipeline_idle "$from" || log "  not quiet after ${DRAIN_TIMEOUT}s; reconciling anyway"

    recovery="" back="" detected=""
    if [ -f "$RUN_DIR/.failed_at" ]; then
      failed_at=$(cat "$RUN_DIR/.failed_at")
      recovery=$(sql "SELECT COALESCE(round(extract(epoch FROM max(completed_at) - '$failed_at'::timestamptz)::numeric, 1), 0)
                      FROM webhooks.deliveries WHERE created_at BETWEEN '$from' AND '$failed_at'")
      back=$(cat "$RUN_DIR/.back" 2>/dev/null || echo "")
      detected=$(cat "$RUN_DIR/.detected" 2>/dev/null || echo "")
    fi
    crashes=$(( $(restarts platform delivery-worker) - restarts0 ))
    [ "$crashes" -ge 0 ] || crashes=0

    f="$RUN_DIR/reconcile-$case-$rep.json"
    reconcile "$from" >"$f"
    echo "$case,$rep,$crashes,$detected,$back,$recovery,$before,$after,$(reconcile_row "$f")" >>"$out"
    log "  workers back after ${back:--}s, recovery ${recovery:--}s; not delivered $(json_get "$f" not_delivered)"

    case $case in drain | node-stop) reset_platform ;; esac
  done
done

summarize "$out" case >"$RUN_DIR/summary.csv"
show_summary "$out" case
