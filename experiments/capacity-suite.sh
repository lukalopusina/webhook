#!/bin/sh
# End-to-end capacity of stage 6 by number of delivery workers, on EC2 (make
# infra-up and infra-push first), through make infra-experiment NAME=capacity:
# a ramp per worker count in WORKER_COUNTS, each from empty data volumes, so
# no series runs on tables another one filled; then one long step (HOLD_FOR)
# at the highest rate that every ramp sustained, with the fewest workers that
# sustained it, to show that the rate holds. Rates are flows/s, two
# deliveries each. VARS (infra-deploy) changes the platform's settings.
set -eu

STAGE=${STAGE:-stage6-scaling}
WORKER_COUNTS=${WORKER_COUNTS:-2 4 8 16}
RATES=${RATES:-400 600 700 800 900 1000 1200}
HOLD_FOR=${HOLD_FOR:-10m}

log() { printf '%s  %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
fresh() {
  make -s infra-stack-down VOLUMES=1
  make -s infra-deploy STAGE="$STAGE" ${VARS:+VARS="$VARS"}
  make -s infra-seed
}

dirs="" failed=""
for n in $WORKER_COUNTS; do
  log "=== $n workers"
  fresh
  if env WORKERS="$n" RATES="$RATES" make -s infra-experiment NAME=capacity; then
    dirs="$dirs $(ls -d experiments/results/aws/capacity/* | tail -1)"
  else
    log "!!! $n workers failed"; failed="$failed $n"
  fi
done

[ -n "$dirs" ] || { log "no ramp finished"; exit 1; }
best=$(python3 - $dirs <<'EOF'
import csv, sys
best = (0, 0)
for d in sys.argv[1:]:
    workers = int(next(l.split("=")[1] for l in open(d + "/manifest/run.env") if l.startswith("setting.WORKERS=")))
    ok = {}
    for r in csv.DictReader(open(d + "/results.csv")):
        ok.setdefault(int(r["rate"]), []).append(r["sustainable"] == "1")
    rates = [k for k, v in ok.items() if all(v)]
    best = max(best, (max(rates, default=0), -workers))
print(best[0], -best[1])
EOF
)
rate=${best% *} n=${best#* }
if [ "$HOLD_FOR" != 0 ] && [ "$rate" -gt 0 ]; then
  log "=== $rate flows/s for $HOLD_FOR with $n workers"
  fresh
  env WORKERS="$n" RATES="$rate" STEP_DURATION="$HOLD_FOR" REPS=1 make -s infra-experiment NAME=capacity || failed="$failed hold"
fi
log "capacity suite finished; results in experiments/results/aws/capacity/"
[ -z "$failed" ] || { log "failed:$failed"; exit 1; }
