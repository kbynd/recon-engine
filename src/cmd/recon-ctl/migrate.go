package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
	"github.com/travel-recon/recon/pkg/spec"
	"lukechampine.com/blake3"
)

// MigrationManifest describes an idempotent, staged opening-balance migration
// for any tenant CUE pack, plus optional P1 verification assertions checked
// automatically at cutover.
type MigrationManifest struct {
	BatchID       string                `json:"batch_id"`
	Description   string                `json:"description,omitempty"`
	Events        []MigrationEvent      `json:"events,omitempty"`        // shorthand single stage
	Stages        []MigrationStage      `json:"stages,omitempty"`        // ordered stages (parallel within stage)
	VerifyRecords []MigrationVerifyItem `json:"verify_records,omitempty"` // P1 assertions checked via /reconcile
}

// MigrationStage groups events that may execute concurrently; stages execute
// strictly in sequence (e.g. allotments before opening agent inventory).
type MigrationStage struct {
	Name   string           `json:"name"`
	Events []MigrationEvent `json:"events"`
}

// MigrationEvent is a single domain command to execute during migration.
type MigrationEvent struct {
	Key           string         `json:"key"`                       // stable unique key within batch for deterministic event_id
	EventID       uint64         `json:"event_id,omitempty"`        // optional explicit override
	CorrelationID uint64         `json:"correlation_id,omitempty"`  // optional explicit override (defaults to event_id)
	Flow          string         `json:"flow"`                      // CUE flow name
	Payload       map[string]any `json:"payload"`                   // command payload
}

// MigrationVerifyItem mirrors recon.ExternalRecord for automatic post-migration P1 verification.
type MigrationVerifyItem struct {
	Account  string            `json:"account"`
	Params   map[string]string `json:"params"`
	Expected map[string]int64  `json:"expected"`
}

func (m *MigrationManifest) effectiveStages() []MigrationStage {
	if len(m.Stages) > 0 {
		return m.Stages
	}
	if len(m.Events) > 0 {
		return []MigrationStage{{Name: "default", Events: m.Events}}
	}
	return nil
}

// deriveMigrationEventID produces a deterministic, positive int64-safe uint64
// event_id from (tenantID, batchID, key) so re-running a crashed migration is
// 100% idempotent without duplicate seeding.
func deriveMigrationEventID(tenantID, batchID, key string) uint64 {
	sum := blake3.Sum256([]byte("recon-migrate:" + tenantID + ":" + batchID + ":" + key))
	// Mask top bit so value fits cleanly in Postgres BIGINT (> 0) and JS/JSON.
	v := binary.LittleEndian.Uint64(sum[:8]) & 0x001fffffffffffff // <= 2^53-1 (exact in JSON/JS too)
	if v == 0 {
		v = 1
	}
	return v
}

func loadMigrationManifest(path string) (*MigrationManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}
	var m MigrationManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if strings.TrimSpace(m.BatchID) == "" {
		return nil, fmt.Errorf("manifest missing required batch_id")
	}
	stages := m.effectiveStages()
	if len(stages) == 0 {
		return nil, fmt.Errorf("manifest has no stages or events")
	}
	seenKeys := make(map[string]struct{})
	for si, st := range stages {
		for ei, ev := range st.Events {
			if strings.TrimSpace(ev.Flow) == "" {
				return nil, fmt.Errorf("stage[%d].events[%d]: missing flow", si, ei)
			}
			if ev.EventID == 0 && strings.TrimSpace(ev.Key) == "" {
				return nil, fmt.Errorf("stage[%d].events[%d] (%s): must set key or event_id", si, ei, ev.Flow)
			}
			if ev.Key != "" {
				if _, dup := seenKeys[ev.Key]; dup {
					return nil, fmt.Errorf("duplicate migration event key %q in batch %q", ev.Key, m.BatchID)
				}
				seenKeys[ev.Key] = struct{}{}
			}
		}
	}
	return &m, nil
}

func cmdMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	engineURL := fs.String("engine", "http://127.0.0.1:8080", "recon-engine base URL (live mode)")
	tenantID := fs.String("tenant", "b2b-travel", "target tenant ID")
	apiKey := fs.String("api-key", os.Getenv("RECON_API_KEY"), "tenant API key (Bearer token)")
	configDir := fs.String("config", "", "CUE config directory (required for --dry-run)")
	dryRun := fs.Bool("dry-run", false, "validate & simulate the full migration offline against the TB simulator without touching recon-engine")
	concurrency := fs.Int("concurrency", 16, "concurrent HTTP workers per stage (live mode)")
	skipVerify := fs.Bool("skip-verify", false, "skip automatic post-migration P1 + proof reconciliation gate")
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: recon-ctl migrate [--dry-run --config=<cue-dir>] [--engine=<url>] [--tenant=<id>] [--api-key=<key>] [--concurrency=16] <manifest.json>")
		return 2
	}

	manifest, err := loadMigrationManifest(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 1
	}

	if *dryRun {
		if *configDir == "" {
			fmt.Fprintln(os.Stderr, "ERROR: --dry-run requires --config=<cue-dir>")
			return 2
		}
		if err := runMigrateDryRun(*configDir, *tenantID, manifest); err != nil {
			fmt.Fprintf(os.Stderr, "DRY-RUN FAILED: %v\n", err)
			return 1
		}
		return 0
	}

	if err := runMigrateLive(context.Background(), *engineURL, *tenantID, *apiKey, *concurrency, *skipVerify, manifest); err != nil {
		fmt.Fprintf(os.Stderr, "MIGRATION FAILED: %v\n", err)
		return 1
	}
	return 0
}

func runMigrateDryRun(configDir, tenantID string, m *MigrationManifest) error {
	loaded, err := spec.LoadDir(configDir)
	if err != nil {
		return fmt.Errorf("load CUE %s: %w", configDir, err)
	}
	eng, err := engine.CompileForTenant(tenantID, loaded.Spec)
	if err != nil {
		return fmt.Errorf("compile CUE: %w", err)
	}
	ctx := context.Background()
	simBackend := executor.NewSimBackend(engine.NewSimulator())
	exec := executor.New(eng, simBackend, corestore.NewMemoryStore())
	runner := recon.NewRunner(exec)
	now := time.Now().UTC()

	totalEvents := 0
	for _, st := range m.effectiveStages() {
		for _, ev := range st.Events {
			eid := ev.EventID
			if eid == 0 {
				eid = deriveMigrationEventID(tenantID, m.BatchID, ev.Key)
			}
			cid := ev.CorrelationID
			if cid == 0 {
				cid = eid
			}
			if _, err := exec.Execute(ctx, engine.EventEnvelope{
				Flow:          ev.Flow,
				EventID:       eid,
				CorrelationID: cid,
				Timestamp:     now,
				Payload:       ev.Payload,
			}); err != nil {
				return fmt.Errorf("stage %q key %q (%s): %w", st.Name, ev.Key, ev.Flow, err)
			}
			totalEvents++
		}
		fmt.Printf("DRY-RUN stage %-22s OK (%d events)\n", st.Name, len(st.Events))
	}

	records := make([]recon.ExternalRecord, len(m.VerifyRecords))
	for i, vr := range m.VerifyRecords {
		records[i] = recon.ExternalRecord{
			Account:  vr.Account,
			Params:   vr.Params,
			Expected: vr.Expected,
		}
	}
	outcome, err := runner.RunSession(ctx, recon.SessionRequest{
		SessionRef:  "DRYRUN-" + m.BatchID,
		Scope:       "all",
		TriggeredBy: "recon-ctl-migrate-dryrun",
		Records:     records,
	})
	if err != nil {
		return fmt.Errorf("cutover proofs/reconcile failed: %w", err)
	}
	if outcome.Session.Status != "COMPLETED" || !outcome.Session.BlockingProofsOK || outcome.Session.Exceptions > 0 {
		return fmt.Errorf("cutover verification failed: status=%s blocking_proofs_ok=%v matched=%d exceptions=%d (%+v)",
			outcome.Session.Status, outcome.Session.BlockingProofsOK, outcome.Session.Matched, outcome.Session.Exceptions, outcome.Exceptions)
	}

	fmt.Printf("DRY-RUN PASS: batch=%s tenant=%s events=%d verified_records=%d/%d proofs=%d (all passed)\n",
		m.BatchID, tenantID, totalEvents, outcome.Session.Matched, len(m.VerifyRecords), len(outcome.Proofs))
	return nil
}

func runMigrateLive(ctx context.Context, engineURL, tenantID, apiKey string, concurrency int, skipVerify bool, m *MigrationManifest) error {
	if concurrency < 1 {
		concurrency = 1
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = concurrency * 2
	tr.MaxIdleConnsPerHost = concurrency * 2
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	return runMigrateLiveWithClient(ctx, client, engineURL, tenantID, apiKey, concurrency, skipVerify, m)
}

func runMigrateLiveWithClient(ctx context.Context, client *http.Client, engineURL, tenantID, apiKey string, concurrency int, skipVerify bool, m *MigrationManifest) error {
	if concurrency < 1 {
		concurrency = 1
	}
	base := strings.TrimRight(engineURL, "/") + "/v1/tenants/" + url.PathEscape(tenantID)

	doPost := func(fullURL string, body any) (int, []byte, error) {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(b))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw, nil
	}

	var totalCommitted, totalIdempotent, totalFailed atomic.Int64
	started := time.Now()

	for _, st := range m.effectiveStages() {
		var stageCommitted, stageIdem, stageFail atomic.Int64
		var errMu sync.Mutex
		var firstErr error

		jobs := make(chan MigrationEvent, len(st.Events))
		for _, ev := range st.Events {
			jobs <- ev
		}
		close(jobs)

		workers := concurrency
		if workers > len(st.Events) {
			workers = len(st.Events)
		}
		if workers < 1 {
			workers = 1
		}

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ev := range jobs {
					eid := ev.EventID
					if eid == 0 {
						eid = deriveMigrationEventID(tenantID, m.BatchID, ev.Key)
					}
					cid := ev.CorrelationID
					if cid == 0 {
						cid = eid
					}
					status, raw, err := doPost(base+"/commands/"+url.PathEscape(ev.Flow), map[string]any{
						"event_id":       eid,
						"correlation_id": cid,
						"timestamp":      time.Now().UTC().Format(time.RFC3339Nano),
						"payload":        ev.Payload,
					})
					if err != nil || status >= 400 {
						stageFail.Add(1)
						totalFailed.Add(1)
						errMu.Lock()
						if firstErr == nil {
							if err != nil {
								firstErr = fmt.Errorf("stage %q key %q (%s): %w", st.Name, ev.Key, ev.Flow, err)
							} else {
								firstErr = fmt.Errorf("stage %q key %q (%s): HTTP %d: %s", st.Name, ev.Key, ev.Flow, status, strings.TrimSpace(string(raw)))
							}
						}
						errMu.Unlock()
						continue
					}
					var res struct {
						Idempotent bool `json:"idempotent"`
					}
					_ = json.Unmarshal(raw, &res)
					if res.Idempotent {
						stageIdem.Add(1)
						totalIdempotent.Add(1)
					} else {
						stageCommitted.Add(1)
						totalCommitted.Add(1)
					}
				}
			}()
		}
		wg.Wait()

		fmt.Printf("LIVE stage %-22s committed=%d idempotent=%d failed=%d\n",
			st.Name, stageCommitted.Load(), stageIdem.Load(), stageFail.Load())
		if firstErr != nil {
			return firstErr
		}
	}

	if !skipVerify {
		sessionRef := fmt.Sprintf("MIGRATE-%s-%d", m.BatchID, time.Now().UTC().UnixMilli())
		status, raw, err := doPost(base+"/reconcile", map[string]any{
			"session_ref":  sessionRef,
			"scope":        "all",
			"triggered_by": "recon-ctl-migrate",
			"records":      m.VerifyRecords,
		})
		if err != nil {
			return fmt.Errorf("cutover reconcile: %w", err)
		}
		if status >= 400 {
			return fmt.Errorf("cutover reconcile HTTP %d: %s", status, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Session struct {
				Status           string `json:"status"`
				Matched          int    `json:"matched"`
				Exceptions       int    `json:"exceptions"`
				BlockingProofsOK bool   `json:"blocking_proofs_ok"`
			} `json:"session"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("decode reconcile output: %w", err)
		}
		if out.Session.Status != "COMPLETED" || !out.Session.BlockingProofsOK || out.Session.Exceptions > 0 {
			return fmt.Errorf("cutover verification FAILED: status=%s blocking_proofs_ok=%v matched=%d exceptions=%d",
				out.Session.Status, out.Session.BlockingProofsOK, out.Session.Matched, out.Session.Exceptions)
		}
		fmt.Printf("CUTOVER VERIFIED: session=%s status=%s matched=%d/%d exceptions=0 blocking_proofs_ok=true\n",
			sessionRef, out.Session.Status, out.Session.Matched, len(m.VerifyRecords))
	}

	fmt.Printf("MIGRATION COMPLETE: batch=%s tenant=%s committed=%d idempotent=%d elapsed=%s\n",
		m.BatchID, tenantID, totalCommitted.Load(), totalIdempotent.Load(), time.Since(started).Round(time.Millisecond))
	return nil
}
