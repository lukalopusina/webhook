#!/bin/sh
# Prints one attribute of the benchmark instance with the given role.
#   usage: instance.sh <role> <public-ip|private-ip|id> [state]   (state: running)
# Roles k8s-* belong to the kubernetes variant, the rest to compose (the
# shared hosts); INFRA_VARIANT overrides it.
set -eu

role=$1
case $role in
  k8s-*) variant=${INFRA_VARIANT:-kubernetes} ;;
  *) variant=${INFRA_VARIANT:-compose} ;;
esac
case $2 in
  public-ip) field=PublicIpAddress ;;
  private-ip) field=PrivateIpAddress ;;
  id) field=InstanceId ;;
  *) echo "unknown attribute: $2" >&2; exit 2 ;;
esac
state=${3:-running}

value=$(aws ec2 describe-instances \
  --filters "Name=tag:Project,Values=webhook-platform" \
            "Name=tag:Environment,Values=${INFRA_ENV:-bench}" \
            "Name=tag:Variant,Values=$variant" \
            "Name=tag:Role,Values=$role" \
            "Name=instance-state-name,Values=$state" \
  --query "Reservations[].Instances[].$field" --output text)

if [ -z "$value" ] || [ "$value" = "None" ]; then
  echo "no $state instance with role $role" >&2
  exit 1
fi
echo "$value"
