# Webhook platform

A multi-tenant webhook delivery system in Go, built in six stages for the
thesis *Design and Implementation of a Production-Oriented, High-Throughput
Webhook Delivery System in Go*. Each stage adds one reliability or
scalability mechanism, and the experiments in `experiments/` measure what it
changes.

```mermaid
flowchart LR
  k6["k6 load"] --> api["commerce-api"]
  api --> db[("PostgreSQL")]
  db --> relay["outbox-relay"]
  relay --> nats["NATS JetStream"]
  nats --> disp["webhook-dispatcher"]
  disp --> db
  db --> worker["delivery-worker x N"]
  worker --> sim["merchant-simulator"]
```

The only requirements are Docker and Make. Everything else, including Go,
k6, LaTeX and the AWS tooling, runs in containers.

## Quick start

```sh
make demo                       # stage 1, observability, web page and demo merchants
make demo STAGE=stage6-scaling  # any stage; `make stages` lists them
make load SCENARIO=baseline RATE=20 DURATION=2m
make help                       # every target
```

`make demo` prints the URLs: the web page on `localhost:13000`, Grafana on
`:13001`, the API on `:18080`, and VictoriaMetrics, VictoriaLogs and
VictoriaTraces. The API needs a bearer token: a merchant API key (`mk_...`,
returned when the merchant is created) reaches only that merchant's routes,
and the operator token (`API_OPERATOR_TOKEN`, used by the web page, the seed
tool and k6) reaches every route. The default operator token is only for local
use.

## Stages

| Stage | `STAGE=` | Adds |
| --- | --- | --- |
| 1 | `stage1-sync` | API delivers webhooks synchronously in the request |
| 2 | `stage2-async-direct` | publish to NATS JetStream, deliver asynchronously |
| 3 | `stage3-outbox` | transactional outbox and relay |
| 4 | `stage4-outbox-inbox` | transactional inbox in the dispatcher |
| 5 | `stage5-durable-jobs` | durable delivery jobs, leases, retries, workers |
| 6 | `stage6-scaling` | several workers, per-merchant isolation |

A stage is one file in `deploy/stages/`, with the Compose profiles and
`PIPELINE_MODE` it uses. `make up STAGE=...` stops services the stage does not
use and keeps data volumes; `make clean` deletes them.

## Live system

```sh
make live                            # stage 6 with several instances of every service
make live STAGE=stage2-async-direct  # any other stage
make live ISOLATION_MODE=fair        # stage 6 with tenant isolation
make live-down
```

![The live system in stage 6, fitted to the screen: orders flow from the load balancer through the API, outbox, NATS, dispatchers and workers to five merchants](web/live-system.png)

`localhost:13000` shows the running stage: its services, their queues and the
data between them, refreshed every second. The totals are at the top, together
with the menu of scenarios under the page title, which also explains the stage.
Pointing at an item or a line (or selecting an item and pressing Enter) shows
its settings and the newest real records there: outbox rows, NATS messages,
jobs, webhooks. A click opens the last 200 of them with all columns, filtered by
merchant and status. An opened delivery shows every try and, in stages 5 and 6,
can be replayed when it failed. The buttons at the bottom left zoom the diagram;
"Fit to screen" shows all of it at once. You can:

- change the number of orders, pause them, or send many at once;
- create one order, take it through its steps, and follow its webhooks;
- make each merchant's server slower, failing or down, turn its webhooks off,
  change its share of the orders, and add merchants below the others (up to
  12);
- open "All merchants" for the endpoints and their secrets, the exact server
  settings, and the received webhooks with the result of the signature check;
- open the API response times (p50, p95, p99) by merchant;
- start, stop and crash instances of the API (3), outbox relay (2), dispatcher
  (2), delivery worker (4, with 8 slots each) and NATS (1), as far as the stage
  has them;
- play a scenario: slow merchant, server outage, crash, NATS outage, repeated
  event (stages 4 to 6: the inbox recognises it), order peak.

With `make live` an nginx load balancer spreads the requests over the API
instances. `make up` and `make demo` start the same page with one instance of
every service and with the orders paused, so that it adds no load to an
experiment. The orders stop about 90 seconds after the page is closed.

The page is a demonstration: everything shares one computer, so do not compare
its numbers with the experiments. All stages use the same database, so orders
and added merchants stay there until `make clean` deletes all data, and the
"Normal" scenario sets the servers of the shown merchants to healthy. The
`live-control` service behind the page has access to the Docker socket, which
means control over Docker on this computer. It has no published port, accepts
only start, stop and crash for the services above, and exists only in
`deploy/compose/compose.control.yml`, which the AWS environment does not use, so
the page has no data there.

## Experiments

```sh
make experiment NAME=failure-matrix REPS=3   # against the running local stage
EXP_TARGET=aws experiments/suite.sh          # every stage on EC2, from empty volumes
experiments/k8s-suite.sh                     # the Kubernetes (k3s) experiments
```

| Runner | Measures |
| --- | --- |
| `responsiveness` | API latency and delivery by endpoint profile |
| `failure-matrix` | lost and duplicated deliveries under injected crashes |
| `outbox-cost` | outbox overhead and publication delay by relay interval and batch |
| `inbox-cost` | inbox overhead and table size by retention |
| `retry-strategies` | retry strategies through an outage, fault types, Retry-After, recovery rate limit |
| `capacity` | throughput ramp to saturation |
| `scaling` | throughput and claim time by number of workers |
| `tenant-isolation` | healthy merchants' latency next to a noisy one, by isolation mode |
| `node-distribution`, `k8s-failures` | worker placement and node failures on Kubernetes |

Settings are environment variables at the top of each `run.sh`. Results go to
`experiments/results/<target>/<experiment>/<time>/` with a `manifest/`
describing the environment and settings of the run. `experiments/mask.py`
removes API keys, the AWS account ID and public IP addresses from these files.

## Repository layout

```text
services/        the five Go services (commerce-api, outbox-relay, webhook-dispatcher,
                 delivery-worker, merchant-simulator) and live-control (web page)
platform/        shared Go packages: outbox, inbox, delivery jobs, retry, isolation, telemetry
migrations/      goose migrations of the commerce and webhooks schemas
web/             Nuxt web page of the live system
load/            k6 scenarios
deploy/          Compose files, stage files, Dockerfiles, Helm chart
observability/   OpenTelemetry Collector, Victoria* and Grafana configuration
experiments/     experiment runners, suites and results
infra/           AWS environment (OpenTofu, Terragrunt, Ansible); see infra/README.md
thesis/          thesis sources (Serbian and English), diagrams and charts
```

## Development

```sh
make test                      # go test ./... in a container
make test-db                   # job fencing tests against a throwaway PostgreSQL
make fmt
make restart S=delivery-worker # rebuild and restart one service
make scale WORKERS=4           # stage 5 and 6
make migrate-status
```

## Thesis

```sh
make thesis               # Serbian and English PDFs into thesis/build/
make thesis-en            # one language
make thesis-docx THESIS_LANG=sr
```

The build renders the Mermaid diagrams in `thesis/figures/diagrams/` and the
result charts (`thesis/tools/charts.py`, from `experiments/results/aws/`)
before running LaTeX.

## AWS and Kubernetes

`infra/README.md` describes the benchmark environment on EC2: one instance per
role for the Compose variant, and a k3s cluster for the Kubernetes variant,
both measured against the same database, NATS, simulator, load and
observability hosts.
