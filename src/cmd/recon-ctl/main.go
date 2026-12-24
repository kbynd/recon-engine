// Command recon-ctl is the Phase A Configurer CLI for validating, inspecting,
// testing, and diffing declarative CUE ledger specifications.
//
// Usage:
//
//	recon-ctl validate <config-dir>
//	recon-ctl inspect  <config-dir>
//	recon-ctl test     <config-dir>
//	recon-ctl diff     <old-config-dir> <new-config-dir>
//	recon-ctl openapi  [--tenant=<id>] [--version=3.0.3|3.1.0] <config-dir>
//	recon-ctl migrate  [--dry-run --config=<dir>] [--engine=<url>] [--tenant=<id>] <manifest.json>
//	recon-ctl onboard   [--engine=<url>] [--admin-key=<key>] [--issue-key=<name>] [--migrate=<file>] <tenant-id> <config-dir>
//	recon-ctl upgrade   [--engine=<url>] [--admin-key=<key>] [--dry-run] <tenant-id> <new-config-dir>
//	recon-ctl dr-replay --tenant=<id> (--db=<dsn> | --file=<events.jsonl>) [--engine=<url>] [--api-key=<key>]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"

	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/spec"
)

func main() {
	if len(os.Args) < 3 {
		usage()
		os.Exit(2)
	}

	cmd := os.Args[1]
	switch cmd {
	case "validate":
		os.Exit(cmdValidate(os.Args[2]))
	case "inspect":
		os.Exit(cmdInspect(os.Args[2]))
	case "test":
		os.Exit(cmdTest(os.Args[2]))
	case "diff":
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, "usage: recon-ctl diff <old-config-dir> <new-config-dir>")
			os.Exit(2)
		}
		os.Exit(cmdDiff(os.Args[2], os.Args[3]))
	case "openapi":
		os.Exit(cmdOpenAPI(os.Args[2:]))
	case "migrate":
		os.Exit(cmdMigrate(os.Args[2:]))
	case "onboard":
		os.Exit(cmdOnboard(os.Args[2:]))
	case "upgrade":
		os.Exit(cmdUpgrade(os.Args[2:]))
	case "dr-replay":
		os.Exit(cmdDRReplay(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `recon-ctl — Ledger Configurer CLI

Commands:
  validate <dir>            Unify CUE schema, run static graph verifier, compile all CEL rules
  inspect  <dir>            Print compiled ledgers, accounts, flows, and proofs
  test     <dir>            Execute all bundled CUE scenarios + blocking proofs against TB simulator
  diff     <old> <new>      Compare two config versions; exits 1 on BREAKING TB schema changes
  openapi  [flags] <dir>    Emit OpenAPI 3.0.3/3.1.0 JSON for oapi-codegen / openapi-typescript SDK generation
  migrate  [flags] <file>            Seed opening balances from a staged JSON manifest (idempotent + P1 cutover gate)
  onboard  [flags] <tenant> <dir>    Validate, test, register tenant live, issue API key, and run cutover migration
  upgrade   [flags] <tenant> <dir>    Validate, diff, simulate, and hot-swap an existing tenant config (blocks BREAKING)
  dr-replay [flags]                   Replay committed Postgres/JSONL ledger_events into a DR TigerBeetle cluster + verify proofs`)
}

func cmdOpenAPI(args []string) int {
	fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
	tenantID := fs.String("tenant", "travel-in", "tenant ID for generated paths")
	version := fs.String("version", "3.0.3", "OpenAPI version: 3.0.3 (for oapi-codegen) or 3.1.0")
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: recon-ctl openapi [--tenant=<id>] [--version=3.0.3|3.1.0] <config-dir>")
		return 2
	}
	_, eng, err := loadAndCompile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(eng.OpenAPISpecVersion(*tenantID, *version)); err != nil {
		fmt.Fprintf(os.Stderr, "encode: %v\n", err)
		return 1
	}
	return 0
}

func loadAndCompile(dir string) (*spec.LoadResult, *engine.Engine, error) {
	loaded, err := spec.LoadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	eng, err := engine.Compile(loaded.Spec)
	if err != nil {
		return nil, nil, err
	}
	return loaded, eng, nil
}

func cmdValidate(dir string) int {
	loaded, _, err := loadAndCompile(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "INVALID: %v\n", err)
		return 1
	}
	s := loaded.Spec
	fmt.Printf("VALID: %s v%s\n", s.Name, s.Version)
	fmt.Printf("  hash:      %s\n", loaded.ContentHash[:16])
	fmt.Printf("  ledgers:   %d\n", len(s.Ledgers))
	fmt.Printf("  accounts:  %d\n", len(s.Accounts))
	fmt.Printf("  flows:     %d\n", len(s.Flows))
	fmt.Printf("  proofs:    %d\n", len(s.Proofs))
	fmt.Printf("  scenarios: %d\n", len(s.Scenarios))
	return 0
}

func cmdInspect(dir string) int {
	loaded, eng, err := loadAndCompile(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 1
	}
	fmt.Printf("Content-Hash: %s\n\n", loaded.ContentHash)
	fmt.Print(eng.Describe())
	return 0
}

func cmdTest(dir string) int {
	loaded, eng, err := loadAndCompile(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "COMPILE FAILED: %v\n", err)
		return 1
	}

	s := loaded.Spec
	if len(s.Scenarios) == 0 {
		fmt.Println("No scenarios defined.")
		return 0
	}

	scNames := make([]string, 0, len(s.Scenarios))
	for name := range s.Scenarios {
		scNames = append(scNames, name)
	}
	sort.Strings(scNames)

	proofNames := make([]string, 0, len(s.Proofs))
	for name := range s.Proofs {
		proofNames = append(proofNames, name)
	}
	sort.Strings(proofNames)

	failed := 0
	for _, name := range scNames {
		sc := s.Scenarios[name]
		sim, err := engine.RunScenario(eng, name, sc)
		if err != nil {
			fmt.Printf("FAIL  %s\n      %v\n", name, err)
			failed++
			continue
		}

		// Verify all proofs against the post-scenario ledger state.
		bals, err := sim.AllBalancesByAccount(eng)
		if err != nil {
			fmt.Printf("FAIL  %s (balance snapshot: %v)\n", name, err)
			failed++
			continue
		}
		proofErr := false
		for _, pn := range proofNames {
			pr, err := eng.EvaluateProof(pn, bals)
			if err != nil {
				fmt.Printf("FAIL  %s [proof %s]: %v\n", name, pn, err)
				proofErr = true
				continue
			}
			if !pr.Passed {
				fmt.Printf("FAIL  %s [proof %s]: %+v\n", name, pn, pr.Failures)
				proofErr = true
			}
		}
		if proofErr {
			failed++
			continue
		}

		fmt.Printf("PASS  %-40s (%d steps, %d assertions, %d proofs)\n",
			name, len(sc.Steps), len(sc.AssertAccounts), len(proofNames))
	}

	fmt.Printf("\nSummary: %d passed, %d failed\n", len(scNames)-failed, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

func cmdDiff(oldDir, newDir string) int {
	oldLoaded, _, err := loadAndCompile(oldDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR loading old spec %q: %v\n", oldDir, err)
		return 1
	}
	newLoaded, _, err := loadAndCompile(newDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR loading new spec %q: %v\n", newDir, err)
		return 1
	}
	report := spec.Diff(oldLoaded.Spec, newLoaded.Spec)
	fmt.Printf("Diff %s@%s (%s) -> %s@%s (%s)\n",
		oldLoaded.Spec.Name, oldLoaded.Spec.Version, oldLoaded.ContentHash[:12],
		newLoaded.Spec.Name, newLoaded.Spec.Version, newLoaded.ContentHash[:12])
	fmt.Print(report.String())
	if report.HasBreaking() {
		fmt.Fprintln(os.Stderr, "BREAKING changes detected — cannot activate on existing TigerBeetle cluster without migration.")
		return 1
	}
	return 0
}
