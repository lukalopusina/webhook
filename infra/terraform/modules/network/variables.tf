variable "name" {
  description = "Name prefix for every resource"
  type        = string
}

variable "vpc_cidr" {
  description = "VPC address range; the subnet is its first /24"
  type        = string
  default     = "10.40.0.0/16"
}

variable "availability_zone" {
  description = "Zone of the subnet (all hosts share it); the region's first zone if null"
  type        = string
  default     = null
}

variable "operator_cidr" {
  description = "Address range allowed to connect over SSH, normally the operator's public IP as /32"
  type        = string

  validation {
    condition     = can(cidrnetmask(var.operator_cidr))
    error_message = "operator_cidr must be a CIDR such as 203.0.113.7/32. The make infra-* targets set OPERATOR_CIDR from checkip.amazonaws.com."
  }
}
