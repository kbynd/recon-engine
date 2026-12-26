## Summary
What does this PR change and why?

## Type of Change
- [ ] Core Engine (`src/`) — stays 100% domain-agnostic
- [ ] CUE Domain Pack (`configs/`)
- [ ] Example / Adapter (`examples/`, `adapters/`)
- [ ] Deployment / Infra (`deploy/`, `.github/`)
- [ ] Docs / Articles (`docs/`, `README.md`)

## Verification Checklist
- [ ] `cd src && go test -race -count=1 ./pkg/... ./cmd/recon-ctl` passes
- [ ] All CUE packs pass `recon-ctl validate` and `recon-ctl test`
- [ ] No unintended `BREAKING` changes flagged by `recon-ctl diff`
- [ ] No hardcoded secrets, local paths, or `.tigerbeetle` files included
