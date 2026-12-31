# Shared by every unit under live/: S3 state (created by Terragrunt on first
# use, locked with an S3 lock file), the AWS provider, and common tags.
# AWS_PROFILE selects the credentials (default lukalopusina).

locals {
  region_vars = read_terragrunt_config(find_in_parent_folders("region.hcl"))
  env_vars    = read_terragrunt_config(find_in_parent_folders("env.hcl"))

  project     = "webhook-platform"
  aws_region  = local.region_vars.locals.aws_region
  environment = local.env_vars.locals.environment
  aws_profile = get_env("AWS_PROFILE", "lukalopusina")
}

remote_state {
  backend = "s3"
  generate = {
    path      = "backend.tf"
    if_exists = "overwrite_terragrunt"
  }
  config = {
    bucket       = "${local.project}-tofu-state-${get_aws_account_id()}"
    key          = "${path_relative_to_include()}/tofu.tfstate"
    region       = local.aws_region
    profile      = local.aws_profile
    encrypt      = true
    use_lockfile = true
  }
}

generate "provider" {
  path      = "provider.tf"
  if_exists = "overwrite_terragrunt"
  contents  = <<-EOF
    provider "aws" {
      region  = "${local.aws_region}"
      profile = "${local.aws_profile}"

      default_tags {
        tags = {
          Project     = "${local.project}"
          Environment = "${local.environment}"
          ManagedBy   = "opentofu"
        }
      }
    }
  EOF
}

inputs = {
  name = "${local.project}-${local.environment}"
}
