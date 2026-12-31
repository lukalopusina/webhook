# Shared helpers for experiment runners, sourced by experiments/<name>/run.sh
# from the repository root against the running stage.
#
# EXP_TARGET says where the platform runs; runners only use the functions
# below, so the same runner works on all of them:
#   local  the Compose stack on this machine (make up STAGE=..., make experiment)
#   aws    the EC2 environment (make infra-deploy STAGE=..., make infra-experiment),
#          reached over SSH with infra/.secrets/id_ed25519
#   k8s    the same shared EC2 hosts with the platform on k3s
#          (make infra-k8s-deploy STAGE=..., make infra-k8s-experiment)
#   k3d    the chart on a local k3d cluster (smoke tests of the k8s helpers)
set -eu

EXP_TARGET=${EXP_TARGET:-local}
RUN_LOG=${TMPDIR:-/tmp}/experiment-$$.log

log() { printf '%s  %s\n' "$(date +%H:%M:%S)" "$*" >&2; }

# at_exit <command>: runs at exit, newest first. Runners use it instead of trap.
EXIT_HOOKS=""
at_exit() { EXIT_HOOKS="$1
$EXIT_HOOKS"; }
run_exit_hooks() {
  status=$?
  trap - EXIT
  set +e
  eval "$EXIT_HOOKS"
  exit "$status"
}
trap run_exit_hooks EXIT
trap 'exit 130' INT TERM

# quiet <command...>: output goes to the run log; a failure names it.
quiet() { "$@" >>"$RUN_LOG" 2>&1 || { log "failed: $* (output in $RUN_LOG)"; return 1; }; }

case $EXP_TARGET in
local)
  export HOST_UID HOST_GID
  HOST_UID=$(id -u) HOST_GID=$(id -g)
  STAGE=${STAGE:-$(cat .stage 2>/dev/null || echo stage1-sync)}
  SIM=http://localhost:${SIMULATOR_PORT:-18090}
  API=http://localhost:${API_PORT:-18080}
  VM=http://localhost:${VICTORIAMETRICS_PORT:-18428}
  VLOGS=http://localhost:${VICTORIALOGS_PORT:-19428}
  NATS_MON=http://localhost:${NATS_MONITOR_PORT:-18222}
  LOCAL_COMPOSE="docker compose -f deploy/compose/compose.yml -f deploy/compose/compose.obs.yml --env-file deploy/stages/$STAGE.env"
  for p in $(sed -n 's/^COMPOSE_PROFILES=//p' "deploy/stages/$STAGE.env" | tr ',' ' ') obs ui load tools; do
    LOCAL_COMPOSE="$LOCAL_COMPOSE --profile $p"
  done
  mkdir -p load/results

  # compose_with <role> "<VAR=value ...>" <compose args...>; one host, so role is ignored.
  compose_with() { __lib_env=$2; shift 2; env $__lib_env $LOCAL_COMPOSE "$@"; }
  docker_on() { shift; docker "$@"; }
  pg_exec() { docker exec -i "webhook-platform-postgres-1" "$@"; }
  fetch_file() { cat "$2"; }
  remove_file() { rm -f "$2"; }
  ;;
aws | k8s)
  SSH_KEY=${SSH_KEY:-infra/.secrets/id_ed25519}
  # Short path: SSH control sockets have a ~100-byte path limit.
  SSH_CTL=$(mktemp -d /tmp/exp-ssh.XXXXXX)
  # One line: the exit hook re-evaluates it.
  SSH_OPTS="-i $SSH_KEY -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ServerAliveInterval=30"
  SSH="ssh $SSH_OPTS -o ControlMaster=auto -o ControlPath=$SSH_CTL/%h -o ControlPersist=10m"
  # One line per instance of both variants (roles are unique across them):
  # role, public IP, private IP, instance type, instance ID. Refreshed after
  # an instance restarts with a new public IP.
  load_hosts() {
    HOSTS=$(aws ec2 describe-instances \
      --filters "Name=tag:Project,Values=webhook-platform" "Name=tag:Environment,Values=${INFRA_ENV:-bench}" \
                "Name=instance-state-name,Values=running" \
      --query 'Reservations[].Instances[].[Tags[?Key==`Role`]|[0].Value,PublicIpAddress,PrivateIpAddress,InstanceType,InstanceId]' \
      --output text)
  }
  load_hosts
  [ -n "$HOSTS" ] || { log "no running benchmark instances; make infra-up"; exit 1; }
  host_field() { echo "$HOSTS" | awk -v r="$1" -v f="$2" '$1 == r { print $f }'; }
  public_ip() { host_field "$1" 2; }
  private_ip() { host_field "$1" 3; }

  on_host() { __lib_r=$1; shift; $SSH "ubuntu@$(public_ip "$__lib_r")" "$@"; }
  compose_with() { __lib_r=$1 __lib_env=$2; shift 2; on_host "$__lib_r" sudo env $__lib_env /opt/webhook-platform/compose "$@"; }
  docker_on() { __lib_r=$1; shift; on_host "$__lib_r" sudo docker "$@"; }
  pg_exec() { on_host db sudo docker exec -i webhook-platform-postgres-1 "$@"; }
  fetch_file() { on_host "$1" cat "/opt/webhook-platform/$2"; }
  remove_file() { on_host "$1" sudo rm -f "/opt/webhook-platform/$2"; }

  # The platform: the compose platform host, or the k3s release (stage
  # recorded on the server, API through ServiceLB on the first node).
  if [ "$EXP_TARGET" = k8s ]; then
    STAGE_HOST=k8s-server API_HOST=k8s-node-1
  else
    STAGE_HOST=platform API_HOST=platform
  fi
  [ -n "$(public_ip "$STAGE_HOST")" ] || { log "no running $STAGE_HOST instance"; exit 1; }
  deployed=$(on_host "$STAGE_HOST" cat /opt/webhook-platform/.stage)
  [ -z "${STAGE:-}" ] || [ "$STAGE" = "$deployed" ] ||
    { log "STAGE=$STAGE but $deployed is deployed; redeploy with STAGE=$STAGE"; exit 1; }
  STAGE=$deployed

  # Ports of the private services, forwarded through the obs host.
  SIM=http://127.0.0.1:28090 API=http://127.0.0.1:28080 VM=http://127.0.0.1:28428 NATS_MON=http://127.0.0.1:28222
  VLOGS=http://127.0.0.1:28429
  # Its own master without ControlPersist: a persisting master exits once it has
  # been without sessions for the persist time, forwards included.
  ssh $SSH_OPTS -f -N -M -S "$SSH_CTL/tunnel" -o ControlPersist=no -o ExitOnForwardFailure=yes \
    -L "28080:$(private_ip "$API_HOST"):8080" -L "28090:$(private_ip simulator):8090" \
    -L "28428:$(private_ip obs):8428" -L "28429:$(private_ip obs):9428" -L "28222:$(private_ip nats):8222" \
    "ubuntu@$(public_ip obs)"
  at_exit "for ip in \$(echo \"\$HOSTS\" | awk '{print \$2}'); do $SSH -O exit ubuntu@\$ip 2>/dev/null; done
           $SSH -S '$SSH_CTL/tunnel' -O exit ubuntu@$(public_ip obs) 2>/dev/null; rm -rf '$SSH_CTL'"

  if [ "$EXP_TARGET" = k8s ]; then
    kube() { on_host k8s-server sudo k3s kubectl -n webhook-platform "$@"; }
    # on_node <node> <command...>: a command on a cluster node (= its role).
    on_node() { __lib_r=$1; shift; on_host "$__lib_r" sudo "$@"; }
    # set_override <name> <values json|"">: a values file over the deployment's.
    set_override() {
      if [ -n "$2" ]; then echo "$2" | on_host k8s-server sudo tee "/opt/webhook-platform/overrides/$1.yaml" >/dev/null
      else on_host k8s-server sudo rm -f "/opt/webhook-platform/overrides/$1.yaml"; fi
    }
    platform_upgrade() { on_host k8s-server sudo /opt/webhook-platform/platform; }
    # The ECR pull secret lasts 12 hours; renew it for every run.
    aws ecr get-login-password --region "${AWS_REGION:-eu-central-1}" | on_host k8s-server sudo /opt/webhook-platform/ecr-secret
    stop_node() { aws ec2 stop-instances --force --instance-ids "$(host_field "$1" 5)" >/dev/null; }
    start_node() {
      __lib_id=$(aws ec2 describe-instances --filters "Name=tag:Role,Values=$1" "Name=tag:Project,Values=webhook-platform" \
        "Name=instance-state-name,Values=stopped,stopping" --query 'Reservations[].Instances[].InstanceId' --output text)
      aws ec2 wait instance-stopped --instance-ids "$__lib_id"
      aws ec2 start-instances --instance-ids "$__lib_id" >/dev/null
      aws ec2 wait instance-running --instance-ids "$__lib_id"
      load_hosts
    }
  fi
  ;;
k3d)
  # Smoke tests of the Kubernetes helpers on a local k3d cluster with the
  # chart's values-local.yaml (infra/README.md); the k6 runs and
  # the reconciliation run as one-off containers and pods.
  K3D_CLUSTER=${K3D_CLUSTER:-wp}
  STAGE=${STAGE:-stage6-scaling}
  K3D_OVERRIDES=${TMPDIR:-/tmp}/k3d-overrides
  mkdir -p "$K3D_OVERRIDES" load/results
  kube() { kubectl --context "k3d-$K3D_CLUSTER" -n webhook-platform "$@"; }
  on_node() { __lib_r=$1; shift; docker exec "$__lib_r" "$@"; }
  set_override() { if [ -n "$2" ]; then echo "$2" >"$K3D_OVERRIDES/$1.yaml"; else rm -f "$K3D_OVERRIDES/$1.yaml"; fi; }
  platform_upgrade() {
    helm --kube-context "k3d-$K3D_CLUSTER" upgrade webhook-platform deploy/kubernetes/webhook-platform -n webhook-platform \
      -f deploy/kubernetes/webhook-platform/values-local.yaml $(ls "$K3D_OVERRIDES"/*.yaml 2>/dev/null | sed 's/^/-f /') \
      --wait --timeout 10m 2>&1 | grep -v 'symbolic link'
  }
  stop_node() { docker stop -t 0 "$1" >/dev/null; }
  start_node() { docker start "$1" >/dev/null; }
  pg_exec() { kube exec -i deploy/postgres -- "$@"; }
  fetch_file() { cat "$2"; }
  remove_file() { rm -f "$2"; }
  SIM=http://127.0.0.1:28090 API=http://127.0.0.1:28080 VM=http://127.0.0.1:28428 NATS_MON=http://127.0.0.1:28222
  VLOGS=http://127.0.0.1:28429
  kube port-forward svc/merchant-simulator 28090:8090 >/dev/null 2>&1 & __lib_pf1=$!
  kube port-forward svc/victoriametrics 28428:8428 >/dev/null 2>&1 & __lib_pf2=$!
  kube port-forward svc/nats 28222:8222 >/dev/null 2>&1 & __lib_pf3=$!
  kube port-forward svc/victorialogs 28429:9428 >/dev/null 2>&1 & __lib_pf4=$!
  at_exit "kill $__lib_pf1 $__lib_pf2 $__lib_pf3 $__lib_pf4 2>/dev/null"
  sleep 2
  # compose_with load "" run --rm --no-deps [-e K=V ...] <k6|reconcile> <args...>
  compose_with() {
    shift 2; shift 3
    __lib_envs=""
    while [ "$1" = -e ]; do __lib_envs="$__lib_envs -e $2"; shift 2; done
    __lib_tool=$1; shift
    case $__lib_tool in
      k6) [ "$1" = run ] && shift
          docker run --rm -u "$(id -u):$(id -g)" -v "$PWD/load:/load" -w /load $__lib_envs \
            -e API_URL=http://host.docker.internal:28080 -e API_TOKEN=local-operator-token-change-me \
            -e PIPELINE_MODE="$(sed -n 's/^PIPELINE_MODE=//p' "deploy/stages/$STAGE.env")" \
            grafana/k6:2.4.0 run $(echo "$*" | sed 's/--out opentelemetry//') ;;
      reconcile)
          kube run "reconcile-$$" --rm -i -q --restart=Never --image=webhook-platform/go:local --image-pull-policy=Never \
            --env DATABASE_URL=postgres://webhooks:webhooks@postgres:5432/webhooks?sslmode=disable \
            --env SIMULATOR_URL=http://merchant-simulator:8090 --command -- reconcile "$@" ;;
    esac
  }
  ;;
*)
  log "EXP_TARGET must be local, aws, k8s or k3d"; exit 1 ;;
esac

STAGE_PROFILES=" $(sed -n 's/^COMPOSE_PROFILES=//p' "deploy/stages/$STAGE.env" | tr ',' ' ') "
has_profile() { case $STAGE_PROFILES in *" $1 "*) ;; *) return 1 ;; esac; }
compose_on() { __lib_r=$1; shift; compose_with "$__lib_r" "" "$@"; }

# --- Database ----------------------------------------------------------------

# sql runs statements and prints unaligned, tuple-only output (columns joined by |).
sql() { printf '%s\n' "$1" | pg_exec psql -U webhooks -d webhooks -X -q -tA -v ON_ERROR_STOP=1; }

# db_now prints the database time as RFC 3339 UTC; experiment windows use the
# database clock, the one that stamps orders, events, and deliveries.
db_now() { sql "SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"; }

# --- Platform control --------------------------------------------------------

require_mode() {
  __lib_mode=$(curl -sf "$API/v1/config" | python3 -c 'import json,sys; print(json.load(sys.stdin)["pipeline_mode"])')
  [ "$__lib_mode" = "$1" ] || { log "needs PIPELINE_MODE=$1 (running: $__lib_mode, stage $STAGE)"; exit 1; }
}

# service_up <role> <service> [VAR=value ...]: recreates one service with the
# given settings on top of the stage's; without settings it is back to the stage.
service_up() {
  __lib_r=$1 __lib_s=$2; shift 2
  quiet compose_with "$__lib_r" "$*" up -d --no-deps --wait --force-recreate "$__lib_s"
}

# workers <n> [VAR=value ...]: runs n delivery workers with the given settings.
workers() {
  __lib_n=$1; shift
  quiet compose_with platform "$*" up -d --no-deps --wait --scale "delivery-worker=$__lib_n" delivery-worker
}

# containers_of <role> <service>: IDs of the service's running containers.
containers_of() {
  docker_on "$1" ps -q --filter label=com.docker.compose.project=webhook-platform \
    --filter "label=com.docker.compose.service=$2"
}

# restarts <role> <service>: restarts of the service's containers (crashes
# restarted by the restart policy) since they were created.
restarts() {
  __lib_ids=$(containers_of "$1" "$2")
  [ -n "$__lib_ids" ] || { echo 0; return; }
  docker_on "$1" inspect --format '{{.RestartCount}}' $__lib_ids | awk '{ s += $1 } END { print s + 0 }'
}

# worker_kill: SIGKILL to one worker, which comes back (Docker: started 2 s
# later; Kubernetes: restarted by the kubelet). Prints the container ID.
worker_kill() {
  __lib_id=$(containers_of platform delivery-worker | head -1)
  [ -n "$__lib_id" ] || return 0
  quiet docker_on platform kill "$__lib_id"; echo "$__lib_id"
  sleep 2; quiet docker_on platform start "$__lib_id"
}

# worker_pause <seconds>: one worker frozen (SIGSTOP), then resumed.
worker_pause() {
  __lib_id=$(containers_of platform delivery-worker | head -1)
  quiet docker_on platform pause "$__lib_id"; sleep "$1"; quiet docker_on platform unpause "$__lib_id"
}

# cpu_cores <service> <window, e.g. 60s> <unix time>: average cores used.
cpu_cores() { vm "sum(rate(container_cpu_usage_nanoseconds_total{service_name=\"$1\"}[$2])) / 1e9" "$3"; }

# --- Platform control on Kubernetes (EXP_TARGET k8s, k3d) --------------------
# The platform services are Deployments of the Helm release; the shared hosts
# stay under Compose. Settings for one service become a values file
# (serviceSettings.<service>) over the deployment's, applied by helm upgrade;
# the helpers return once only pods of the new revision are left.

is_k8s() { case $EXP_TARGET in k8s | k3d) ;; *) return 1 ;; esac; }
PLATFORM_SERVICES=" commerce-api webhook-dispatcher outbox-relay delivery-worker "

if is_k8s; then
  # values_json <service> <key> [VAR=value ...]: {"<key>": {"<service>": {VAR: value}}}
  values_json() {
    python3 - "$@" <<'EOF'
import json, sys
svc, key, *kvs = sys.argv[1:]
print(json.dumps({key: {svc: dict(kv.split("=", 1) for kv in kvs)}}))
EOF
  }

  # pods_json <service>: the service's pods as JSON (kubectl get -o json).
  pods_json() { kube get pods -l "app.kubernetes.io/name=$1" -o json; }

  # wait_pods <service>: until the service's pods are all running, ready, and
  # of one revision (terminating pods of the old one are gone).
  wait_pods() {
    __lib_t=600
    until pods_json "$1" | python3 -c '
import json, sys
pods = json.load(sys.stdin)["items"]
ok = all(not p["metadata"].get("deletionTimestamp") and p["status"].get("phase") == "Running"
         and all(c.get("ready") for c in p["status"].get("containerStatuses", [])) for p in pods)
ok = ok and len({p["metadata"]["labels"].get("pod-template-hash") for p in pods}) <= 1
sys.exit(0 if ok else 1)'; do
      __lib_t=$((__lib_t - 2)); [ "$__lib_t" -gt 0 ] || { log "timed out waiting for $1 pods"; return 1; }
      sleep 2
    done
  }

  service_up() {
    __lib_r=$1 __lib_s=$2; shift 2
    case $PLATFORM_SERVICES in
      *" $__lib_s "*)
        if [ $# -gt 0 ]; then set_override "settings-$__lib_s" "$(values_json "$__lib_s" serviceSettings "$@")"
        else set_override "settings-$__lib_s" ""; fi
        quiet platform_upgrade && wait_pods "$__lib_s" ;;
      *) quiet compose_with "$__lib_r" "$*" up -d --no-deps --wait --force-recreate "$__lib_s" ;;
    esac
  }

  # New settings are rolled out at the current replica count before scaling:
  # a rollout that also scales up keeps old and new pods side by side, and
  # with different CPU requests they need not fit on the nodes together.
  workers() {
    __lib_n=$1; shift
    __lib_ws=""
    [ $# -eq 0 ] || __lib_ws=$(values_json delivery-worker serviceSettings "$@")
    if [ "$__lib_n" -gt 0 ] && [ "${__lib_wsettings-unset}" != "$__lib_ws" ]; then
      set_override settings-delivery-worker "$__lib_ws"
      quiet platform_upgrade && wait_pods delivery-worker || return 1
      __lib_wsettings=$__lib_ws
    fi
    set_override replicas-delivery-worker "{\"replicas\": {\"delivery-worker\": $__lib_n}}"
    quiet platform_upgrade && wait_pods delivery-worker
  }

  # containers_of <role> <service>: pod names (platform services) or
  # container IDs (shared hosts).
  containers_of() {
    case $PLATFORM_SERVICES in
      *" $2 "*) pods_json "$2" | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    if not p["metadata"].get("deletionTimestamp"): print(p["metadata"]["name"])' ;;
      *) docker_on "$1" ps -q --filter label=com.docker.compose.project=webhook-platform \
           --filter "label=com.docker.compose.service=$2" ;;
    esac
  }

  # restarts <role> <service>: container restarts by the kubelet, all pods.
  restarts() {
    pods_json "$2" | python3 -c '
import json, sys
print(sum(c.get("restartCount", 0) for p in json.load(sys.stdin)["items"]
          for c in p["status"].get("containerStatuses", [])))'
  }

  # pod_info <pod>: "<node> <container ID>" of a running pod.
  pod_info() {
    kube get pod "$1" -o json | python3 -c '
import json, sys
p = json.load(sys.stdin)
print(p["spec"]["nodeName"], p["status"]["containerStatuses"][0]["containerID"].split("://")[-1])'
  }

  worker_kill() {
    __lib_p=$(containers_of platform delivery-worker | head -1)
    [ -n "$__lib_p" ] || return 0
    set -- $(pod_info "$__lib_p")
    quiet on_node "$1" crictl stop --timeout 0 "$2"; echo "$__lib_p"
  }

  worker_pause() {
    __lib_p=$(containers_of platform delivery-worker | head -1)
    set -- $(pod_info "$__lib_p") "$1"
    __lib_pid=$(on_node "$1" crictl inspect --output go-template --template '{{.info.pid}}' "$2")
    quiet on_node "$1" kill -STOP "$__lib_pid"; sleep "$3"; quiet on_node "$1" kill -CONT "$__lib_pid"
  }

  # Platform pods report kubelet CPU time, the shared hosts Docker stats.
  cpu_cores() {
    vm "(sum(rate(container_cpu_time_seconds_total{service_name=\"$1\"}[$2])) or
         sum(rate(container_cpu_usage_nanoseconds_total{service_name=\"$1\"}[$2])) / 1e9)" "$3"
  }

  # placement <service>: pods per node, e.g. "k8s-node-1:3 k8s-node-2:3".
  placement() {
    pods_json "$1" | python3 -c '
import collections, json, sys
c = collections.Counter(p["spec"].get("nodeName", "-") for p in json.load(sys.stdin)["items"]
                        if not p["metadata"].get("deletionTimestamp"))
print(" ".join(f"{n}:{c[n]}" for n in sorted(c)))'
  }
else
  placement() { echo "platform:$(containers_of platform "$1" | wc -l | tr -d ' ')"; }
fi

# run_load <scenario> [VAR=value ...]: one k6 run from the load generator.
# With LOAD_SUMMARY set, the end-of-test summary is saved there. k6 exits 99
# when a threshold fails (e.g. requests failing while a crash is injected);
# that is a result, not an error.
run_load() {
  __lib_scn=$1; shift
  __lib_envs=""
  for __lib_kv in "$@"; do __lib_envs="$__lib_envs -e $__lib_kv"; done
  __lib_summary=results/experiment-$$.json
  __lib_st=0
  compose_with load "" run --rm --no-deps -e "STAGE=$STAGE" $__lib_envs \
    k6 run --quiet --out opentelemetry --summary-export "$__lib_summary" "scenarios/$__lib_scn.js" >>"$RUN_LOG" 2>&1 || __lib_st=$?
  [ "$__lib_st" = 0 ] || [ "$__lib_st" = 99 ] || { log "k6 failed with exit $__lib_st (output in $RUN_LOG)"; return 1; }
  if [ -n "${LOAD_SUMMARY:-}" ]; then
    fetch_file load "load/$__lib_summary" >"$LOAD_SUMMARY"
    python3 experiments/mask.py "$LOAD_SUMMARY"
  fi
  remove_file load "load/$__lib_summary"
}

# reconcile <since> [until]: per-ID report of the run (tools/reconcile), JSON.
reconcile() { compose_on load run --rm --no-deps reconcile -since "$1" ${2:+-until "$2"} 2>>"$RUN_LOG"; }

# RECONCILE_COLUMNS / reconcile_row <file>: the report as CSV columns.
RECONCILE_COLUMNS=orders,expected_events,missing_events,outbox_unpublished,duplicate_business,duplicate_broker,expected_deliveries,missing_deliveries,duplicate_records,succeeded,failed,open,attempts,attempts_after_success,attempts_unrecorded,receipts_after_accepted,duplicate_effects,accepted_failed,accepted_open,succeeded_without_receipt,unknown_receipts,not_delivered
reconcile_row() {
  python3 - "$1" <<'EOF'
import json, sys
r = json.load(open(sys.argv[1]))
e, d, a, rc = r["events"], r["deliveries"], r["attempts"], r.get("receipts") or {}
print(",".join(str(v) for v in [
    r["orders"], e["expected"], e["missing"], e["outbox_unpublished"], e["duplicate_business"], e["duplicate_broker"],
    d["expected"], d["missing"], d["duplicate_records"], d["succeeded"], d["failed"], d["open"],
    a["total"], a["after_success"], a["unrecorded"],
    rc.get("after_accepted", ""), rc.get("duplicate_effects", ""), rc.get("accepted_failed", ""),
    rc.get("accepted_open", ""), rc.get("succeeded_without_receipt", ""), rc.get("unknown", ""),
    r["not_delivered"]]))
EOF
}

# K6_COLUMNS / k6_row <summary file>: API side of a run from the k6 summary
# (all API requests of the order flows; latency in ms).
K6_COLUMNS=iterations,iterations_per_s,dropped,api_failed_pct,api_p50_ms,api_p95_ms,api_p99_ms,api_max_ms
k6_row() {
  python3 - "$1" <<'EOF'
import json, sys
m = json.load(open(sys.argv[1]))["metrics"]
d = m.get("http_req_duration", {})
it = m.get("iterations", {})
print(",".join(str(v) for v in [
    it.get("count", 0), round(it.get("rate", 0), 2), m.get("dropped_iterations", {}).get("count", 0),
    round(100 * m.get("http_req_failed", {}).get("value", 0), 3),
    round(d.get("med", 0), 2), round(d.get("p(95)", 0), 2), round(d.get("p(99)", 0), 2), round(d.get("max", 0), 2)]))
EOF
}

# json_get <file> <path.to.value>: one value from a JSON document.
json_get() {
  python3 - "$1" "$2" <<'EOF'
import json, sys
v = json.load(open(sys.argv[1]))
for k in sys.argv[2].split("."):
    v = v.get(k) if isinstance(v, dict) else None
print("" if v is None else v)
EOF
}

# --- Simulator ---------------------------------------------------------------

# Receivers of the seeded merchants as "merchant_id receiver merchant name" lines.
merchant_receivers() {
  sql "SELECT m.id || ' ' || regexp_replace(e.url, '^.*/hooks/', '') || ' ' || m.name
       FROM commerce.merchants m JOIN webhooks.endpoints e ON e.merchant_id = m.id
       WHERE e.url LIKE '%/hooks/%' ORDER BY m.name"
}

receiver_set() { curl -sf -XPUT "$SIM/control/receivers/$1" -H 'content-type: application/json' -d "$2" >/dev/null; }

# all_receivers <config json>: the same behaviour for every seeded receiver.
all_receivers() { for __lib_r in $(merchant_receivers | awk '{print $2}'); do receiver_set "$__lib_r" "$1"; done; }

receiver_profile() {
  curl -sf "$SIM/control/receivers/$1" | python3 -c 'import json,sys; d=json.load(sys.stdin); print((d.get("data") or d)["config"]["profile"])'
}

# save_receivers / restore_receivers put the simulator back into its presets.
save_receivers() {
  SAVED_RECEIVERS=""
  for __lib_r in $(merchant_receivers | awk '{print $2}'); do
    SAVED_RECEIVERS="$SAVED_RECEIVERS $__lib_r=$(receiver_profile "$__lib_r")"
  done
  at_exit restore_receivers
}
restore_receivers() {
  for __lib_kv in $SAVED_RECEIVERS; do
    __lib_p=${__lib_kv#*=}; [ "$__lib_p" = custom ] && __lib_p=healthy
    receiver_set "${__lib_kv%%=*}" "{\"profile\":\"$__lib_p\"}"
  done
}

# --- Metrics -----------------------------------------------------------------

# vm returns one value of an instant VictoriaMetrics query at unix time $2.
vm() {
  curl -s "$VM/api/v1/query" --data-urlencode "query=$1" --data-urlencode "time=$2" |
    python3 -c 'import json,sys; r=json.load(sys.stdin)["data"]["result"]; print(round(float(r[0]["value"][1]), 3) if r else "")'
}

# claim_stats <from> <to> (unix seconds) prints "count,p95_ms" of the claims
# the workers logged one by one (WORKER_LOG_CLAIMS=true), nearest rank over
# the raw values. The collector ships logs within a few seconds; wait
# CLAIM_LOG_DELAY after the window before calling it.
CLAIM_LOG_DELAY=${CLAIM_LOG_DELAY:-10}
claim_stats() {
  curl -s "$VLOGS/select/logsql/query" \
    --data-urlencode 'query=service.name:="delivery-worker" _msg:="claim" | fields claim_ms' \
    --data-urlencode "start=$1" --data-urlencode "end=$2" | python3 -c '
import json, math, sys
v = sorted(float(json.loads(l)["claim_ms"]) for l in sys.stdin if l.strip())
print(f"{len(v)},{v[max(0, math.ceil(0.95 * len(v)) - 1)]:.3f}" if v else "0,")'
}

# JetStream messages not yet acknowledged by the dispatcher (0 without NATS).
nats_pending() {
  has_profile async || { echo 0; return; }
  curl -sf "$NATS_MON/jsz?accounts=true&streams=true&consumers=true" | python3 -c '
import json, sys
d = json.load(sys.stdin)
print(sum(c.get("num_pending", 0) + c.get("num_ack_pending", 0)
          for a in d.get("account_details", []) for s in a.get("stream_detail", [])
          for c in s.get("consumer_detail", [])))'
}

# backlog: outbox_unpublished,jetstream_pending,jobs_due,jobs_retrying,jobs_leased
backlog() {
  printf '%s,%s\n' "$(sql "SELECT (SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL) || ',' ||
                                  (SELECT count(*) FROM webhooks.deliveries
                                   WHERE status IN ('pending', 'retrying') AND next_attempt_at <= now() AND lease_owner IS NULL) || ',' ||
                                  (SELECT count(*) FROM webhooks.deliveries
                                   WHERE status = 'retrying' AND next_attempt_at > now() AND lease_owner IS NULL) || ',' ||
                                  (SELECT count(*) FROM webhooks.deliveries
                                   WHERE status IN ('pending', 'retrying') AND lease_owner IS NOT NULL)")" "$(nats_pending)" |
    awk -F, '{ print $1 "," $5 "," $2 "," $3 "," $4 }'
}

# wait_until <timeout seconds> <command...>: polls every second.
wait_until() {
  __lib_t=$1; shift
  while ! "$@"; do
    __lib_t=$((__lib_t - 1)); [ "$__lib_t" -gt 0 ] || { log "timed out waiting for: $*"; return 1; }
    sleep 1
  done
}

# pipeline_idle <since>: nothing unpublished in the outbox, nothing pending
# in JetStream, and no open delivery created since <since>. Events lost by a
# failure never show up, so this means "quiet", not "complete".
pipeline_idle() {
  [ "$(sql "SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL")" = 0 ] &&
    [ "$(nats_pending)" = 0 ] &&
    [ "$(sql "SELECT count(*) FROM webhooks.deliveries WHERE status IN ('pending', 'retrying') AND created_at >= '$1'")" = 0 ]
}

# --- Results -----------------------------------------------------------------

# run_dir <experiment> "<SETTING ...>": creates
# experiments/results/<target>/<experiment>/<time>/ with a manifest of the
# environment and the values of the named settings; sets RUN_DIR and RUN_LOG.
run_dir() {
  EXP_NAME=$1
  RUN_DIR=experiments/results/$EXP_TARGET/$1/$(date +%Y%m%d-%H%M%S)
  mkdir -p "$RUN_DIR"
  RUN_LOG=$RUN_DIR/run.log
  log "results in $RUN_DIR"
  write_manifest "$2" 2>>"$RUN_LOG" || log "manifest incomplete (see $RUN_LOG)"
}

# source_digest hashes the code and configuration the platform is built
# from, standing in for a commit when the tree is not a git checkout.
source_digest() {
  python3 - <<'EOF'
import hashlib, os
h = hashlib.sha256()
for top in ["platform", "services", "tools", "migrations", "deploy", "load/lib", "load/scenarios", "observability", "experiments"]:
    for root, dirs, files in os.walk(top):
        dirs[:] = sorted(d for d in dirs if d != "results")
        for f in sorted(files):
            p = os.path.join(root, f)
            h.update(p.encode() + b"\0" + open(p, "rb").read())
print(h.hexdigest())
EOF
}

write_manifest() {
  __lib_m=$RUN_DIR/manifest
  mkdir -p "$__lib_m"
  {
    echo "experiment=$EXP_NAME"
    echo "target=$EXP_TARGET"
    echo "stage=$STAGE"
    echo "started_at=$(db_now)"
    echo "git_commit=$(git rev-parse HEAD 2>/dev/null || echo none)"
    echo "source_digest=$(source_digest)"
    echo "dataset.merchants=$(sql "SELECT count(*) FROM commerce.merchants")"
    echo "dataset.endpoints_per_merchant=$(sql "SELECT COALESCE(max(n), 0) FROM (SELECT count(*) n FROM webhooks.endpoints GROUP BY merchant_id) e")"
    for v in $1; do eval "__lib_v=\${$v-}"; printf 'setting.%s=%s\n' "$v" "$(printf '%s' "$__lib_v" | tr '\n' ' ')"; done
  } >"$__lib_m/run.env"
  cp "deploy/stages/$STAGE.env" "$__lib_m/stage.env"
  sql "SELECT version()" >"$__lib_m/postgres-version.txt"
  sql "SELECT name || '=' || setting || COALESCE(unit, '') FROM pg_settings
       WHERE name IN ('max_connections', 'shared_buffers', 'work_mem', 'synchronous_commit', 'fsync',
                      'wal_level', 'checkpoint_timeout', 'max_wal_size', 'effective_io_concurrency',
                      'random_page_cost', 'autovacuum', 'wal_compression',
                      'autovacuum_vacuum_scale_factor', 'autovacuum_vacuum_cost_limit')
       ORDER BY name" >"$__lib_m/postgres-settings.txt"
  if has_profile async; then
    curl -sf "$NATS_MON/varz" >"$__lib_m/nats-varz.json" || true
    curl -sf "$NATS_MON/jsz?accounts=true&streams=true&config=true" >"$__lib_m/nats-jsz.json" || true
  fi
  containers='docker ps --filter label=com.docker.compose.project=webhook-platform -q | xargs -r docker inspect --format "{{.Name}} image={{.Config.Image}} image_id={{.Image}} nano_cpus={{.HostConfig.NanoCpus}} memory={{.HostConfig.Memory}} restarts={{.RestartCount}}"'
  case $EXP_TARGET in
  local)
    sh -c "$containers" >"$__lib_m/containers.txt"
    docker info --format 'cpus={{.NCPU}} memory={{.MemTotal}} os={{.OperatingSystem}} kernel={{.KernelVersion}} arch={{.Architecture}} docker={{.ServerVersion}}' >"$__lib_m/hosts.txt"
    ;;
  aws | k8s)
    echo "$HOSTS" >"$__lib_m/instances.txt"
    : >"$__lib_m/hosts.txt"; : >"$__lib_m/containers.txt"; : >"$__lib_m/chrony.txt"
    for __lib_r in $(echo "$HOSTS" | awk '{print $1}'); do
      echo "$__lib_r $(on_host "$__lib_r" 'echo cpus=$(nproc) memory=$(free -b | awk "/Mem:/{print \$2}") kernel=$(uname -r) os=\"$(. /etc/os-release; echo $PRETTY_NAME)\" docker=$(docker version --format {{.Server.Version}} 2>/dev/null) k3s=$(k3s --version 2>/dev/null | head -1 | cut -d" " -f3)')" >>"$__lib_m/hosts.txt"
      case $__lib_r in
        k8s-*) ;;
        *) on_host "$__lib_r" "sudo sh -c '$containers'" | sed "s/^/$__lib_r /" >>"$__lib_m/containers.txt" ;;
      esac
      { echo "== $__lib_r"; on_host "$__lib_r" chronyc tracking; } >>"$__lib_m/chrony.txt"
    done
    if [ "$EXP_TARGET" = k8s ]; then k8s_manifest "$__lib_m"; fi
    aws ec2 describe-volumes --filters "Name=tag:Project,Values=webhook-platform" \
      --query 'Volumes[].[Tags[?Key==`Name`]|[0].Value,VolumeType,Size,Iops,Throughput]' --output text >"$__lib_m/volumes.txt"
    : >"$__lib_m/rtt.txt"
    for pair in "$API_HOST db" "$API_HOST nats" "$API_HOST simulator" "load $API_HOST" "nats db"; do
      set -- $pair
      echo "$1 -> $2: $(on_host "$1" "ping -c 20 -i 0.2 -q $(private_ip "$2") | tail -1")" >>"$__lib_m/rtt.txt"
    done
    ;;
  k3d)
    docker info --format 'cpus={{.NCPU}} memory={{.MemTotal}} os={{.OperatingSystem}} kernel={{.KernelVersion}} arch={{.Architecture}} docker={{.ServerVersion}}' >"$__lib_m/hosts.txt"
    k8s_manifest "$__lib_m"
    ;;
  esac
  python3 experiments/mask.py "$__lib_m"/*
}

# k8s_manifest <dir>: nodes (version, instance type, labels), the release's
# values and every pod with its node, image and restarts.
k8s_manifest() {
  kube get nodes -o wide --show-labels >"$1/nodes.txt"
  kube get pods -o wide >"$1/pods.txt"
  kube get deploy,ds -o wide >"$1/workloads.txt"
  kube get pods -o json | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    for c in p["status"].get("containerStatuses", []):
        r = p["spec"]["containers"][0].get("resources", {}).get("limits", {})
        print(p["metadata"]["name"], "node=" + p["spec"].get("nodeName", "-"), "image=" + c["image"],
              "image_id=" + c.get("imageID", ""), "cpu=" + r.get("cpu", ""), "memory=" + r.get("memory", ""),
              "restarts=" + str(c.get("restartCount", 0)))' >"$1/containers-k8s.txt"
  if [ "$EXP_TARGET" = k8s ]; then
    on_host k8s-server sudo cat /opt/webhook-platform/values.yaml >"$1/helm-values.yaml"
    on_host k8s-server 'sudo sh -c "cat /opt/webhook-platform/overrides/*.yaml 2>/dev/null"' >"$1/helm-overrides.yaml" || true
  fi
}

# summarize <csv> <key columns, comma separated>: median, min and max of
# every numeric column per group, as CSV, for repeated runs.
summarize() { python3 experiments/summarize.py "$@"; }

# show_csv [file]: a CSV file (or stdin) as a table on stderr.
show_csv() {
  # column merges adjacent separators, so empty values are shown as "-".
  awk -F, -v OFS=, '{ for (i = 1; i <= NF; i++) if ($i == "") $i = "-"; print }' ${1:+"$1"} |
    if command -v column >/dev/null; then column -s, -t >&2; else cat >&2; fi
}

# show_summary <csv> <key columns>: medians per group on the terminal.
show_summary() { summarize "$1" "$2" --brief | show_csv; }
