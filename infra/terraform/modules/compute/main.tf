# One EC2 instance per role (platform, db, nats, ...), tagged with Role so the
# Ansible inventory can group them. Roles that hold state (db, nats) get a
# separate gp3 data volume, mounted by Ansible as Docker's data root.

locals {
  prefix = "${var.name}-${var.variant}"

  data_volumes = { for role, spec in var.instances : role => spec.data_volume if spec.data_volume != null }
}

data "aws_ami" "ubuntu" {
  most_recent = true
  owners      = ["099720109477"] # Canonical

  filter {
    name   = "name"
    values = ["ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-${var.architecture}-server-*"]
  }

  filter {
    name   = "virtualization-type"
    values = ["hvm"]
  }
}

resource "aws_key_pair" "this" {
  key_name   = local.prefix
  public_key = var.ssh_public_key
}

# Cluster placement keeps all hosts close together: low, stable latency
# between them. Large mixed fleets can hit InsufficientInstanceCapacity;
# set placement_group = false then.
resource "aws_placement_group" "this" {
  count = var.placement_group ? 1 : 0

  name     = local.prefix
  strategy = "cluster"
}

data "aws_iam_policy_document" "assume_ec2" {
  statement {
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

# Pull images from ECR; Session Manager as a fallback when SSH is blocked.
resource "aws_iam_role" "this" {
  name               = local.prefix
  assume_role_policy = data.aws_iam_policy_document.assume_ec2.json
}

resource "aws_iam_role_policy_attachment" "this" {
  for_each = toset([
    "arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly",
    "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore",
  ])

  role       = aws_iam_role.this.name
  policy_arn = each.value
}

resource "aws_iam_instance_profile" "this" {
  name = local.prefix
  role = aws_iam_role.this.name
}

resource "aws_ebs_volume" "data" {
  for_each = local.data_volumes

  availability_zone = var.availability_zone
  type              = "gp3"
  size              = each.value.size
  iops              = each.value.iops
  throughput        = each.value.throughput
  encrypted         = true

  tags = {
    Name    = "${local.prefix}-${each.key}-data"
    Role    = each.key
    Variant = var.variant
  }
}

resource "aws_instance" "this" {
  for_each = var.instances

  ami                    = data.aws_ami.ubuntu.id
  instance_type          = each.value.instance_type
  availability_zone      = var.availability_zone
  subnet_id              = var.subnet_id
  vpc_security_group_ids = [var.security_group_id]
  key_name               = aws_key_pair.this.key_name
  iam_instance_profile   = aws_iam_instance_profile.this.name
  placement_group        = var.placement_group ? aws_placement_group.this[0].id : null
  ebs_optimized          = true

  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = each.value.root_volume_size
    encrypted   = true
  }

  tags = merge(
    {
      Name    = "${local.prefix}-${each.key}"
      Role    = each.key
      Variant = var.variant
    },
    # Lets Ansible find the volume's NVMe device by its serial (the volume ID).
    contains(keys(local.data_volumes), each.key) ? { DataVolume = aws_ebs_volume.data[each.key].id } : {},
  )

  lifecycle {
    ignore_changes = [ami]
  }
}

resource "aws_volume_attachment" "data" {
  for_each = local.data_volumes

  device_name = "/dev/sdf"
  volume_id   = aws_ebs_volume.data[each.key].id
  instance_id = aws_instance.this[each.key].id
}
