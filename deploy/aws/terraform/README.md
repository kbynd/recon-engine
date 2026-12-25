# AWS HA Production Terraform Stack (TigerBeetle VSR + RDS Multi-AZ + ECS Fargate)

Deploys a complete **OLTP (TigerBeetle) + OLGP (PostgreSQL)** HA stack across **3 AWS Availability Zones** following [TigerBeetle's official hardware & operating guidelines](https://docs.tigerbeetle.com/operating/hardware/):

- **VPC:** 3 AZs (public ALB/NAT subnets, private ECS app subnets, isolated private data subnets, least-privilege Security Groups).
- **TigerBeetle VSR Cluster:** `6` replicas (2 per AZ, or `3` for pilot) on dedicated **`i4i.large`** local NVMe instances with ECC RAM, pre-allocated static private ENIs, Amazon Linux 2023 (`io_uring` + `O_DIRECT` on `ext4`), hardened `systemd` unit (`CAP_IPC_LOCK`, `LimitMEMLOCK=infinity`), and SSM-only access (no SSH keys/bastions).
- **RDS PostgreSQL 16 Multi-AZ:** Encrypted `gp3` storage, 14-day PITR backups, credentials stored in AWS Secrets Manager.
- **ECS Fargate `recon-engine`:** 3 HA tasks behind an ALB with `/healthz` checks, `--sync-poll=5s` multi-pod convergence, Secrets Manager injection, and CloudWatch logging.

## Quick Start

```bash
cd deploy/aws/terraform
terraform init

# Pilot (3-node TB):
terraform plan \
  -var="environment=pilot" \
  -var="tb_replica_count=3" \
  -var="engine_image=<your-account>.dkr.ecr.ap-south-1.amazonaws.com/recon-engine:v1.0.0"

# Production HA (6-node TB, default):
terraform apply \
  -var="environment=prod" \
  -var="acm_certificate_arn=arn:aws:acm:ap-south-1:123456789012:certificate/..." \
  -var="engine_image=<your-account>.dkr.ecr.ap-south-1.amazonaws.com/recon-engine:v1.0.0"
```

## Onboard Your First Tenant Live

```bash
ADMIN_KEY="$(aws secretsmanager get-secret-value --secret-id "$(terraform output -raw admin_key_secret_arn)" --query SecretString --output text)"
ENGINE_URL="https://$(terraform output -raw alb_dns_name)"

cd ../../../src
RECON_ADMIN_KEY="$ADMIN_KEY" go run ./cmd/recon-ctl onboard \
  --engine="$ENGINE_URL" \
  --issue-key=prod-primary \
  starter ../configs/starter
```

## Rough Monthly AWS Cost Guide (On-Demand, `ap-south-1` / `us-east-1`)

| Preset | TigerBeetle Nodes | RDS Multi-AZ | ECS Fargate (3 tasks) + ALB/NAT | Est. Monthly |
|---|---|---|---|---|
| **Pilot (`tb_replica_count=3`)** | 3× `i4i.large` (local NVMe) | `db.t4g.medium` Multi-AZ | 3× 1vCPU/2GB + ALB + NAT | **~\$750–\$950/mo** |
| **Production HA (`tb_replica_count=6`)** | 6× `i4i.large` (2 per AZ) | `db.m7g.large` Multi-AZ | 3× 1vCPU/2GB + ALB + 3 NAT | **~\$1,650–\$2,100/mo** |
| **Reserved / Savings Plans (1-yr)** | 6× `i4i.large` (1-yr RI) | `db.m7g.large` RI | Savings Plan | **~\$1,100–\$1,400/mo** |
