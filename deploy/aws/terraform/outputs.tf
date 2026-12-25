output "alb_dns_name" {
  description = "Public ALB DNS name for recon-engine API and /admin UI"
  value       = aws_lb.engine.dns_name
}

output "tigerbeetle_addresses" {
  description = "Ordered TigerBeetle VSR replica private addresses"
  value       = local.tb_addresses_csv
}

output "tigerbeetle_instance_ids" {
  description = "EC2 instance IDs for SSM access (aws ssm start-session --target <id>)"
  value       = aws_instance.tb[*].id
}

output "rds_endpoint" {
  description = "RDS PostgreSQL Multi-AZ endpoint (OLGP control plane)"
  value       = aws_db_instance.postgres.endpoint
}

output "admin_key_secret_arn" {
  description = "Secrets Manager ARN containing RECON_ADMIN_KEY"
  value       = aws_secretsmanager_secret.admin_key.arn
}

output "database_url_secret_arn" {
  description = "Secrets Manager ARN containing DATABASE_URL"
  value       = aws_secretsmanager_secret.database_url.arn
}
