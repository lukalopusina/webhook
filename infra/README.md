# AWS benchmark environment

Optional. Runs the same Compose project as `make up`, split across dedicated
EC2 instances, so benchmark results are free of shared-host interference.
The local workflow does not need any of this.

```mermaid
flowchart LR
  load["load: k6, seed"] -->|orders| platform
  platform["platform: commerce-api, webhook-dispatcher, outbox-relay, delivery-worker"] --> db["db: postgres"]
  platform --> nats["nats: NATS JetStream"]
  platform -->|webhooks| simulator["simulator: merchant-simulator"]
  load --> obs
  platform --> obs
  db --> obs
  nats --> obs
  simulator --> obs
  obs["obs: VictoriaMetrics/Logs/Traces, Grafana, web"]
  you["your machine"] -->|"SSH tunnel"| obs
```

| Role | Default type | Notes |
| --- | --- | --- |
| platform | c7g.4xlarge | 16 vCPU for the scaling runs |
| db | m7g.xlarge | gp3 data volume, 6000 IOPS, 250 MB/s |
| nats | m7g.large | gp3 data volume; idle in stage 1 |
| simulator | c7g.xlarge | |
| load | c7g.xlarge | |
| obs | m7g.xlarge | 100 GB root volume |

All instances are Graviton (arm64) running Ubuntu 24.04, in one subnet and a
cluster placement group (`eu-central-1`). Together they cost roughly
$1.6–2.1 per hour, so create the environment for a run and destroy it
afterwards. Change instance types in
`terraform/live/aws/bench/compose/terragrunt.hcl`.

## Prerequisites

- Docker and Make. The tools (OpenTofu, Terragrunt, Ansible, AWS CLI) run in
  the toolbox image built from `infra/Dockerfile`. `INFRA_LOCAL=1` uses
  locally installed ones instead.
- An AWS CLI profile in `~/.aws`, by default `lukalopusina` (override with
  `AWS_PROFILE=...`).

On first use, Terragrunt creates the S3 state bucket
`webhook-platform-tofu-state-<account>`. `make infra-up` creates an SSH key
in `infra/.secrets/` (gitignored).

## Workflow

```text
make infra-up                                  # network, ECR, instances (asks for confirmation)
make infra-push                                # build arm64 images, push to ECR (tag: git commit)
make infra-deploy STAGE=stage3-outbox          # install Docker, start the stage on every host
make infra-seed                                # demo merchants and simulator receivers
make infra-load SCENARIO=baseline RATE=200     # k6 on the load host; summary in load/results/aws/<stage>/
make infra-tunnel                              # Grafana on localhost:13001, UI on :13000, ...
make infra-down                                # destroy instances and network (ALL=1: also ECR)
```

Switch stages with another `make infra-deploy STAGE=...`. Services the stage
does not use are stopped, and data volumes are kept. Run
`make infra-stack-down VOLUMES=1` to start from empty databases.
`SCALE="delivery-worker=8"` sets replica counts, and
`VARS="ISOLATION_MODE=fair TRACE_SAMPLE_RATIO=0.1"` overrides stage
variables. `make infra-push` and `make infra-deploy` must use the same
`IMAGE_TAG`. Both default to the current commit, with a `-dirty` suffix when
there are uncommitted changes.

Other targets: `make infra-plan`, `infra-output` (instance IPs),
`infra-ssh ROLE=db`, `infra-stop ROLE=nats` and `infra-start ROLE=nats`.

## Experiments

The runners in `experiments/` work against the deployed stage as well as
the local stack. They reach the hosts over SSH (one shared connection) and
the API, simulator, VictoriaMetrics and NATS monitoring through a tunnel via
the obs host, and they run `compose` on each host through
`/opt/webhook-platform/compose`:

```text
make infra-experiment NAME=failure-matrix REPS=3     # one experiment on the deployed stage
EXP_TARGET=aws experiments/suite.sh                  # every stage from empty volumes, with its experiments
SUITE="stage5-durable-jobs:retry-strategies" EXP_TARGET=aws experiments/suite.sh
```

Runner settings (`REPS`, `RATE`, ...) given on the make command line are
passed into the toolbox. Results go to
`experiments/results/aws/<name>/<time>/`, with a `manifest/` describing the
instances, volumes, clock offsets (`chronyc tracking`), round-trip times,
images and settings of the run. AWS raises the per-service limits
(`aws_resources` in `ansible/inventory/group_vars/all.yml`), since every role
has its own instance.

The suite runs for several hours. Start it from a terminal that stays open
(or `tmux`); it continues with the next experiment when one fails and lists
the failures at the end.

## Access

There is no VPN. The security group allows SSH only from your current public
IP, which every `make infra-*` OpenTofu run detects from
`checkip.amazonaws.com`. If your IP changes, run `make infra-up` again.
Everything else is reachable only inside the VPC, and `make infra-tunnel`
forwards the UIs to the same localhost ports as `make demo`, so stop the
local stack first. The instance profile also allows AWS Systems Manager, so
`aws ssm start-session --target <instance-id>` works if SSH is blocked.

## How the Compose stack is split

Every host gets the repository's `deploy/compose/` files and stage files.
Ansible (`ansible/roles/compose_stack`) generates a per-host
`compose.aws.yml` that:

- runs the ECR images instead of building them;
- maps the names of services on other hosts (`postgres`, `nats`,
  `commerce-api`, `merchant-simulator`, `victoria*`) to their private IPs
  with `extra_hosts`, so URLs such as `postgres:5432` work unchanged;
- publishes ports that other hosts use on the private IP only;
- gives the host's OpenTelemetry Collector its role (`host.role` on all
  telemetry), host metrics (`observability/otel-collector/host.yaml`), and a
  config in which only the db host scrapes PostgreSQL.

Which services run where is `role_services` in
`ansible/inventory/group_vars/all.yml`. A new Compose service has to be added
there, otherwise `make infra-deploy` stops with an error. Services start with
`--no-deps` because `depends_on` cannot span hosts. The playbook starts the
hosts in dependency order instead: obs, db and nats, simulator, then platform
(migrations first), then load.

## Kubernetes variant (k3s)

`live/aws/bench/kubernetes/` adds a k3s server (m7g.large, control plane
only) and three agents `k8s-node-1..3` (c7g.2xlarge) on the same network.
Only the Go platform services move into the cluster; PostgreSQL, NATS, the
simulator, the load generator and observability stay on the compose hosts,
so both variants are measured against the same shared hosts.

```sh
make infra-stop ROLE=platform               # the compose platform host must not run
make infra-k8s-up                           # server and nodes
make infra-k8s-deploy STAGE=stage6-scaling  # shared hosts, k3s, Helm release
make infra-seed
make infra-k8s-experiment NAME=scaling      # any runner; EXP_TARGET=k8s
experiments/k8s-suite.sh                    # experiments A-D in one go
make infra-k8s-kubeconfig                   # kubectl from this machine, through a tunnel
make infra-k8s-down
```

- `ansible/roles/k3s` installs k3s at a pinned version (traefik and
  local-storage disabled, ServiceLB kept, the server tainted) and labels the
  agents `bench/node=1|2|3`.
- `ansible/roles/k8s_platform` copies the chart
  (`deploy/kubernetes/webhook-platform`) to the server, writes its values
  from the stage file, `aws_resources` and `VARS` (the same names as in
  Compose), creates the ECR pull secret, and runs `helm upgrade --install`.
  The shared hosts are Services without selector whose EndpointSlices hold
  their private IPs, so service URLs stay unchanged.
- ServiceLB serves `commerce-api` on port 8080 of every node; the load and
  obs hosts resolve `commerce-api` to the first node (`platform_target`).
- `experiments/lib.sh` with `EXP_TARGET=k8s` changes settings through values
  files over the deployment's (`/opt/webhook-platform/overrides/`), kills
  and pauses workers with `crictl` and `kill -STOP` on their node, and records
  nodes, versions and pod placement in every run's manifest.

The chart also runs on a local k3d cluster with
`deploy/kubernetes/webhook-platform/values-local.yaml`, which puts
PostgreSQL, NATS, the simulator and Victoria* into the cluster
(`EXP_TARGET=k3d` runs the experiment helpers against it):

```sh
k3d cluster create wp --image rancher/k3s:v1.37.4-k3s1 --agents 3 \
  --k3s-arg '--disable=traefik@server:0' --k3s-arg '--disable=local-storage@server:0' \
  --k3s-arg '--node-taint=node-role.kubernetes.io/control-plane:NoSchedule@server:0' \
  --k3s-node-label 'bench/node=1@agent:0' --k3s-node-label 'bench/node=2@agent:1' \
  --k3s-node-label 'bench/node=3@agent:2' -p '28080:8080@loadbalancer'
k3d image import -c wp webhook-platform/go:local
helm upgrade --install webhook-platform deploy/kubernetes/webhook-platform -n webhook-platform \
  --create-namespace -f deploy/kubernetes/webhook-platform/values-local.yaml --wait
```

## Layout

```text
infra/
  Dockerfile, infra.mk          toolbox image; make targets (included from the Makefile)
  scripts/instance.sh           IP or ID of an instance by role
  terraform/
    root.hcl                    S3 state, AWS provider, tags
    modules/{network,ecr,compute}
    live/aws/bench/{network,ecr,compose,kubernetes}
  ansible/
    inventory/aws_ec2.yml       running instances grouped by Role tag and variant
    roles/{data_volume,docker,host_tuning,compose_stack,k3s,k8s_platform}
    playbooks/{compose,compose-down,k8s,seed,load}.yml
deploy/kubernetes/webhook-platform/   Helm chart of the platform services
```
