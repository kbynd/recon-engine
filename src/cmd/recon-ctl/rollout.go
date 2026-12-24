package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/spec"
)

func cmdOnboard(args []string) int {
	fs := flag.NewFlagSet("onboard", flag.ContinueOnError)
	engineURL := fs.String("engine", "http://127.0.0.1:8080", "recon-engine base URL")
	adminKey := fs.String("admin-key", os.Getenv("RECON_ADMIN_KEY"), "Admin API bearer token")
	issueKey := fs.String("issue-key", "", "optional label to issue a scoped tenant API key (e.g. prod-primary)")
	migrateFile := fs.String("migrate", "", "optional opening-balance migration manifest JSON to run after registration")
	concurrency := fs.Int("concurrency", 16, "concurrent HTTP workers when running --migrate")
	dryRun := fs.Bool("dry-run", false, "validate CUE, run scenarios, and dry-run migration locally without calling recon-engine")
	if err := fs.Parse(args); err != nil || fs.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: recon-ctl onboard [--engine=<url>] [--admin-key=<key>] [--issue-key=<name>] [--migrate=<manifest.json>] [--dry-run] <tenant-id> <config-dir>")
		return 2
	}
	tenantID := fs.Arg(0)
	configDir := fs.Arg(1)

	client := &http.Client{Timeout: 30 * time.Second}
	res, err := runOnboard(context.Background(), client, onboardOpts{
		EngineURL:   *engineURL,
		AdminKey:    *adminKey,
		TenantID:    tenantID,
		ConfigDir:   configDir,
		IssueKey:    *issueKey,
		MigrateFile: *migrateFile,
		Concurrency: *concurrency,
		DryRun:      *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ONBOARD FAILED: %v\n", err)
		return 1
	}
	if res.IssuedAPIKey != "" {
		fmt.Printf("TENANT API KEY (store securely; shown once): %s\n", res.IssuedAPIKey)
	}
	return 0
}

type onboardOpts struct {
	EngineURL   string
	AdminKey    string
	TenantID    string
	ConfigDir   string
	IssueKey    string
	MigrateFile string
	Concurrency int
	DryRun      bool
}

type onboardResult struct {
	ContentHash  string
	IssuedAPIKey string
}

func runOnboard(ctx context.Context, client *http.Client, opts onboardOpts) (*onboardResult, error) {
	// 1. Validate CUE & run all bundled golden scenarios + blocking proofs locally.
	cueSrc, err := spec.ReadDirSource(opts.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("read CUE dir %s: %w", opts.ConfigDir, err)
	}
	loaded, err := spec.LoadString(cueSrc)
	if err != nil {
		return nil, fmt.Errorf("validate CUE: %w", err)
	}
	eng, err := engine.CompileForTenant(opts.TenantID, loaded.Spec)
	if err != nil {
		return nil, fmt.Errorf("compile CUE: %w", err)
	}
	if err := runLocalScenariosAndProofs(eng, loaded.Spec); err != nil {
		return nil, err
	}
	fmt.Printf("STEP 1/4 VALIDATE+TEST OK: %s v%s (hash=%s, scenarios=%d passed)\n",
		loaded.Spec.Name, loaded.Spec.Version, loaded.ContentHash[:16], len(loaded.Spec.Scenarios))

	// 2. If migration manifest provided, dry-run locally before touching live cluster.
	var manifest *MigrationManifest
	if opts.MigrateFile != "" {
		manifest, err = loadMigrationManifest(opts.MigrateFile)
		if err != nil {
			return nil, err
		}
		if err := runMigrateDryRun(opts.ConfigDir, opts.TenantID, manifest); err != nil {
			return nil, fmt.Errorf("migration dry-run failed: %w", err)
		}
	}
	if opts.DryRun {
		fmt.Printf("ONBOARD DRY-RUN COMPLETE: tenant=%s ready for live registration\n", opts.TenantID)
		return &onboardResult{ContentHash: loaded.ContentHash}, nil
	}

	// 3. Register tenant live on recon-engine.
	base := strings.TrimRight(opts.EngineURL, "/")
	status, raw, err := httpJSON(ctx, client, http.MethodPost, base+"/v1/admin/tenants/"+url.PathEscape(opts.TenantID), opts.AdminKey, map[string]any{
		"cue_source": cueSrc,
	})
	if err != nil {
		return nil, fmt.Errorf("register tenant: %w", err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("register tenant HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("STEP 2/4 REGISTERED TENANT LIVE: %s\n", opts.TenantID)

	// 4. Optionally issue a scoped tenant API key.
	out := &onboardResult{ContentHash: loaded.ContentHash}
	tenantToken := opts.AdminKey
	if opts.IssueKey != "" {
		status, raw, err := httpJSON(ctx, client, http.MethodPost, base+"/v1/admin/tenants/"+url.PathEscape(opts.TenantID)+"/keys", opts.AdminKey, map[string]any{
			"name": opts.IssueKey,
		})
		if err != nil {
			return nil, fmt.Errorf("issue API key: %w", err)
		}
		if status >= 400 {
			return nil, fmt.Errorf("issue API key HTTP %d: %s", status, strings.TrimSpace(string(raw)))
		}
		var keyResp struct {
			APIKey string `json:"api_key"`
			Prefix string `json:"key_prefix"`
		}
		_ = json.Unmarshal(raw, &keyResp)
		out.IssuedAPIKey = keyResp.APIKey
		if keyResp.APIKey != "" {
			tenantToken = keyResp.APIKey
		}
		fmt.Printf("STEP 3/4 ISSUED TENANT API KEY: name=%s prefix=%s\n", opts.IssueKey, keyResp.Prefix)
	} else {
		fmt.Printf("STEP 3/4 API KEY ISSUANCE: skipped (pass --issue-key=<name> to issue)\n")
	}

	// 5. Run opening-balance migration (if provided) OR baseline cutover reconcile.
	if manifest != nil {
		if err := runMigrateLiveWithClient(ctx, client, opts.EngineURL, opts.TenantID, tenantToken, opts.Concurrency, false, manifest); err != nil {
			return out, fmt.Errorf("live opening-balance migration: %w", err)
		}
	} else {
		if err := verifyReconcileGate(ctx, client, base, opts.TenantID, tenantToken, "ONBOARD-"+opts.TenantID); err != nil {
			return out, err
		}
	}
	fmt.Printf("STEP 4/4 ONBOARD COMPLETE: tenant=%s verified and ready for traffic\n", opts.TenantID)
	return out, nil
}

func cmdUpgrade(args []string) int {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	engineURL := fs.String("engine", "http://127.0.0.1:8080", "recon-engine base URL")
	adminKey := fs.String("admin-key", os.Getenv("RECON_ADMIN_KEY"), "Admin API bearer token")
	allowBreaking := fs.Bool("allow-breaking", false, "explicitly allow BREAKING TB schema changes (NOT recommended on populated ledgers)")
	dryRun := fs.Bool("dry-run", false, "simulate upgrade & diff against active tenant config without activating")
	if err := fs.Parse(args); err != nil || fs.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: recon-ctl upgrade [--engine=<url>] [--admin-key=<key>] [--allow-breaking] [--dry-run] <tenant-id> <new-config-dir>")
		return 2
	}
	client := &http.Client{Timeout: 30 * time.Second}
	if err := runUpgrade(context.Background(), client, upgradeOpts{
		EngineURL:     *engineURL,
		AdminKey:      *adminKey,
		TenantID:      fs.Arg(0),
		ConfigDir:     fs.Arg(1),
		AllowBreaking: *allowBreaking,
		DryRun:        *dryRun,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "UPGRADE FAILED: %v\n", err)
		return 1
	}
	return 0
}

type upgradeOpts struct {
	EngineURL     string
	AdminKey      string
	TenantID      string
	ConfigDir     string
	AllowBreaking bool
	DryRun        bool
}

func runUpgrade(ctx context.Context, client *http.Client, opts upgradeOpts) error {
	// 1. Validate candidate CUE & run scenarios locally.
	cueSrc, err := spec.ReadDirSource(opts.ConfigDir)
	if err != nil {
		return fmt.Errorf("read CUE dir %s: %w", opts.ConfigDir, err)
	}
	loaded, err := spec.LoadString(cueSrc)
	if err != nil {
		return fmt.Errorf("validate candidate CUE: %w", err)
	}
	eng, err := engine.CompileForTenant(opts.TenantID, loaded.Spec)
	if err != nil {
		return fmt.Errorf("compile candidate CUE: %w", err)
	}
	if err := runLocalScenariosAndProofs(eng, loaded.Spec); err != nil {
		return err
	}
	fmt.Printf("STEP 1/4 LOCAL VALIDATE+TEST OK: %s v%s (hash=%s)\n", loaded.Spec.Name, loaded.Spec.Version, loaded.ContentHash[:16])

	// 2. Server-side validate+diff AND simulate against the live active tenant config.
	base := strings.TrimRight(opts.EngineURL, "/")
	tenantAdminBase := base + "/v1/tenants/" + url.PathEscape(opts.TenantID) + "/admin/configs"
	status, raw, err := httpJSON(ctx, client, http.MethodPost, tenantAdminBase+"/validate", opts.AdminKey, map[string]any{
		"cue_source": cueSrc,
	})
	if err != nil {
		return fmt.Errorf("validate against engine: %w", err)
	}
	if status >= 400 {
		return fmt.Errorf("server validation rejected (HTTP %d): %s", status, strings.TrimSpace(string(raw)))
	}
	var valResp struct {
		Valid       bool `json:"valid"`
		HasBreaking bool `json:"has_breaking"`
		Diff        *struct {
			Changes []spec.Change `json:"changes"`
		} `json:"diff"`
	}
	if err := json.Unmarshal(raw, &valResp); err != nil {
		return fmt.Errorf("decode validate response: %w", err)
	}
	if !valResp.Valid {
		return fmt.Errorf("server validation reported invalid spec: %s", strings.TrimSpace(string(raw)))
	}
	changeCount := 0
	if valResp.Diff != nil {
		changeCount = len(valResp.Diff.Changes)
		for _, ch := range valResp.Diff.Changes {
			fmt.Printf("  DIFF [%s] %s: %s\n", ch.Severity, ch.Path, ch.Message)
		}
	}
	if valResp.HasBreaking && !opts.AllowBreaking {
		return fmt.Errorf("blocked %d change(s) containing BREAKING TB schema mutations (re-run with --allow-breaking only on empty/non-prod ledgers)", changeCount)
	}

	status, raw, err = httpJSON(ctx, client, http.MethodPost, tenantAdminBase+"/simulate", opts.AdminKey, map[string]any{
		"cue_source": cueSrc,
	})
	if err != nil || status >= 400 {
		return fmt.Errorf("server simulation rejected (HTTP %d): %v %s", status, err, strings.TrimSpace(string(raw)))
	}
	var simResp struct {
		Valid  bool `json:"valid"`
		Passed int  `json:"passed"`
		Failed int  `json:"failed"`
	}
	if err := json.Unmarshal(raw, &simResp); err != nil {
		return fmt.Errorf("decode simulate response: %w", err)
	}
	if !simResp.Valid || simResp.Failed > 0 {
		return fmt.Errorf("server simulation failed (passed=%d failed=%d): %s", simResp.Passed, simResp.Failed, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("STEP 2/4 SERVER VALIDATE+DIFF+SIMULATE OK: changes=%d breaking=%v scenarios=%d/%d\n",
		changeCount, valResp.HasBreaking, simResp.Passed, simResp.Passed+simResp.Failed)

	if opts.DryRun {
		fmt.Printf("UPGRADE DRY-RUN COMPLETE: tenant=%s candidate v%s safe to activate\n", opts.TenantID, loaded.Spec.Version)
		return nil
	}

	// 3. Save versioned draft & activate live (zero-downtime hot swap).
	status, raw, err = httpJSON(ctx, client, http.MethodPost, tenantAdminBase+"/draft", opts.AdminKey, map[string]any{
		"cue_source": cueSrc,
	})
	if err != nil || status >= 400 {
		return fmt.Errorf("save draft (HTTP %d): %v %s", status, err, strings.TrimSpace(string(raw)))
	}
	status, raw, err = httpJSON(ctx, client, http.MethodPost, tenantAdminBase+"/activate", opts.AdminKey, map[string]any{
		"cue_source":     cueSrc,
		"allow_breaking": opts.AllowBreaking,
	})
	if err != nil || status >= 400 {
		return fmt.Errorf("activate config (HTTP %d): %v %s", status, err, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("STEP 3/4 HOT-SWAPPED LIVE CONFIG: tenant=%s -> v%s (hash=%s)\n", opts.TenantID, loaded.Spec.Version, loaded.ContentHash[:16])

	// 4. Post-upgrade reconciliation gate.
	if err := verifyReconcileGate(ctx, client, base, opts.TenantID, opts.AdminKey, "UPGRADE-"+opts.TenantID); err != nil {
		return err
	}
	fmt.Printf("STEP 4/4 UPGRADE VERIFIED: tenant=%s v%s live & proofs passing\n", opts.TenantID, loaded.Spec.Version)
	return nil
}

func verifyReconcileGate(ctx context.Context, client *http.Client, base, tenantID, token, prefix string) error {
	ref := fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixMilli())
	status, raw, err := httpJSON(ctx, client, http.MethodPost, base+"/v1/tenants/"+url.PathEscape(tenantID)+"/reconcile", token, map[string]any{
		"session_ref":  ref,
		"scope":        "all",
		"triggered_by": "recon-ctl",
	})
	if err != nil {
		return fmt.Errorf("reconcile gate: %w", err)
	}
	if status >= 400 {
		return fmt.Errorf("reconcile gate HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Session struct {
			Status           string `json:"status"`
			BlockingProofsOK bool   `json:"blocking_proofs_ok"`
		} `json:"session"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Session.Status != "COMPLETED" || !out.Session.BlockingProofsOK {
		return fmt.Errorf("reconcile gate FAILED: status=%s blocking_proofs_ok=%v", out.Session.Status, out.Session.BlockingProofsOK)
	}
	return nil
}

func runLocalScenariosAndProofs(eng *engine.Engine, s *spec.LedgerSpec) error {
	for name, sc := range s.Scenarios {
		sim, err := engine.RunScenario(eng, name, sc)
		if err != nil {
			return fmt.Errorf("local scenario %q failed: %w", name, err)
		}
		bals, err := sim.AllBalancesByAccount(eng)
		if err != nil {
			return fmt.Errorf("local scenario %q balance snapshot: %w", name, err)
		}
		for pn := range s.Proofs {
			pr, err := eng.EvaluateProof(pn, bals)
			if err != nil {
				return fmt.Errorf("local scenario %q proof %q: %w", name, pn, err)
			}
			if !pr.Passed {
				return fmt.Errorf("local scenario %q proof %q failed: %+v", name, pn, pr.Failures)
			}
		}
	}
	return nil
}

func httpJSON(ctx context.Context, client *http.Client, method, fullURL, bearer string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, nil
}
