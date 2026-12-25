# TigerBeetle HA VSR Cluster on Dedicated EC2 Instances (2 per AZ across 3 AZs for 6-node)

data "aws_ami" "al2023" {
  most_recent = true
  owners      = ["amazon"]

  filter {
    name   = "name"
    values = ["al2023-ami-2023.*-x86_64"]
  }
  filter {
    name   = "virtualization-type"
    values = ["hvm"]
  }
}

# Pre-allocate deterministic static private ENIs across the 3 AZ data subnets
# so every replica receives the exact same ordered --addresses list at boot.
resource "aws_network_interface" "tb" {
  count           = var.tb_replica_count
  subnet_id       = aws_subnet.data[count.index % 3].id
  security_groups = [aws_security_group.tigerbeetle.id]
  tags            = { Name = "${local.name_prefix}-tb-eni-${count.index}" }
}

locals {
  tb_addresses_list = [for eni in aws_network_interface.tb : "${eni.private_ip}:3000"]
  tb_addresses_csv  = join(",", local.tb_addresses_list)
}

# SSM-enabled IAM Role for TigerBeetle EC2 nodes (zero SSH keys / bastion needed)
resource "aws_iam_role" "tb_node" {
  name = "${local.name_prefix}-tb-node-role"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "tb_ssm" {
  role       = aws_iam_role.tb_node.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_instance_profile" "tb_node" {
  name = "${local.name_prefix}-tb-node-profile"
  role = aws_iam_role.tb_node.name
}

resource "aws_instance" "tb" {
  count                = var.tb_replica_count
  ami                  = data.aws_ami.al2023.id
  instance_type        = var.tb_instance_type
  iam_instance_profile = aws_iam_instance_profile.tb_node.name
  ebs_optimized        = true

  network_interface {
    network_interface_id = aws_network_interface.tb[count.index].id
    device_index         = 0
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = 30
    encrypted   = true
  }

  metadata_options {
    http_tokens = "required" # IMDSv2 enforced
  }

  user_data = templatefile("${path.module}/templates/tb_userdata.sh.tftpl", {
    tb_version       = var.tb_version
    tb_replica_index = count.index
    tb_replica_count = var.tb_replica_count
    tb_addresses_csv = local.tb_addresses_csv
    tb_cache_grid    = var.tb_cache_grid
  })

  lifecycle {
    # Prevent accidental destruction of live ledger datafiles during plan/apply.
    ignore_changes = [ami, user_data]
  }

  tags = {
    Name           = "${local.name_prefix}-tb-${count.index}"
    ReplicaIndex   = tostring(count.index)
    Role           = "tigerbeetle"
  }
}
