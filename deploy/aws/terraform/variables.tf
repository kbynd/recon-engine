variable "project_name" {
  type        = string
  default     = "recon-ledger"
  description = "Prefix used for AWS resource names and tags"
}

variable "environment" {
  type        = string
  default     = "prod"
  description = "Deployment environment (e.g. pilot, staging, prod)"
}

variable "aws_region" {
  type        = string
  default     = "ap-south-1"
  description = "Primary AWS region (must have >= 3 Availability Zones)"
}

variable "vpc_cidr" {
  type        = string
  default     = "10.42.0.0/16"
  description = "VPC CIDR block"
}

variable "tb_replica_count" {
  type        = number
  default     = 6
  description = "TigerBeetle VSR replica count (6 recommended for production HA across 3 AZs; 3 for pilot)"

  validation {
    condition     = contains([3, 6], var.tb_replica_count)
    error_message = "tb_replica_count must be 3 (pilot) or 6 (production HA)."
  }
}

variable "tb_version" {
  type        = string
  default     = "0.16.78"
  description = "TigerBeetle release version (must match tigerbeetle-go client in src/go.mod)"
}

variable "tb_instance_type" {
  type        = string
  default     = "i4i.large"
  description = "EC2 instance type for TigerBeetle replicas (i4i.large = 2 vCPU, 16 GiB ECC RAM, 468 GB local NVMe)"
}

variable "tb_cache_grid" {
  type        = string
  default     = "8GiB"
  description = "TigerBeetle --cache-grid static RAM allocation per replica"
}

variable "tb_ebs_fallback_gb" {
  type        = number
  default     = 100
  description = "Dedicated gp3 EBS volume size (GB) attached when using a non-NVMe instance type (0 if using local NVMe)"
}

variable "engine_image" {
  type        = string
  default     = "ghcr.io/your-org/recon-engine:v1.0.0"
  description = "Container image URI for recon-engine (ECR or GHCR)"
}

variable "engine_desired_count" {
  type        = number
  default     = 3
  description = "Number of HA recon-engine ECS Fargate tasks (spread across 3 AZs)"
}

variable "engine_cpu" {
  type        = number
  default     = 1024
  description = "ECS Fargate vCPU units per recon-engine task (1024 = 1 vCPU)"
}

variable "engine_memory" {
  type        = number
  default     = 2048
  description = "ECS Fargate memory (MiB) per recon-engine task"
}

variable "db_instance_class" {
  type        = string
  default     = "db.t4g.medium"
  description = "RDS PostgreSQL Multi-AZ instance class for OLGP control plane"
}

variable "db_allocated_storage" {
  type        = number
  default     = 100
  description = "RDS PostgreSQL gp3 storage in GB"
}

variable "db_deletion_protection" {
  type        = bool
  default     = true
  description = "Enable RDS deletion protection (set false only for ephemeral dev stacks)"
}

variable "acm_certificate_arn" {
  type        = string
  default     = ""
  description = "Optional ACM certificate ARN to enable HTTPS (443) on the ALB"
}
