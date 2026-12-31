# --- AWS benchmark environment (optional) ------------------------------------
# Included from the Makefile. OpenTofu + Terragrunt create the network, ECR
# and one EC2 instance per role; Ansible runs the Compose stack split across
# them. See infra/README.md. Tools run in the infra toolbox image;
# INFRA_LOCAL=1 uses locally installed tofu, terragrunt, ansible and aws.

AWS_PROFILE ?= lukalopusina
AWS_REGION  ?= eu-central-1
INFRA_ENV   ?= bench
export AWS_PROFILE AWS_REGION INFRA_ENV

INFRA_LIVE  := infra/terraform/live/aws/$(INFRA_ENV)
INFRA_KEY   := infra/.secrets/id_ed25519
INFRA_IMAGE := webhook-platform/infra:local
IMAGE_TAG   ?= $(shell git describe --always --dirty 2>/dev/null || echo latest)
ROLE        ?= platform
# infra-deploy: replica counts and extra variables, e.g.
#   SCALE="delivery-worker=8" VARS="ISOLATION_MODE=fair TRACE_SAMPLE_RATIO=0.1"
SCALE       ?=
VARS        ?=

INFRA_DOCKER = docker run --rm -i $(1) \
  -v "$(CURDIR)":"$(CURDIR)" -w "$(CURDIR)" \
  -v "$(HOME)/.aws":/root/.aws:ro \
  -v webhook-platform-infra-cache:/root/.cache \
  -e AWS_PROFILE -e AWS_REGION -e INFRA_ENV -e OPERATOR_CIDR -e ANSIBLE_CONFIG -e TG_NON_INTERACTIVE \
  $(INFRA_IMAGE)
INFRA_TTY := $(shell [ -t 0 ] && echo -t)
ifdef INFRA_LOCAL
INFRA_RUN  :=
INFRA_TERM :=
else
INFRA_RUN  = $(call INFRA_DOCKER)
INFRA_TERM = $(call INFRA_DOCKER,$(INFRA_TTY) $(INFRA_PORTS) $(INFRA_ENVS))
endif

# Settings of the experiment runners (lines VAR=${VAR:-default}); those set
# on the make command line are passed into the toolbox.
EXP_SETTINGS = $(shell sed -n 's/^\([A-Z][A-Z0-9_]*\)=\$${\1:-.*/\1/p' experiments/*/run.sh | sort -u)

# The SSH rule follows the operator's current public IP; after it changes,
# run make infra-up again. run --backend-bootstrap creates the S3 state bucket.
TG = OPERATOR_CIDR="$${OPERATOR_CIDR:-$$(curl -fsS https://checkip.amazonaws.com)/32}" $(INFRA_TERM) terragrunt
ANSIBLE = ANSIBLE_CONFIG="$(CURDIR)/infra/ansible/ansible.cfg" $(INFRA_TERM) ansible-playbook
INFRA_SSH = ssh -i $(INFRA_KEY) -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR
# Extra variables for the playbooks, as JSON.
DEPLOY_VARS = {"stage": "$(STAGE)", "image_tag": "$(IMAGE_TAG)", "repo_root": "$(CURDIR)", "scale": "$(SCALE)", "compose_env": "$(VARS)", "platform_target": "$(1)"}
K6_ENV      = {"RATE": "$(RATE)", "DURATION": "$(DURATION)", "HOLD": "$(HOLD)", "MAX_VUS": "$(MAX_VUS)", "MERCHANTS": "$(MERCHANTS)"}
LOAD_VARS   = {"repo_root": "$(CURDIR)", "scenario": "$(SCENARIO)", "k6_env": $(K6_ENV)}
# Shell snippet: sets $reg to this account's ECR registry.
ECR_REGISTRY_SH = acct="$$($(INFRA_RUN) aws sts get-caller-identity --query Account --output text)" && \
  reg="$$acct.dkr.ecr.$(AWS_REGION).amazonaws.com"

.PHONY: infra-image infra-plan infra-up infra-down infra-output infra-push infra-deploy \
        infra-seed infra-load infra-experiment infra-stack-down infra-ssh infra-tunnel infra-stop infra-start \
        infra-k8s-up infra-k8s-down infra-k8s-deploy infra-k8s-kubeconfig infra-k8s-experiment

infra-image: ## AWS: build the infra toolbox image (OpenTofu, Terragrunt, Ansible, AWS CLI)
	@$(if $(INFRA_LOCAL),true,docker build -q -t $(INFRA_IMAGE) infra >/dev/null)

$(INFRA_KEY):
	@mkdir -p $(dir $@)
	ssh-keygen -q -t ed25519 -N '' -C webhook-platform-$(INFRA_ENV) -f $@

# The kubernetes unit has its own targets (infra-k8s-*).
infra-plan: infra-image $(INFRA_KEY) ## AWS: show planned changes to network, ECR and instances
	$(TG) run --backend-bootstrap --all --filter '!kubernetes' --working-dir $(INFRA_LIVE) -- plan

infra-up: infra-image $(INFRA_KEY) ## AWS: create or update network, ECR and instances
	$(TG) run --backend-bootstrap --all --filter '!kubernetes' --working-dir $(INFRA_LIVE) -- apply

infra-down: infra-image ## AWS: destroy instances and network (ALL=1 also deletes ECR and its images)
ifdef ALL
	$(TG) run --backend-bootstrap --all --working-dir $(INFRA_LIVE) -- destroy
else
	$(TG) run --backend-bootstrap --working-dir $(INFRA_LIVE)/kubernetes -- destroy
	$(TG) run --backend-bootstrap --working-dir $(INFRA_LIVE)/compose -- destroy
	$(TG) run --backend-bootstrap --working-dir $(INFRA_LIVE)/network -- destroy
endif

infra-output: infra-image ## AWS: list instances with their IPs
	$(TG) run --backend-bootstrap --working-dir $(INFRA_LIVE)/compose -- output instances

infra-push: infra-image ## AWS: build arm64 images and push them to ECR as IMAGE_TAG (default: git commit)
	@$(ECR_REGISTRY_SH) && \
	 $(INFRA_RUN) aws ecr get-login-password --region $(AWS_REGION) | docker login --username AWS --password-stdin $$reg && \
	 docker buildx build --platform linux/arm64 -f deploy/docker/go.Dockerfile -t $$reg/webhook-platform/go:$(IMAGE_TAG) --push . && \
	 docker buildx build --platform linux/arm64 -t $$reg/webhook-platform/web:$(IMAGE_TAG) --push web

infra-deploy: infra-image ## AWS: provision hosts and start a stage, e.g. make infra-deploy STAGE=stage3-outbox
	@echo "Deploying $(STAGE) with images tagged $(IMAGE_TAG)"
	@$(ECR_REGISTRY_SH) && \
	 $(ANSIBLE) infra/ansible/playbooks/compose.yml -e '$(call DEPLOY_VARS,compose)' -e ecr_registry=$$reg

infra-seed: infra-image ## AWS: create demo merchants with simulator receivers (SEED_MERCHANTS=n for more, SEED_ENDPOINTS=n each)
	$(ANSIBLE) infra/ansible/playbooks/seed.yml -e '{"repo_root": "$(CURDIR)", "seed_merchants": "$(SEED_MERCHANTS)", "seed_endpoints": "$(SEED_ENDPOINTS)"}'

infra-load: infra-image ## AWS: run a k6 scenario from the load host, e.g. make infra-load SCENARIO=baseline RATE=200
	@test -f load/scenarios/$(SCENARIO).js || { echo "Unknown SCENARIO \"$(SCENARIO)\". Available:" \
	  $$(ls load/scenarios | sed 's/\.js$$//'); exit 1; }
	$(ANSIBLE) infra/ansible/playbooks/load.yml -e '$(LOAD_VARS)'

infra-experiment: INFRA_ENVS = $(foreach v,$(EXP_SETTINGS),-e $(v))
infra-experiment: infra-image $(INFRA_KEY) ## AWS: run an experiment against the deployed stage, e.g. make infra-experiment NAME=scaling REPS=3
	@test -x experiments/$(NAME)/run.sh || { echo "Unknown NAME \"$(NAME)\". Available: $(EXPERIMENTS)"; exit 1; }
	$(INFRA_TERM) env EXP_TARGET=aws experiments/$(NAME)/run.sh

infra-stack-down: infra-image ## AWS: stop all containers, keep instances (VOLUMES=1 also deletes data)
	$(ANSIBLE) infra/ansible/playbooks/compose-down.yml -e '{"repo_root": "$(CURDIR)", "volumes": $(if $(VOLUMES),true,false)}'

infra-ssh: infra-image $(INFRA_KEY) ## AWS: open a shell on one instance, e.g. make infra-ssh ROLE=db
	$(INFRA_TERM) sh -c '$(INFRA_SSH) ubuntu@$$(infra/scripts/instance.sh $(ROLE) public-ip)'

# Same local ports as `make demo`, so stop the local stack first.
TUNNEL_PORTS := 13000 13001 18428 19428 20428 15432
TUNNEL_BIND   = $(if $(INFRA_LOCAL),127.0.0.1,0.0.0.0)
infra-tunnel: INFRA_PORTS = $(foreach p,$(TUNNEL_PORTS),-p 127.0.0.1:$(p):$(p))
infra-tunnel: infra-image $(INFRA_KEY) ## AWS: forward Grafana, web, Victoria* and PostgreSQL to localhost
	@echo "  Simulation UI      http://localhost:13000"
	@echo "  Grafana            http://localhost:13001"
	@echo "  VictoriaMetrics    http://localhost:18428/vmui"
	@echo "  VictoriaLogs       http://localhost:19428/select/vmui"
	@echo "  VictoriaTraces     http://localhost:20428/select/vmui"
	@echo "  PostgreSQL         localhost:15432 (webhooks/webhooks)"
	@echo "  Ctrl-C closes the tunnel."
	@$(INFRA_TERM) sh -c 'set -e; \
	  obs=$$(infra/scripts/instance.sh obs public-ip); obs_ip=$$(infra/scripts/instance.sh obs private-ip); \
	  db_ip=$$(infra/scripts/instance.sh db private-ip); \
	  exec $(INFRA_SSH) -N -o ExitOnForwardFailure=yes \
	    -L $(TUNNEL_BIND):13000:127.0.0.1:13000 -L $(TUNNEL_BIND):13001:127.0.0.1:13001 \
	    -L $(TUNNEL_BIND):18428:$$obs_ip:8428 -L $(TUNNEL_BIND):19428:$$obs_ip:9428 \
	    -L $(TUNNEL_BIND):20428:$$obs_ip:10428 -L $(TUNNEL_BIND):15432:$$db_ip:5432 ubuntu@$$obs'

infra-stop: infra-image ## AWS: stop one instance to save cost, e.g. make infra-stop ROLE=nats (stage 1 does not use it)
	$(INFRA_RUN) sh -c 'aws ec2 stop-instances --output text --instance-ids $$(infra/scripts/instance.sh $(ROLE) id running)'

infra-start: infra-image ## AWS: start a stopped instance again, e.g. make infra-start ROLE=nats
	$(INFRA_RUN) sh -c 'id=$$(infra/scripts/instance.sh $(ROLE) id stopped) && \
	  aws ec2 start-instances --output text --instance-ids $$id && aws ec2 wait instance-running --instance-ids $$id'

# --- Kubernetes variant (k3s) ----------------------------------------------
# A k3s server and three agents (live/aws/bench/kubernetes) run the platform
# services; the compose hosts other than platform stay shared. Stop the
# compose platform host first: make infra-stop ROLE=platform.

infra-k8s-up: infra-image $(INFRA_KEY) ## AWS: create the k3s server and nodes
	$(TG) run --backend-bootstrap --working-dir $(INFRA_LIVE)/kubernetes -- apply -auto-approve

infra-k8s-down: infra-image ## AWS: destroy the k3s server and nodes
	$(TG) run --backend-bootstrap --working-dir $(INFRA_LIVE)/kubernetes -- destroy -auto-approve

infra-k8s-deploy: infra-image ## AWS: shared hosts, k3s and the Helm chart for a stage, e.g. make infra-k8s-deploy STAGE=stage6-scaling
	@echo "Deploying $(STAGE) on k3s with images tagged $(IMAGE_TAG)"
	@$(ECR_REGISTRY_SH) && \
	 $(ANSIBLE) infra/ansible/playbooks/k8s.yml -e '$(call DEPLOY_VARS,kubernetes)' -e ecr_registry=$$reg

infra-k8s-experiment: INFRA_ENVS = $(foreach v,$(EXP_SETTINGS),-e $(v))
infra-k8s-experiment: infra-image $(INFRA_KEY) ## AWS: run an experiment against the k3s deployment, e.g. make infra-k8s-experiment NAME=scaling
	@test -x experiments/$(NAME)/run.sh || { echo "Unknown NAME \"$(NAME)\". Available: $(EXPERIMENTS)"; exit 1; }
	$(INFRA_TERM) env EXP_TARGET=k8s experiments/$(NAME)/run.sh

# kubectl and helm from this machine: the API server is reached through an
# SSH tunnel to the k3s server, so it needs no public port.
K8S_KUBECONFIG := infra/.secrets/kubeconfig
infra-k8s-kubeconfig: INFRA_PORTS = -p 127.0.0.1:16443:16443
infra-k8s-kubeconfig: infra-image $(INFRA_KEY) ## AWS: write infra/.secrets/kubeconfig and hold a tunnel to the k3s API
	@$(INFRA_RUN) sh -c '$(INFRA_SSH) ubuntu@$$(infra/scripts/instance.sh k8s-server public-ip) sudo cat /etc/rancher/k3s/k3s.yaml' | \
	  sed 's#https://127.0.0.1:6443#https://127.0.0.1:16443#' >$(K8S_KUBECONFIG) && chmod 600 $(K8S_KUBECONFIG)
	@echo "  KUBECONFIG=$(K8S_KUBECONFIG) kubectl get pods -n webhook-platform"
	@echo "  Ctrl-C closes the tunnel."
	@$(INFRA_TERM) sh -c 'exec $(INFRA_SSH) -N -o ExitOnForwardFailure=yes \
	  -L $(TUNNEL_BIND):16443:127.0.0.1:6443 ubuntu@$$(infra/scripts/instance.sh k8s-server public-ip)'
