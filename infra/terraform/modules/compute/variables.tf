variable "name" {
  description = "Name prefix, e.g. webhook-platform-bench"
  type        = string
}

variable "variant" {
  description = "Deployment variant these hosts serve (compose now, kubernetes later); tagged as Variant"
  type        = string
}

variable "subnet_id" {
  type = string
}

variable "availability_zone" {
  description = "Zone of subnet_id; data volumes are created there"
  type        = string
}

variable "security_group_id" {
  type = string
}

variable "ssh_public_key" {
  description = "OpenSSH public key installed for the ubuntu user"
  type        = string
}

variable "architecture" {
  description = "Ubuntu AMI architecture; must match the instance types (arm64 for Graviton)"
  type        = string
  default     = "arm64"
}

variable "placement_group" {
  description = "Launch all instances into one cluster placement group"
  type        = bool
  default     = true
}

variable "instances" {
  description = "Instance per role: type, root volume size (GiB), optional gp3 data volume"
  type = map(object({
    instance_type    = string
    root_volume_size = optional(number, 30)
    data_volume = optional(object({
      size       = number
      iops       = optional(number, 3000)
      throughput = optional(number, 125)
    }))
  }))
}
