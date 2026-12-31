include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "${get_parent_terragrunt_dir("root")}/modules//ecr"
}

inputs = {
  repositories = ["webhook-platform/go", "webhook-platform/web"]
}
