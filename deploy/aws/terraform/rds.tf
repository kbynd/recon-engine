# Amazon RDS PostgreSQL 16 Multi-AZ (OLGP Control Plane + Event Log)

resource "random_password" "db_password" {
  length  = 32
  special = false
}

resource "aws_db_subnet_group" "rds" {
  name       = "${local.name_prefix}-rds-subnets"
  subnet_ids = aws_subnet.data[*].id
  tags       = { Name = "${local.name_prefix}-rds-subnets" }
}

resource "aws_db_instance" "postgres" {
  identifier              = "${local.name_prefix}-postgres"
  engine                  = "postgres"
  engine_version          = "16.4"
  instance_class          = var.db_instance_class
  allocated_storage       = var.db_allocated_storage
  max_allocated_storage   = var.db_allocated_storage * 4
  storage_type            = "gp3"
  storage_encrypted       = true
  multi_az                = true
  db_name                 = "recon"
  username                = "recon"
  password                = random_password.db_password.result
  db_subnet_group_name    = aws_db_subnet_group.rds.name
  vpc_security_group_ids  = [aws_security_group.rds.id]
  backup_retention_period = 14
  deletion_protection     = var.db_deletion_protection
  skip_final_snapshot     = !var.db_deletion_protection
  final_snapshot_identifier = var.db_deletion_protection ? "${local.name_prefix}-final-snap" : null
  auto_minor_version_upgrade = true
}

resource "aws_secretsmanager_secret" "database_url" {
  name_prefix = "${local.name_prefix}-database-url-"
  description = "PostgreSQL connection string for recon-engine"
}

resource "aws_secretsmanager_secret_version" "database_url" {
  secret_id     = aws_secretsmanager_secret.database_url.id
  secret_string = "postgres://recon:${random_password.db_password.result}@${aws_db_instance.postgres.endpoint}/recon?sslmode=require"
}
