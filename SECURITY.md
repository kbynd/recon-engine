# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability (authentication bypass, tenant isolation escape, SQL injection, secret leakage, or double-entry invariant bypass), **please do not open a public GitHub issue**.

Instead, report it privately via GitHub Security Advisories (**Security → Advisories → Report a vulnerability**) on this repository. Include:
- Affected component (`src/pkg/auth`, `src/pkg/tenant`, `deploy/`, etc.)
- Minimal reproduction steps or failing Go test case
- Potential impact

We will acknowledge reports within 72 hours and coordinate a fix before public disclosure.

## Production Security Hardening Checklist

1. **Fail-Closed Auth:** Always set `--admin-key` / `RECON_ADMIN_KEY` (32+ byte random secret) in production. `recon-engine` refuses to start against real Postgres or TigerBeetle without an admin key unless `--dev-no-auth` is explicitly passed.
2. **Scoped Tenant API Keys:** Issue per-tenant keys (`POST /v1/admin/tenants/{t}/keys`). Plaintext `rcn_...` secrets are returned once; only SHA-256 hashes are persisted.
3. **Private TigerBeetle Networking:** TigerBeetle speaks an unauthenticated binary protocol — always deploy replicas in isolated private subnets with Security Groups permitting TCP `3000` **only** from sibling TB replicas and `recon-engine`.
4. **TLS & PostgreSQL Encryption:** Terminate TLS at your Ingress/ALB and require `sslmode=require` on `DATABASE_URL`.
5. **Immutable Audit Trail:** Monitor `GET /v1/admin/audit` (backed by `admin_audit_log`) for all tenant onboarding, key issuance/revocation, and config activation events.
