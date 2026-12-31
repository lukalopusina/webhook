output "instances" {
  value = {
    for role, instance in aws_instance.this : role => {
      id            = instance.id
      instance_type = instance.instance_type
      public_ip     = instance.public_ip
      private_ip    = instance.private_ip
    }
  }
}

output "ssh_user" {
  value = "ubuntu"
}
