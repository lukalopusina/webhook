variable "repositories" {
  description = "Repository names"
  type        = list(string)
}

variable "keep_images" {
  description = "Images kept per repository; older ones expire"
  type        = number
  default     = 20
}

variable "force_delete" {
  description = "Allow destroying repositories that still contain images"
  type        = bool
  default     = true
}
