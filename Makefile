# Single entry point for the project. Requires only Docker and Make.

# STAGE picks a file in deploy/stages/: the Compose profiles and PIPELINE_MODE
# of one thesis stage. `make up STAGE=...` remembers it in .stage, so later
# targets (restart, seed, ...) keep using the running stage.
STAGE     ?= $(or $(shell cat .stage 2>/dev/null),stage1-sync)
STAGE_ENV := deploy/stages/$(STAGE).env
STAGES    := $(basename $(notdir $(wildcard deploy/stages/*.env)))
ifeq ($(wildcard $(STAGE_ENV)),)
$(error Unknown STAGE "$(STAGE)". Available: $(STAGES))
endif
include $(STAGE_ENV)

comma          := ,
COMPOSE_FILES  := -f deploy/compose/compose.yml -f deploy/compose/compose.obs.yml -f deploy/compose/compose.control.yml
COMPOSE        := STAGE=$(STAGE) docker compose $(COMPOSE_FILES) --env-file $(STAGE_ENV)
COMPOSE_THESIS := docker compose -f deploy/compose/compose.thesis.yml
# make live: a stage with several instances of every service, the final one
# unless STAGE is given.
LIVE_STAGE     := $(if $(filter command environment,$(firstword $(origin STAGE))),$(STAGE),stage6-scaling)
LIVE_PARTS     := $(subst $(comma), ,$(shell sed -n 's/^COMPOSE_PROFILES=//p' deploy/stages/$(LIVE_STAGE).env))
COMPOSE_LIVE   := STAGE=$(LIVE_STAGE) docker compose $(COMPOSE_FILES) -f deploy/compose/compose.live.yml \
                  --env-file deploy/stages/$(LIVE_STAGE).env --env-file deploy/compose/live.env
LIVE_PROFILES  := $(foreach p,$(LIVE_PARTS) obs ui live,--profile $(p))
# Instances that wait switched off for the page to start them.
LIVE_SPARE     := commerce-api-3 $(if $(filter jobs,$(LIVE_PARTS)),delivery-worker-3 delivery-worker-4)
# Stops running services that a stage does not use: $(call stop_others,compose command,its profiles,stage).
stop_others = wanted="$$($(1) $(2) config --services)"; \
	 known="$$($(1) --profile '*' config --services)"; \
	 extra="$$($(1) --profile '*' ps --services | grep -xF "$$known" | grep -vxF "$$wanted" || true)"; \
	 if [ -n "$$extra" ]; then echo "Stopping services outside $(3):" $$extra; \
	   $(1) --profile '*' stop $$extra; fi
# --profile flags replace COMPOSE_PROFILES, so the stage's profiles are repeated here.
PROFILES       ?= $(foreach p,$(subst $(comma), ,$(COMPOSE_PROFILES)) obs ui,--profile $(p))
THESIS_LANG    ?= sr

# make load parameters; see load/scenarios/*.js for their meaning.
SCENARIO ?= baseline
RATE     ?=
DURATION ?=
HOLD     ?=
MAX_VUS  ?=
MERCHANTS ?=
NOISY ?=
NOISY_RATE ?=
GO_IMAGE       := golang:1.26-alpine
# Same image as the postgres service in deploy/compose/compose.yml.
POSTGRES_IMAGE := postgres:17-alpine

# Containers write into the working tree as the host user.
export HOST_UID := $(shell id -u)
export HOST_GID := $(shell id -g)

.PHONY: help stages up live live-down down clean restart scale experiment ps logs seed demo load migrate migrate-status migrate-down test test-db fmt \
        thesis thesis-sr thesis-en thesis-docx thesis-watch thesis-diagrams thesis-charts \
        thesis-image thesis-shell thesis-clean

help: ## List available targets
	@grep -hE '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | \
	  awk 'BEGIN {FS = ":.*## "} {printf "  %-18s %s\n", $$1, $$2}'

# --- Platform ---------------------------------------------------------------

stages: ## List stages (use with make up STAGE=<name>)
	@for f in deploy/stages/*.env; do \
	  s=$$(basename $$f .env); mark=" "; [ "$$s" = "$(STAGE)" ] && mark="*"; \
	  printf " %s %-22s %s\n" "$$mark" "$$s" "$$(head -1 $$f | sed 's/^# *//')"; done

up: ## Start a stage with observability and the web page, e.g. make up STAGE=stage2-async-direct
	@echo "Stage: $(STAGE) (PIPELINE_MODE=$(PIPELINE_MODE))"
	@$(call stop_others,$(COMPOSE),$(PROFILES),$(STAGE))
	$(COMPOSE) $(PROFILES) up -d --build --wait --remove-orphans
	@echo "$(STAGE)" > .stage

live: ## Start a stage with several instances of every service for the web page, e.g. make live STAGE=stage2-async-direct
	@$(call stop_others,$(COMPOSE_LIVE),$(LIVE_PROFILES),$(LIVE_STAGE))
	$(COMPOSE_LIVE) $(LIVE_PROFILES) up -d --build --wait --remove-orphans
	@echo "$(LIVE_STAGE)" > .stage
	$(COMPOSE_LIVE) --profile core --profile tools run --rm --no-deps -e API_URL=http://api-gateway:8080 seed
	@docker stop $(addprefix webhook-platform-,$(LIVE_SPARE)) >/dev/null
	@echo ""
	@echo "  Live system        http://localhost:$${WEB_PORT:-13000}"
	@echo "  Stage              $(LIVE_STAGE); another one with make live STAGE=..., see make stages"
	@echo "  Stop it with       make live-down"

live-down: ## Stop the live system (keeps data)
	$(COMPOSE_LIVE) --profile '*' down --remove-orphans

down: ## Stop all platform containers (keeps data)
	$(COMPOSE) --profile '*' down --remove-orphans

clean: ## Stop all platform containers and delete their data volumes
	$(COMPOSE) --profile '*' down -v --remove-orphans

restart: ## Rebuild and restart one service only, e.g. make restart S=commerce-api
	$(COMPOSE) $(PROFILES) up -d --build --wait --no-deps $(S)

WORKERS ?= 1
scale: ## Run WORKERS delivery-worker replicas (stage 5+), e.g. make scale WORKERS=4
	$(COMPOSE) $(PROFILES) up -d --no-deps --wait --scale delivery-worker=$(WORKERS) delivery-worker

EXPERIMENTS := $(filter-out results,$(notdir $(patsubst %/,%,$(wildcard experiments/*/))))
experiment: ## Run an experiment against the running stage, e.g. make experiment NAME=scaling
	@test -x experiments/$(NAME)/run.sh || { echo "Unknown NAME \"$(NAME)\". Available: $(EXPERIMENTS)"; exit 1; }
	EXP_TARGET=local STAGE=$(STAGE) experiments/$(NAME)/run.sh

ps: ## Show platform containers
	$(COMPOSE) --profile '*' ps

logs: ## Follow logs (all services, or S=<service>)
	$(COMPOSE) --profile '*' logs -f $(S)

seed: ## Create demo merchants with simulator receivers (idempotent)
	$(COMPOSE) --profile core --profile tools run --rm seed

demo: up seed ## Start everything, seed demo data, print URLs
	@echo ""
	@echo "  Live system        http://localhost:$${WEB_PORT:-13000}"
	@echo "  Grafana            http://localhost:$${GRAFANA_PORT:-13001}"
	@echo "  VictoriaMetrics    http://localhost:$${VICTORIAMETRICS_PORT:-18428}/vmui"
	@echo "  VictoriaLogs       http://localhost:$${VICTORIALOGS_PORT:-19428}/select/vmui"
	@echo "  VictoriaTraces     http://localhost:$${VICTORIATRACES_PORT:-20428}/select/vmui"
	@echo "  OTLP (HTTP)        http://localhost:$${OTLP_HTTP_PORT:-14318}"
	@echo "  Commerce API       http://localhost:$${API_PORT:-18080}/v1/config"
	@echo "  Merchant simulator http://localhost:$${SIMULATOR_PORT:-18090}/control/receivers"
	@echo "  PostgreSQL         localhost:$${POSTGRES_PORT:-15432} (webhooks/webhooks)"
ifneq ($(findstring async,$(COMPOSE_PROFILES)),)
	@echo "  NATS monitoring    http://localhost:$${NATS_MONITOR_PORT:-18222}/jsz?consumers=true"
endif
	@echo "  Stage              $(STAGE) (PIPELINE_MODE=$(PIPELINE_MODE))"

load: ## Run a k6 scenario against the running stage, e.g. make load SCENARIO=baseline RATE=20 DURATION=2m
	@test -f load/scenarios/$(SCENARIO).js || { echo "Unknown SCENARIO \"$(SCENARIO)\". Available:" \
	  $$(ls load/scenarios | sed 's/\.js$$//'); exit 1; }
	@mkdir -p load/results/$(STAGE)
	$(COMPOSE) --profile load run --rm --no-deps \
	  -e STAGE=$(STAGE) -e RATE=$(RATE) -e DURATION=$(DURATION) -e HOLD=$(HOLD) \
	  -e MAX_VUS=$(MAX_VUS) -e MERCHANTS=$(MERCHANTS) -e NOISY=$(NOISY) -e NOISY_RATE=$(NOISY_RATE) \
	  k6 run --out opentelemetry \
	  --summary-export results/$(STAGE)/$(SCENARIO)-$$(date +%Y%m%d-%H%M%S).json \
	  scenarios/$(SCENARIO).js

migrate: ## Apply pending migrations of every schema (goose)
	$(COMPOSE) --profile core run --rm migrate up

migrate-status: ## Show which migrations are applied, per schema
	$(COMPOSE) --profile core run --rm migrate status

migrate-down: ## Roll back the latest migration of one schema, e.g. make migrate-down SET=webhooks
	@test -n "$(SET)" || { echo "usage: make migrate-down SET=<commerce|webhooks>"; exit 1; }
	$(COMPOSE) --profile core run --rm migrate down $(SET)

test: ## Run Go tests in a container
	docker run --rm -v "$(CURDIR)":/src -w /src -v webhook-platform-gomod:/go/pkg/mod \
	  $(GO_IMAGE) go test ./...

TEST_DB := webhook-platform-test-db
test-db: ## Run the database-backed Go tests against a throwaway PostgreSQL
	@docker rm -f $(TEST_DB) >/dev/null 2>&1; docker network rm $(TEST_DB) >/dev/null 2>&1; \
	 trap 'docker rm -f $(TEST_DB) >/dev/null; docker network rm $(TEST_DB) >/dev/null' EXIT; \
	 docker network create $(TEST_DB) >/dev/null && \
	 docker run -d --name $(TEST_DB) --network $(TEST_DB) \
	   -e POSTGRES_USER=webhooks -e POSTGRES_PASSWORD=webhooks -e POSTGRES_DB=webhooks \
	   $(POSTGRES_IMAGE) >/dev/null && \
	 until docker exec $(TEST_DB) pg_isready -q -h 127.0.0.1 -U webhooks -d webhooks; do sleep 0.5; done && \
	 docker run --rm --network $(TEST_DB) -v "$(CURDIR)":/src -w /src -v webhook-platform-gomod:/go/pkg/mod \
	   -e TEST_DATABASE_URL="postgres://webhooks:webhooks@$(TEST_DB):5432/webhooks?sslmode=disable" \
	   $(GO_IMAGE) go test -count=1 -v -run TestJobFencing ./platform/webhook/

fmt: ## Format Go code in a container
	docker run --rm -u $(HOST_UID):$(HOST_GID) -e GOCACHE=/tmp/gocache -v "$(CURDIR)":/src -w /src \
	  $(GO_IMAGE) gofmt -w services platform tools migrations

# --- Thesis -----------------------------------------------------------------

thesis: thesis-diagrams thesis-charts ## Build Serbian and English PDFs into thesis/build/
	$(COMPOSE_THESIS) run --rm thesis make all

thesis-sr: thesis-diagrams thesis-charts ## Build only the Serbian PDF
	$(COMPOSE_THESIS) run --rm thesis make sr

thesis-en: thesis-diagrams thesis-charts ## Build only the English PDF
	$(COMPOSE_THESIS) run --rm thesis make en

thesis-docx: thesis-diagrams thesis-charts ## Best-effort Word export (THESIS_LANG=sr|en)
	$(COMPOSE_THESIS) run --rm thesis make docx THESIS_LANG=$(THESIS_LANG)

thesis-watch: thesis-diagrams thesis-charts ## Rebuild one version on save (THESIS_LANG=sr|en)
	$(COMPOSE_THESIS) run --rm thesis make watch THESIS_LANG=$(THESIS_LANG)

thesis-diagrams: ## Render Mermaid diagrams to PDF and PNG
	$(COMPOSE_THESIS) run --rm mermaid

thesis-charts: ## Render the result charts from experiments/results to PDF and PNG
	$(COMPOSE_THESIS) run --rm --build charts

thesis-image: ## Rebuild the LaTeX toolchain image
	$(COMPOSE_THESIS) build thesis

thesis-shell: ## Open a shell in the LaTeX container
	$(COMPOSE_THESIS) run --rm thesis bash

thesis-clean: ## Remove thesis build output
	$(COMPOSE_THESIS) run --rm thesis make clean

include infra/infra.mk
