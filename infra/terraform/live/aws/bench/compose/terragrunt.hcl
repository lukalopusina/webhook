# Hosts for the Docker Compose variant: each role runs its part of
# deploy/compose/ (infra/ansible/playbooks/compose.yml). A kubernetes/ unit
# can sit next to this one later, reusing the network and the db host layout.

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
  variant           = "compose"
  subnet_id         = dependency.network.outputs.subnet_id
  availability_zone = dependency.network.outputs.availability_zone
  security_group_id = dependency.network.outputs.security_group_id
  ssh_public_key    = file("${get_parent_terragrunt_dir("root")}/../.secrets/id_ed25519.pub")

  # Graviton, no burstable types: CPU credits would distort benchmark results.
  instances = {
    # API, dispatchers, relay; 16 vCPUs for the scaling experiment (up to 16 dispatchers).
    platform = { instance_type = "c7g.4xlarge" }
    db = {
      instance_type = get_env("BENCH_DB_TYPE", "m7g.xlarge") # e.g. make infra-up INFRA_ENVS="-e BENCH_DB_TYPE=m7g.2xlarge"
      data_volume   = { size = 100, iops = 6000, throughput = 250 }
    }
    nats = {
      instance_type = "m7g.large"
      data_volume   = { size = 50, iops = 3000, throughput = 250 }
    }
    simulator = { instance_type = "c7g.xlarge" }
    load      = { instance_type = "c7g.xlarge" }
    obs       = { instance_type = "m7g.xlarge", root_volume_size = 100 }
  }
}
