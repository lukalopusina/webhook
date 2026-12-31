#!/bin/sh
# Runs the experiment suite stage by stage, locally or on AWS:
#   experiments/suite.sh                 local Compose stack (make up / make experiment)
#   EXP_TARGET=aws experiments/suite.sh  EC2 environment (make infra-deploy / make infra-experiment)
# Each stage starts from empty data volumes (FRESH=1), is seeded, and runs
# the experiments that apply to it. Settings of the runners (REPS, RATE, ...)
# are passed through the environment. SUITE overrides the plan below, as
# "stage:experiment,experiment ..." entries with the runners' defaults;
# ONLY="stage ..." runs the plan's entries for those stages only.
set -eu

EXP_TARGET=${EXP_TARGET:-local}
FRESH=${FRESH:-1}
SUITE=${SUITE:-}
ONLY=${ONLY:-}

log() { printf '%s  %s\n' "$(date +%H:%M:%S)" "$*" >&2; }

# stage <stage> [SEED_VAR=value ...]: deploys the stage from empty data volumes
# and seeds it with the given settings (SEED_MERCHANTS, SEED_ENDPOINTS).
stage() {
  current=$1; shift
  skip=0
  [ -z "$ONLY" ] || case " $ONLY " in *" $current "*) ;; *) skip=1; return 0 ;; esac
  log "=== $current${*:+ ($*)}"
  case $EXP_TARGET in
    local)
      [ "$FRESH" != 1 ] || make -s clean
      make -s up STAGE="$current"
      env "$@" make -s seed
      ;;
    aws)
      [ "$FRESH" != 1 ] || make -s infra-stack-down VOLUMES=1
      make -s infra-deploy STAGE="$current"
      make -s infra-seed "$@"
      ;;
  esac
}

# run <experiment> [VAR=value ...]: one experiment on the current stage.
run() {
  [ "$skip" = 0 ] || return 0
  name=$1; shift
  log "--- $current / $name${*:+ ($*)}"
  case $EXP_TARGET in
    local) env "$@" make -s experiment NAME="$name" STAGE="$current" ;;
    aws) env "$@" make -s infra-experiment NAME="$name" ;;
  esac || { log "!!! $current / $name failed"; failed="${failed:-} $current/$name"; }
}

# Failure-matrix runs last three minutes, so each crash case injects about
# three times as many crashes as in one minute.
plan() {
  stage stage1-sync
  run responsiveness
  run failure-matrix DURATION=3m
  run capacity

  stage stage2-async-direct
  run responsiveness
  run failure-matrix DURATION=3m
  run outbox-cost
  run capacity

  stage stage3-outbox
  run responsiveness
  run failure-matrix DURATION=3m
  run outbox-cost
  run outbox-cost "CONFIGS=100ms@10 100ms@20 100ms@40 100ms@80" RATE=200
  run inbox-cost RETENTIONS=5m REPS=1
  run capacity

  stage stage4-outbox-inbox
  run responsiveness
  run failure-matrix DURATION=3m
  run inbox-cost
  run capacity

  stage stage5-durable-jobs
  run responsiveness
  run failure-matrix DURATION=3m
  run retry-strategies
  run capacity

  # Fan-out: three endpoints per merchant, so every event has three deliveries.
  stage stage5-durable-jobs SEED_ENDPOINTS=3
  run responsiveness "PROFILES=healthy mixed"
  run failure-matrix "CASES=none worker:after-send-before-record worker-kill" DURATION=3m
  run capacity

  stage stage6-scaling
  run scaling
  run scaling SERIES=A "WORKERS=8 16 24" BACKLOG_DURATION=5m
  run tenant-isolation
  run capacity
}

skip=0 current=""
if [ -n "$SUITE" ]; then
  for entry in $SUITE; do
    stage "${entry%%:*}"
    for name in $(echo "${entry#*:}" | tr ',' ' '); do run "$name"; done
  done
else
  plan
fi
log "suite finished; results in experiments/results/$EXP_TARGET/"
[ -z "${failed:-}" ] || { log "failed:$failed"; exit 1; }
