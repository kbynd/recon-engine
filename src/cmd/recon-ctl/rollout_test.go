package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/auth"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/tenant"
)

func TestOnboardAndUpgrade_EndToEndWithAuthAndBreakingGuard(t *testing.T) {
	b2bDir := filepath.Clean(filepath.Join("..", "..", "..", "configs", "b2b_travel"))
	manifestPath := filepath.Clean(filepath.Join("..", "..", "..", "examples", "travel-marketplace", "migration_sample.json"))

	simBackend := executor.NewSimBackend(engine.NewSimulator())
	mp := corestore.NewMemoryPlatformStore()
	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return simBackend },
		func(tid string) corestore.Repository { return mp.ForTenant(tid) },
		time.Minute,
	)
	const adminSecret = "test-admin-secret-rollout"
	authMgr := auth.NewManager(adminSecret, mp)
	srv := tenant.NewServerWithOptions(reg, tenant.ServerOptions{
		Auth:     authMgr,
		Platform: mp,
	})
	client := &http.Client{Transport: handlerRoundTripper{h: srv}}
	ctx := context.Background()

	// 1. Onboard a brand-new tenant live with API key issuance + opening-balance migration!
	res, err := runOnboard(ctx, client, onboardOpts{
		EngineURL:   "http://in-process",
		AdminKey:    adminSecret,
		TenantID:    "acme-travel",
		ConfigDir:   b2bDir,
		IssueKey:    "prod-primary",
		MigrateFile: manifestPath,
		Concurrency: 4,
	})
	if err != nil {
		t.Fatalf("runOnboard failed: %v", err)
	}
	if !strings.HasPrefix(res.IssuedAPIKey, "rcn_") {
		t.Fatalf("expected issued rcn_ API key, got %q", res.IssuedAPIKey)
	}

	// 2. SAFE upgrade: copy configs/b2b_travel to temp dir and add a new legal market (SG / SGD? Wait: add new market ES using existing EUR ledger!).
	safeDir := copyDirToTemp(t, b2bDir)
	marketsFile := filepath.Join(safeDir, "markets.cue")
	rawMarkets, err := os.ReadFile(marketsFile)
	if err != nil {
		t.Fatal(err)
	}
	updatedMarkets := strings.Replace(string(rawMarkets),
		`GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }`,
		`GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }`+"\n\t\t"+`ES: { currency: "EUR", tax_tier: "2100", tax_type: "VAT" }`,
		1,
	)
	if err := os.WriteFile(marketsFile, []byte(updatedMarkets), 0o644); err != nil {
		t.Fatal(err)
	}
	// Bump version to 1.1.0.
	ledgersFile := filepath.Join(safeDir, "ledgers.cue")
	rawLedgers, _ := os.ReadFile(ledgersFile)
	_ = os.WriteFile(ledgersFile, []byte(strings.Replace(string(rawLedgers), `"1.0.0"`, `"1.1.0"`, 1)), 0o644)

	if err := runUpgrade(ctx, client, upgradeOpts{
		EngineURL: "http://in-process",
		AdminKey:  adminSecret,
		TenantID:  "acme-travel",
		ConfigDir: safeDir,
	}); err != nil {
		t.Fatalf("SAFE upgrade failed: %v", err)
	}

	// 3. BREAKING upgrade: mutate INR ledger code 700 -> 701 -> MUST BE BLOCKED even in --dry-run!
	breakDir := copyDirToTemp(t, safeDir)
	bf := filepath.Join(breakDir, "ledgers.cue")
	rawB, _ := os.ReadFile(bf)
	_ = os.WriteFile(bf, []byte(strings.Replace(string(rawB), "code:        700", "code:        701", 1)), 0o644)

	err = runUpgrade(ctx, client, upgradeOpts{
		EngineURL: "http://in-process",
		AdminKey:  adminSecret,
		TenantID:  "acme-travel",
		ConfigDir: breakDir,
		DryRun:    true,
	})
	if err == nil || !strings.Contains(err.Error(), "BREAKING") {
		t.Fatalf("expected BREAKING upgrade dry-run to be blocked, got err=%v", err)
	}
}

func copyDirToTemp(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatalf("copyDir: %v", err)
	}
	return dst
}
