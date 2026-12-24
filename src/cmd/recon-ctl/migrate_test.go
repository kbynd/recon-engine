package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/tenant"
)

type handlerRoundTripper struct{ h http.Handler }

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestMigrate_DryRunLiveAndIdempotentRerun(t *testing.T) {
	b2bDir := filepath.Clean(filepath.Join("..", "..", "..", "configs", "b2b_travel"))
	manifestPath := filepath.Clean(filepath.Join("..", "..", "..", "examples", "travel-marketplace", "migration_sample.json"))

	manifest, err := loadMigrationManifest(manifestPath)
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	// 1. Offline dry-run against TB simulator + P1 verification + P2/P4/P5 proofs.
	if err := runMigrateDryRun(b2bDir, "b2b-migrate-test", manifest); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}

	// 2. Live migration against an in-process multi-tenant recon-engine HTTP handler.
	simBackend := executor.NewSimBackend(engine.NewSimulator())
	mp := corestore.NewMemoryPlatformStore()
	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return simBackend },
		func(tid string) corestore.Repository { return mp.ForTenant(tid) },
		time.Minute,
	)
	if _, err := reg.RegisterDir(context.Background(), "b2b-migrate-test", b2bDir); err != nil {
		t.Fatalf("register tenant: %v", err)
	}
	client := &http.Client{Transport: handlerRoundTripper{h: tenant.NewServerWithOptions(reg, tenant.ServerOptions{Platform: mp})}}

	// Run 1: initial cutover migration + automatic P1 + P2/P4/P5 verification gate.
	if err := runMigrateLiveWithClient(context.Background(), client, "http://in-process", "b2b-migrate-test", "", 4, false, manifest); err != nil {
		t.Fatalf("live migration run 1 failed: %v", err)
	}

	// Run 2: crash-recovery / idempotent re-run of the EXACT same manifest MUST NOT double-seed!
	if err := runMigrateLiveWithClient(context.Background(), client, "http://in-process", "b2b-migrate-test", "", 4, false, manifest); err != nil {
		t.Fatalf("idempotent re-run failed: %v", err)
	}
}
