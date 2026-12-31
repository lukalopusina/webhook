#!/bin/sh
# Experiments A-D on the k3s variant (make infra-k8s-up first; the compose
# platform host stopped), stage 6, through make infra-k8s-experiment:
#   A  scaling            replica scaling, series A, B and E; then series A
#                         with 8-30 workers on a five times larger backlog
#                         (30 x 0.5 CPU is what the nodes have left)
#   B  node-distribution  the same workers on 1, 2 or 3 nodes
#   C  k8s-failures       pod and node failures
#   D  tenant-isolation   WORKERS in D_WORKERS, merchants in D_MERCHANTS
#                         (seeded with SEED_MERCHANTS, in increasing order)
# FRESH=1 starts from empty data volumes. Settings of the runners (REPS, ...)
# are passed through the environment; PARTS picks a subset.
set -eu

STAGE=${STAGE:-stage6-scaling}
FRESH=${FRESH:-1}
PARTS=${PARTS:-A B C D}
D_WORKERS=${D_WORKERS:-1 3 6}
D_MERCHANTS=${D_MERCHANTS:-4 16}
D_MODES=${D_MODES:-concurrency fair}
D_SCENARIOS=${D_SCENARIOS:-slow volume}

log() { printf '%s  %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
run() {
  log "--- $*"
  "$@" || { log "!!! failed: $*"; failed="${failed:-} $1"; }
}

[ "$FRESH" != 1 ] || make -s infra-stack-down VOLUMES=1
make -s infra-k8s-deploy STAGE="$STAGE"
make -s infra-seed

for part in $PARTS; do
  case $part in
    A) run make -s infra-k8s-experiment NAME=scaling
       run env SERIES=A WORKERS="8 16 24 30" BACKLOG_DURATION=5m make -s infra-k8s-experiment NAME=scaling ;;
    B) run make -s infra-k8s-experiment NAME=node-distribution ;;
    C) run make -s infra-k8s-experiment NAME=k8s-failures ;;
    D)
      for m in $D_MERCHANTS; do
        make -s infra-seed SEED_MERCHANTS="$m"
        for w in $D_WORKERS; do
          run env WORKERS="$w" MODES="$D_MODES" SCENARIOS="$D_SCENARIOS" make -s infra-k8s-experiment NAME=tenant-isolation
        done
      done ;;
    *) log "unknown part $part"; exit 1 ;;
  esac
done
log "k8s suite finished; results in experiments/results/k8s/"
[ -z "${failed:-}" ] || { log "failed:$failed"; exit 1; }
