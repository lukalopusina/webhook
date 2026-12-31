# syntax=docker/dockerfile:1
# Toolbox for infra/: OpenTofu, Terragrunt, Ansible (amazon.aws), AWS CLI.
# Built and run by the make infra-* targets; INFRA_LOCAL=1 uses local tools instead.

FROM python:3.13-slim
ARG TARGETARCH
ARG TOFU_VERSION=1.13.1
ARG TERRAGRUNT_VERSION=1.0.2
ARG ANSIBLE_CORE_VERSION=2.22.1

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl unzip openssh-client git bsdextrautils && \
    rm -rf /var/lib/apt/lists/*

RUN curl -fsSL -o /tmp/tofu.zip \
      https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_linux_${TARGETARCH}.zip && \
    unzip -q /tmp/tofu.zip tofu -d /usr/local/bin && rm /tmp/tofu.zip && \
    curl -fsSL -o /usr/local/bin/terragrunt \
      https://github.com/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/terragrunt_linux_${TARGETARCH} && \
    chmod +x /usr/local/bin/terragrunt

RUN case "${TARGETARCH}" in arm64) arch=aarch64 ;; *) arch=x86_64 ;; esac && \
    curl -fsSL -o /tmp/awscli.zip https://awscli.amazonaws.com/awscli-exe-linux-${arch}.zip && \
    unzip -q /tmp/awscli.zip -d /tmp && /tmp/aws/install && rm -rf /tmp/aws /tmp/awscli.zip

COPY ansible/requirements.yml /tmp/requirements.yml
RUN pip install --no-cache-dir ansible-core==${ANSIBLE_CORE_VERSION} boto3 && \
    ansible-galaxy collection install -r /tmp/requirements.yml -p /usr/share/ansible/collections

ENV TG_TF_PATH=tofu \
    TF_PLUGIN_CACHE_DIR=/root/.cache/tofu-plugins
RUN mkdir -p ${TF_PLUGIN_CACHE_DIR}
