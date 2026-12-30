# Running 6-Node TigerBeetle on AWS: Kill-9 Quorum Drills, Quiesced Backups, and Deterministic DR Replay

Running a single TigerBeetle binary on a laptop takes 30 seconds. Running TigerBeetle in production on AWS — with real High Availability, safe backups, zero-drift legacy migrations, and a tested Disaster Recovery failover — requires respecting how TigerBeetle actually works under the hood.

In this final post of the series, we walk through the exact AWS HA Terraform stack ([`deploy/aws/terraform/`](../../deploy/aws/terraform/)), the 6-node Kubernetes overlay ([`deploy/k8s/overlays/prod-6node/`](../../deploy/k8s/overlays/prod-6node/)), our idempotent cutover migration CLI (`recon-ctl migrate`), and the live **3-node `kill -9` + cold DR replay chaos drill** you can run on your own machine today.

---

## 1. Why 6 Replicas Across 3 AWS Availability Zones?

TigerBeetle uses **Viewstamped Replication (VSR)** for strict serializability without split-brain.

- A **3-replica cluster** (1 per AZ) survives 1 failure — fine for staging or a pilot, **but leaves zero fault tolerance during planned maintenance** (patching a kernel or taking a backup).
- A **6-replica cluster** (2 per AZ across 3 AZs) is TigerBeetle's official production recommendation:
  - Survives the **complete loss of an entire AZ (2 replicas)** while maintaining 4/6 quorum for primary election.
  - Lets you cleanly take **1 replica offline for maintenance or backup** while still tolerating an unexpected failure on another node.

### Hardware & AWS Terraform Setup (`deploy/aws/terraform/`)
Following [TigerBeetle's official hardware guidelines](https://docs.tigerbeetle.com/operating/hardware/):
- **Instance type:** `i4i.large` (2 vCPU, 16 GiB ECC RAM, 468 GB local NVMe — TigerBeetle only needs 1 core + 1 core for the OS, ECC RAM is mandatory, and local NVMe avoids EBS tail latency).
- **Pre-allocated static private ENIs:** In [`tigerbeetle.tf`](../../deploy/aws/terraform/tigerbeetle.tf), Terraform creates all 6 private ENIs across the 3 isolated data subnets *before* launching EC2, so every replica boots with the exact same deterministic `--addresses=ip0:3000,...,ip5:3000` list.
- **Filesystem & `systemd`:** Amazon Linux 2023 (kernel `>= 6.1` for `io_uring` + `O_DIRECT`), `ext4` on the NVMe volume, hardened `systemd` unit with `AmbientCapabilities=CAP_IPC_LOCK` and `LimitMEMLOCK=infinity`, and SSM-only access (no SSH keys or bastions).
- **Security Groups:** TCP `3000` is strictly restricted to sibling TigerBeetle replicas (VSR) and the `recon-engine` ECS Fargate security group.
- **OLGP Control Plane:** Amazon RDS PostgreSQL 16 Multi-AZ (encrypted `gp3`, 14-day PITR) + 3-task ECS Fargate `recon-engine` behind an HTTPS ALB with `--sync-poll=5s`.

---

## 2. Why You NEVER Snapshot a Live TigerBeetle Datafile

TigerBeetle writes directly to its single fixed-size datafile via `io_uring` + `O_DIRECT`, bypassing the OS page cache. Taking an EBS snapshot of a running replica risks capturing an inconsistent mid-flight state.

In [`deploy/k8s/overlays/prod-6node/tigerbeetle-backup-cronjob.yaml`](../../deploy/k8s/overlays/prod-6node/tigerbeetle-backup-cronjob.yaml), our daily backup CronJob follows the safe **quiesced-replica pattern**:

1. Verify **`6/6` replicas are Ready** (abort immediately if the cluster is already degraded!).
2. Cleanly scale down replica 5 (`5/6` VSR quorum stays live with 1 failure margin remaining) and wait for `tigerbeetle-5` to terminate cleanly.
3. Create a CSI `VolumeSnapshot` of `tb-data-tigerbeetle-5` and wait for `readyToUse=true`.
4. A `trap ... EXIT` guarantees replica 5 is scaled back to `6` even if the snapshot fails — VSR automatically catches replica 5 up on rejoin.

---

## 3. Zero-Drift Legacy Cutover Migrations (`recon-ctl migrate`)

Before opening live traffic for a tenant on AWS, you have to seed their current state (existing hotel allotments, already-confirmed bookings, agent wallet balances, open supplier payables, clawbacks, and open FX exposure) **without violating double-entry conservation**.

We built two layers for this:
1. **Auditable `MigrationEquity` contra accounts & cutover flows** in CUE (`OpeningInventoryMigrated`, `OpeningAgentBalanceMigrated`, `OpeningSupplierBalanceMigrated`, `OpeningFXPositionMigrated`) — keeping P2 inventory conservation 100% intact so migrated bookings can be cancelled normally after cutover.
2. **Domain-agnostic `recon-ctl migrate`** ([`src/cmd/recon-ctl/migrate.go`](../../src/cmd/recon-ctl/migrate.go)):
   - Executes **ordered stages** (e.g., Stage 1 allotments → Stage 2 pre-cutover agent bookings → Stage 3 financial balances) with configurable concurrency within each stage.
   - Derives deterministic BLAKE3 `event_id`s from `(tenant_id, batch_id, key)` so a crash at row 23,000 can be resumed safely (`committed=0, idempotent=23000`).
   - Supports `--dry-run --config=<cue-dir>` offline against the simulator, and automatically enforces a **P1 + P2/P4/P5 cutover verification gate** (`POST /v1/tenants/{t}/reconcile`) before exiting `0`.

Combined with `recon-ctl onboard`, provisioning a new production tenant is a single audited command:

```bash
RECON_ADMIN_KEY="$ADMIN_KEY" recon-ctl onboard \
  --engine="https://$ALB_DNS" \
  --issue-key=prod-primary \
  --migrate=examples/travel-marketplace/migration_sample.json \
  acme-prod configs/b2b_travel
```

---

## 4. Proving HA & Cold DR Live (`./scripts/ha_dr_chaos_test.sh`)

Never trust an HA/DR architecture on paper — test it with `kill -9`.

Our automated chaos script ([`scripts/ha_dr_chaos_test.sh`](../../scripts/ha_dr_chaos_test.sh)) boots a **real 3-replica TigerBeetle VSR cluster**, kills replica 2 mid-traffic, proves writes continue uninterrupted on 2/3 quorum, rejoins replica 2, and then rebuilds a brand-new **empty DR TigerBeetle cluster** from scratch via `recon-ctl dr-replay` (which reads `COMMITTED` `ledger_events` in causal `ORDER BY id ASC` from PostgreSQL or JSONL, preserving exact `event_id`, `correlation_id`, and `event_timestamp`).

Here is an actual run on real TigerBeetle `0.16.78`:

```text
==> 2. Formatting & starting 3-replica TigerBeetle VSR cluster (ports 13000, 13001, 13002)...
    3-node TigerBeetle cluster listening on 127.0.0.1:13000,127.0.0.1:13001,127.0.0.1:13002
==> 4. Executing commands on healthy 3/3 VSR quorum...
    3/3 quorum commits OK (Alice funded $100, paid $40)
==> 5. CHAOS: Killing TigerBeetle replica 2 (kill -9 PID 43546) mid-traffic!
==> 6. Continuing live writes on degraded 2/3 VSR quorum...
    2/3 degraded quorum commits OK! (Zero downtime despite replica failure!)
==> 7. Restarting TigerBeetle replica 2 to rejoin VSR cluster...
==> 8. DR FAILOVER: Booting fresh, EMPTY DR TigerBeetle + DR recon-engine (:18082)...
==> 9. Running recon-ctl dr-replay (Pass 1: cold rebuild, Pass 2: idempotent catch-up)...
DR-REPLAY COMPLETE: tenant=starter total=4 committed=4 idempotent=0 elapsed=649ms proofs=PASS
DR-REPLAY COMPLETE: tenant=starter total=4 committed=0 idempotent=4 elapsed=72ms proofs=PASS
PARITY VERIFIED (byte-for-byte identical TB IDs & views): Primary (3-node HA) == DR (replayed): Wallet=$35.00 Fee=$6.50 Wired=$58.50

ALL HA (3-NODE TB KILL) & DR (COLD REPLAY + PARITY) CHECKS PASSED!
```

Every single TigerBeetle `uint128` account ID (`7d6a459f3e413ac060f9e008bb868667`) and balance view on the cold-rebuilt DR cluster matched the 3-node HA primary **byte-for-byte**, and re-running `dr-replay` over an overlapping DR window completed in `72ms` with `committed=0 idempotent=4`.

---

## Wrapping Up the Series

Everything described across these six articles is open-source under **Apache 2.0** at **[github.com/kbynd/recon-engine](https://github.com/kbynd/recon-engine)**:

- Start in 5 minutes with [`configs/starter/`](../../configs/starter/README.md)
- Click through the live B2B exchange with `USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh`
- Run the 3-node HA kill-9 + DR replay drill yourself with `./scripts/ha_dr_chaos_test.sh`
- Deploy to AWS with [`deploy/aws/terraform/`](../../deploy/aws/terraform/README.md)

We'd love to hear what domains you model in CUE next!
