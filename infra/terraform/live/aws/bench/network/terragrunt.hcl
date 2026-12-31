include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "${get_parent_terragrunt_dir("root")}/modules//network"
}

inputs = {
  # Set by the make infra-* targets to the operator's current public IP.
  operator_cidr = get_env("OPERATOR_CIDR", "")
}
