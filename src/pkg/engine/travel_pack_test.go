package engine_test

import (
	"path/filepath"
	"testing"

	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/spec"
)

// TestTravelDomainPack loads configs/travel, verifies CUE + CEL compilation,
// and executes every bundled scenario plus all proofs.
func TestTravelDomainPack(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "configs", "travel")
	loaded, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir(%s): %v", dir, err)
	}
	eng, err := engine.Compile(loaded.Spec)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	if len(loaded.Spec.Scenarios) == 0 {
		t.Fatal("expected bundled scenarios in configs/travel")
	}

	for scName, sc := range loaded.Spec.Scenarios {
		t.Run(scName, func(t *testing.T) {
			sim, err := engine.RunScenario(eng, scName, sc)
			if err != nil {
				t.Fatalf("RunScenario: %v", err)
			}
			bals, err := sim.AllBalancesByAccount(eng)
			if err != nil {
				t.Fatalf("AllBalancesByAccount: %v", err)
			}
			for proofName := range loaded.Spec.Proofs {
				pr, err := eng.EvaluateProof(proofName, bals)
				if err != nil {
					t.Fatalf("EvaluateProof(%s): %v", proofName, err)
				}
				if !pr.Passed {
					t.Errorf("proof %s failed after scenario %s: %+v", proofName, scName, pr.Failures)
				}
			}
		})
	}
}
