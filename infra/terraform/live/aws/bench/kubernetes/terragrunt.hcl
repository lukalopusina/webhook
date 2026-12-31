# Hosts for the Kubernetes variant: a k3s server and three agents that run
# only the Go platform services (deploy/kubernetes/). PostgreSQL, NATS, the
# simulator, the load generator and observability stay on the compose/ hosts,
# so both variants are measured against the same shared hosts.

include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "${get_parent_terragrunt_dir("root")}/modules//compute"
}

dependency "network" {
  config_path = "../network"

  mock_outputs = {
    subnet_id         = "subnet-00000000000000000"
    availability_zone = "eu-central-1a"
    security_group_id = "sg-00000000000000000"
  }
  mock_outputs_allowed_terraform_commands = ["init", "validate", "plan"]
}

inputs = {
  variant           = "kubernetes"
  subnet_id         = dependency.network.outputs.subnet_id
  availability_zone = dependency.network.outputs.availability_zone
  security_group_id = dependency.network.outputs.security_group_id
  ssh_public_key    = file("${get_parent_terragrunt_dir("root")}/../.secrets/id_ed25519.pub")

  instances = {
    # Control plane only; tainted so that no workload pods land on it.
    k8s-server = { instance_type = "m7g.large" }
    # 8 vCPUs and 16 GiB each: three nodes give 24 vCPUs for platform pods.
    k8s-node-1 = { instance_type = "c7g.2xlarge" }
    k8s-node-2 = { instance_type = "c7g.2xlarge" }
    k8s-node-3 = { instance_type = "c7g.2xlarge" }
  }
}
