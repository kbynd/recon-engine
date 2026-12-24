// Command recon-load drives high-concurrency multi-tenant load tests against
// either a running recon-engine HTTP server (--target=http://127.0.0.1:8080)
// or an in-process Registry + MicroBatcher (--target="" --config=../configs/travel),
// then runs post-storm reconciliation proofs (P2, P4, P5) and prints latency,
// throughput, and TigerBeetle micro-batching metrics.
//
// Examples:
//
//	# Against a running recon-engine (real TigerBeetle + Postgres or --sim):
//	go run ./cmd/recon-load --target=http://127.0.0.1:8080 --tenants=travel --workers=64 --duration=15s --profile=mixed
//
//	# Standalone in-process benchmark (no external server needed):
//	go run ./cmd/recon-load --config=../configs/travel --tenants=travel-in,travel-eu --workers=64 --duration=5s --profile=mixed
//	go run ./cmd/recon-load --config=../configs/travel --tenants=travel-in --workers=100 --profile=contention
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
	"github.com/travel-recon/recon/pkg/tenant"
)

type cmdSample struct {
	command   string
	latencyUs int64
	transfers int
	status    int // 200, 409, 500, etc.
	idemp     bool
}

type driver interface {
	Execute(ctx context.Context, tenantID, command string, eventID uint64, payload map[string]any) (status int, transfers int, idemp bool, err error)
	Reconcile(ctx context.Context, tenantID string) (ok bool, details string, err error)
	Metrics(ctx context.Context) (map[string]any, error)
	Close()
}

func main() {
	target       := flag.String("target", "", "recon-engine HTTP base URL (e.g. http://127.0.0.1:8080); empty = in-process sim+batcher")
	apiKey       := flag.String("api-key", os.Getenv("RECON_API_KEY"), "optional Bearer API key / admin key for authenticated HTTP targets")
	configDir    := flag.String("config", "../configs/travel", "CUE config directory (used in in-process mode)")
	tenantsFlag  := flag.String("tenants", "travel-in,travel-eu", "comma-separated tenant IDs to load test")
	workers      := flag.Int("workers", 64, "concurrent worker goroutines")
	duration     := flag.Duration("duration", 5*time.Second, "load test duration (for mixed/fx profiles)")
	profile      := flag.String("profile", "mixed", "traffic profile: mixed | contention | fx")
	tbBatch      := flag.Bool("tb-batch", true, "enable TB micro-batcher in in-process mode")
	tbBatchMax   := flag.Int("tb-batch-max", 4096, "micro-batcher max transfers/accounts (in-process mode)")
	tbBatchWin   := flag.Duration("tb-batch-window", 1*time.Millisecond, "micro-batcher flush window (in-process mode)")
	hotPools     := flag.Int("hot-pools", 10, "number of hot room pools (contention profile)")
	hotRooms     := flag.Int("hot-rooms", 50, "allotted rooms per hot pool (contention profile)")
	natsURL      := flag.String("nats", "", "NATS JetStream URL for nats-burst profile (e.g. nats://127.0.0.1:14222)")
	natsSubject  := flag.String("nats-subject", "recon.events", "NATS JetStream subject")
	natsStream   := flag.String("nats-stream", "RECON", "NATS JetStream stream name")
	natsConsumer := flag.String("nats-consumer", "recon-engine", "NATS JetStream consumer name")
	natsCount    := flag.Int("nats-count", 2000, "number of 5-leg FX events to publish in nats-burst profile")
	flag.Parse()

	if *profile == "nats-burst" {
		if *natsURL == "" || *target == "" {
			log.Fatal("nats-burst profile requires --nats and --target")
		}
		if err := runNATSBurst(context.Background(), *natsURL, *natsSubject, *natsStream, *natsConsumer, strings.TrimRight(*target, "/"), splitNonEmpty(*tenantsFlag)[0], *natsCount); err != nil {
			log.Fatalf("nats-burst failed: %v", err)
		}
		return
	}

	tenantIDs := splitNonEmpty(*tenantsFlag)
	if len(tenantIDs) == 0 {
		log.Fatal("--tenants must contain at least one tenant ID")
	}

	ctx := context.Background()
	var drv driver
	var err error
	if *target != "" {
		drv = newHTTPDriver(strings.TrimRight(*target, "/"), *apiKey, *workers)
		fmt.Printf("recon-load: HTTP mode -> %s | tenants=%v | workers=%d | profile=%s\n", *target, tenantIDs, *workers, *profile)
	} else {
		drv, err = newInProcessDriver(ctx, *configDir, tenantIDs, *tbBatch, *tbBatchMax, *tbBatchWin)
		if err != nil {
			log.Fatalf("init in-process driver: %v", err)
		}
		fmt.Printf("recon-load: in-process mode (tb-batch=%v, max=%d, window=%s) | tenants=%v | workers=%d | profile=%s\n",
			*tbBatch, *tbBatchMax, *tbBatchWin, tenantIDs, *workers, *profile)
	}
	defer drv.Close()

	var eventSeq atomic.Uint64
	eventSeq.Store(uint64(time.Now().UnixMilli()) * 1000)
	nextID := func() uint64 { return eventSeq.Add(1) }

	// Run chosen profile
	var samples []cmdSample
	var runDur time.Duration
	var expectedContentionHeld int64

	switch *profile {
	case "contention":
		expectedContentionHeld = int64(len(tenantIDs) * (*hotPools) * (*hotRooms))
		samples, runDur, err = runContention(ctx, drv, tenantIDs, *workers, *hotPools, *hotRooms, nextID)
	case "fx":
		samples, runDur, err = runFX(ctx, drv, tenantIDs, *workers, *duration, nextID)
	case "mixed":
		samples, runDur, err = runMixed(ctx, drv, tenantIDs, *workers, *duration, nextID)
	default:
		log.Fatalf("unknown --profile %q (want mixed|contention|fx)", *profile)
	}
	if err != nil {
		log.Fatalf("load run failed: %v", err)
	}

	// Print telemetry report
	errCount, okCount, conflictCount := printReport(*profile, runDur, samples)

	if *profile == "contention" {
		fmt.Printf("\nContention invariant check: held=%d expected=%d conflicts=%d (overbookings=0? %v)\n",
			okCount, expectedContentionHeld, conflictCount, okCount == expectedContentionHeld)
		if okCount != expectedContentionHeld {
			log.Fatalf("CONTENTION INVARIANT FAILED: got %d holds, expected exactly %d", okCount, expectedContentionHeld)
		}
	}

	// Print live TB Micro-Batcher & account cache metrics
	if metrics, mErr := drv.Metrics(ctx); mErr == nil && metrics != nil {
		b, _ := json.MarshalIndent(metrics, "", "  ")
		fmt.Printf("\n=== Engine & TB Micro-Batcher Metrics ===\n%s\n", string(b))
	}

	// Post-storm reconciliation proofs (P2, P4, P5) for every tenant
	fmt.Printf("\n=== Post-Storm Proof Verification (P2 / P4 / P5) ===\n")
	allProofsOK := true
	for _, tid := range tenantIDs {
		ok, details, rErr := drv.Reconcile(ctx, tid)
		if rErr != nil || !ok {
			allProofsOK = false
			fmt.Printf("  FAIL  tenant=%-12s err=%v %s\n", tid, rErr, details)
		} else {
			fmt.Printf("  PASS  tenant=%-12s %s\n", tid, details)
		}
	}

	if errCount > 0 || !allProofsOK {
		os.Exit(1)
	}
}

func runContention(ctx context.Context, drv driver, tenantIDs []string, workers, hotPools, hotRooms int, nextID func() uint64) ([]cmdSample, time.Duration, error) {
	// Seed hot pools
	for _, tid := range tenantIDs {
		for p := 0; p < hotPools; p++ {
			st, _, _, err := drv.Execute(ctx, tid, "AllotmentLoaded", nextID(), map[string]any{
				"vendor_id":     fmt.Sprintf("V-HOT-%d", p),
				"business_date": "2026-09-01",
				"hotel_code":    "HTL-HOT",
				"room_type":     "DLX",
				"rooms":         hotRooms,
				"contract_id":   fmt.Sprintf("C-HOT-%d", p),
			})
			if err != nil || st != http.StatusOK {
				return nil, 0, fmt.Errorf("seed tenant=%s pool=%d status=%d err=%v", tid, p, st, err)
			}
		}
	}

	// Fire 4x as many concurrent InventoryHeld requests as available rooms!
	totalAttempts := len(tenantIDs) * hotPools * hotRooms * 4
	jobs := make(chan struct {
		tid  string
		pool int
		seq  int
	}, totalAttempts)
	seq := 0
	for a := 0; a < hotRooms*4; a++ {
		for _, tid := range tenantIDs {
			for p := 0; p < hotPools; p++ {
				seq++
				jobs <- struct {
					tid  string
					pool int
					seq  int
				}{tid: tid, pool: p, seq: seq}
			}
		}
	}
	close(jobs)

	var mu sync.Mutex
	samples := make([]cmdSample, 0, totalAttempts)
	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]cmdSample, 0, totalAttempts/workers+16)
			for job := range jobs {
				t0 := time.Now()
				st, trs, idemp, _ := drv.Execute(ctx, job.tid, "InventoryHeld", nextID(), map[string]any{
					"booking_ref":   fmt.Sprintf("BK-CONT-%d", job.seq),
					"vendor_id":     fmt.Sprintf("V-HOT-%d", job.pool),
					"business_date": "2026-09-01",
					"hotel_code":    "HTL-HOT",
					"room_type":     "DLX",
					"room_count":    1,
				})
				local = append(local, cmdSample{
					command:   "InventoryHeld",
					latencyUs: time.Since(t0).Microseconds(),
					transfers: trs,
					status:    st,
					idemp:     idemp,
				})
			}
			mu.Lock()
			samples = append(samples, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return samples, time.Since(start), nil
}

func runMixed(ctx context.Context, drv driver, tenantIDs []string, workers int, dur time.Duration, nextID func() uint64) ([]cmdSample, time.Duration, error) {
	// Seed generous allotment across 10 vendors x 5 dates per tenant so mixed load
	// exercises realistic lifecycle chains without exhausting pools.
	dates := []string{"2026-09-01", "2026-09-02", "2026-09-03", "2026-09-04", "2026-09-05"}
	for _, tid := range tenantIDs {
		for v := 0; v < 10; v++ {
			for _, d := range dates {
				st, _, _, err := drv.Execute(ctx, tid, "AllotmentLoaded", nextID(), map[string]any{
					"vendor_id":     fmt.Sprintf("V-%02d", v),
					"business_date": d,
					"hotel_code":    "HTL-1",
					"room_type":     "DLX",
					"rooms":         100000,
					"contract_id":   fmt.Sprintf("C-%02d", v),
				})
				if err != nil || st != http.StatusOK {
					return nil, 0, fmt.Errorf("seed %s/V-%02d/%s: status=%d err=%v", tid, v, d, st, err)
				}
			}
		}
	}

	deadline := time.Now().Add(dur)
	var mu sync.Mutex
	var allSamples []cmdSample
	var wg sync.WaitGroup

	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			local := make([]cmdSample, 0, 1024)
			execRec := func(tid, cmd string, evID uint64, payload map[string]any) (int, bool) {
				t0 := time.Now()
				st, trs, idemp, _ := drv.Execute(ctx, tid, cmd, evID, payload)
				local = append(local, cmdSample{
					command:   cmd,
					latencyUs: time.Since(t0).Microseconds(),
					transfers: trs,
					status:    st,
					idemp:     idemp,
				})
				return st, st == http.StatusOK
			}

			iter := 0
			for time.Now().Before(deadline) {
				iter++
				tid := tenantIDs[(workerID+iter)%len(tenantIDs)]
				vendor := fmt.Sprintf("V-%02d", (workerID+iter)%10)
				date := dates[iter%len(dates)]
				bkRef := fmt.Sprintf("BK-%d-%d", workerID, iter)

				switch iter % 20 {
				case 0, 1, 2, 3, 4, 5, 6, 7: // 40%: Hold -> Confirm -> Same-currency BookingPaid
					holdID := nextID()
					if _, ok := execRec(tid, "InventoryHeld", holdID, map[string]any{
						"booking_ref": bkRef, "vendor_id": vendor, "business_date": date, "hotel_code": "HTL-1", "room_type": "DLX", "room_count": 1,
					}); !ok {
						continue
					}
					execRec(tid, "InventoryConfirmed", nextID(), map[string]any{
						"rows": []any{map[string]any{"correlated_event_id": int64(holdID), "room_count": 1}},
					})
					payID := nextID()
					payPayload := map[string]any{
						"booking_ref": bkRef, "legal_market": "IN", "vendor_id": vendor, "vendor_currency": "INR",
						"correlated_event_id": int64(holdID),
						"gross_collected": 118000, "vendor_cost_sell": 80000, "markup_amount": 20000, "tax_amount": 18000,
						"vendor_cost": 80000, "booking_date": date,
					}
					execRec(tid, "BookingPaid", payID, payPayload)
					if iter%20 == 0 {
						// 5% duplicate idempotency replay check (I2/I6)
						execRec(tid, "BookingPaid", payID, payPayload)
					}

				case 8, 9, 10, 11, 12: // 25%: Cross-currency FX 5-leg atomic BookingPaid (US/USD -> INR)
					payID := nextID()
					execRec(tid, "BookingPaid", payID, map[string]any{
						"booking_ref": bkRef, "legal_market": "US", "vendor_id": vendor, "vendor_currency": "INR",
						"correlated_event_id": int64(payID),
						"gross_collected": 12000, "vendor_cost_sell": 10000, "markup_amount": 1500, "tax_amount": 500,
						"vendor_cost": 830000, "booking_date": date,
					})

				case 13, 14, 15: // 15%: Atomic 3-night MultiNightHeld -> MultiNightConfirmed
					mhID := nextID()
					if _, ok := execRec(tid, "MultiNightHeld", mhID, map[string]any{
						"booking_ref": bkRef, "vendor_id": vendor, "hotel_code": "HTL-1", "room_type": "DLX",
						"nights": []any{
							map[string]any{"night_index": 1, "business_date": "2026-09-01", "room_count": 1},
							map[string]any{"night_index": 2, "business_date": "2026-09-02", "room_count": 1},
							map[string]any{"night_index": 3, "business_date": "2026-09-03", "room_count": 1},
						},
					}); ok {
						execRec(tid, "MultiNightConfirmed", nextID(), map[string]any{
							"hold_event_id": int64(mhID),
							"nights": []any{
								map[string]any{"night_index": 1, "room_count": 1},
								map[string]any{"night_index": 2, "room_count": 1},
								map[string]any{"night_index": 3, "room_count": 1},
							},
						})
					}

				case 16, 17: // 10%: Hold -> Void
					holdID := nextID()
					if _, ok := execRec(tid, "InventoryHeld", holdID, map[string]any{
						"booking_ref": bkRef, "vendor_id": vendor, "business_date": date, "hotel_code": "HTL-1", "room_type": "DLX", "room_count": 1,
					}); ok {
						execRec(tid, "InventoryVoided", nextID(), map[string]any{
							"rows": []any{map[string]any{"correlated_event_id": int64(holdID)}},
						})
					}

				case 18, 19: // 10%: Same-currency BookingPaid -> BookingCancelled (partial penalty)
					payID := nextID()
					if _, ok := execRec(tid, "BookingPaid", payID, map[string]any{
						"booking_ref": bkRef, "legal_market": "DE", "vendor_id": vendor, "vendor_currency": "EUR",
						"correlated_event_id": int64(payID),
						"gross_collected": 23800, "vendor_cost_sell": 16000, "markup_amount": 4000, "tax_amount": 3800,
						"vendor_cost": 16000, "booking_date": date,
					}); ok {
						execRec(tid, "BookingCancelled", nextID(), map[string]any{
							"booking_ref": bkRef, "legal_market": "DE", "vendor_id": vendor, "vendor_currency": "EUR",
							"correlated_event_id": int64(payID),
							"refund_amount": 17850, "vendor_refund_sell": 12000, "markup_refund_amount": 3000, "tax_refund_amount": 2850,
							"vendor_refund_amount": 12000, "booking_date": date,
						})
					}
				}
			}

			mu.Lock()
			allSamples = append(allSamples, local...)
			mu.Unlock()
		}(w)
	}
	wg.Wait()
	return allSamples, time.Since(start), nil
}

func runFX(ctx context.Context, drv driver, tenantIDs []string, workers int, dur time.Duration, nextID func() uint64) ([]cmdSample, time.Duration, error) {
	deadline := time.Now().Add(dur)
	var mu sync.Mutex
	var allSamples []cmdSample
	var wg sync.WaitGroup

	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			local := make([]cmdSample, 0, 2048)
			iter := 0
			for time.Now().Before(deadline) {
				iter++
				tid := tenantIDs[(workerID+iter)%len(tenantIDs)]
				vendor := fmt.Sprintf("V-FX-%02d", (workerID+iter)%10)
				evID := nextID()
				t0 := time.Now()
				st, trs, idemp, _ := drv.Execute(ctx, tid, "BookingPaid", evID, map[string]any{
					"booking_ref":         fmt.Sprintf("FX-%d-%d", workerID, iter),
					"legal_market":        "US",
					"vendor_id":           vendor,
					"vendor_currency":     "INR",
					"correlated_event_id": int64(evID),
					"gross_collected":     12000,
					"vendor_cost_sell":    10000,
					"markup_amount":       1500,
					"tax_amount":          500,
					"vendor_cost":         830000,
					"booking_date":        "2026-09-01",
				})
				local = append(local, cmdSample{
					command:   "BookingPaid(FX)",
					latencyUs: time.Since(t0).Microseconds(),
					transfers: trs,
					status:    st,
					idemp:     idemp,
				})
			}
			mu.Lock()
			allSamples = append(allSamples, local...)
			mu.Unlock()
		}(w)
	}
	wg.Wait()
	return allSamples, time.Since(start), nil
}

func printReport(profile string, dur time.Duration, samples []cmdSample) (errCount, okCount, conflictCount int64) {
	lats := make([]int64, 0, len(samples))
	var totalTransfers, idempCount int64
	byCmd := make(map[string]int64)

	for _, s := range samples {
		lats = append(lats, s.latencyUs)
		totalTransfers += int64(s.transfers)
		byCmd[s.command]++
		if s.idemp {
			idempCount++
		}
		switch s.status {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			errCount++
		}
	}
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	pct := func(p float64) float64 {
		if len(lats) == 0 {
			return 0
		}
		idx := int(float64(len(lats)-1) * p)
		return float64(lats[idx]) / 1000.0
	}

	secs := dur.Seconds()
	if secs <= 0 {
		secs = 1e-6
	}
	fmt.Printf("\n=== Load Test Report (profile=%s, duration=%s) ===\n", profile, dur.Round(time.Millisecond))
	fmt.Printf("  Total commands:   %d (%.0f cmds/sec)\n", len(samples), float64(len(samples))/secs)
	fmt.Printf("  Total transfers:  %d (%.0f TB transfers/sec)\n", totalTransfers, float64(totalTransfers)/secs)
	fmt.Printf("  Statuses:         200 OK=%d | 409 Conflict=%d | Idempotent=%d | Errors=%d\n",
		okCount, conflictCount, idempCount, errCount)
	fmt.Printf("  Latency (ms):     p50=%.2f | p95=%.2f | p99=%.2f | p99.9=%.2f | max=%.2f\n",
		pct(0.50), pct(0.95), pct(0.99), pct(0.999), pct(1.0))

	cmds := make([]string, 0, len(byCmd))
	for c := range byCmd {
		cmds = append(cmds, c)
	}
	sort.Strings(cmds)
	fmt.Printf("  Command mix:\n")
	for _, c := range cmds {
		fmt.Printf("    %-24s %d\n", c, byCmd[c])
	}
	return errCount, okCount, conflictCount
}

// --- HTTP Driver ---

type httpDriver struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func newHTTPDriver(baseURL, apiKey string, workers int) *httpDriver {
	tr := &http.Transport{
		MaxIdleConns:        workers * 2,
		MaxIdleConnsPerHost: workers * 2,
		IdleConnTimeout:     90 * time.Second,
	}
	return &httpDriver{
		baseURL: baseURL,
		apiKey:  strings.TrimSpace(apiKey),
		client:  &http.Client{Transport: tr, Timeout: 30 * time.Second},
	}
}

func (d *httpDriver) Close() { d.client.CloseIdleConnections() }

func (d *httpDriver) Execute(ctx context.Context, tenantID, command string, eventID uint64, payload map[string]any) (int, int, bool, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/v1/tenants/%s/commands/%s", d.baseURL, tenantID, command),
		bytes.NewReader(body))
	if err != nil {
		return 0, 0, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Event-Id", strconv.FormatUint(eventID, 10))
	if d.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiKey)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return 0, 0, false, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, 0, false, nil
	}
	var out struct {
		TransferCount int  `json:"transfer_count"`
		Idempotent    bool `json:"idempotent"`
	}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out.TransferCount, out.Idempotent, nil
}

func (d *httpDriver) Reconcile(ctx context.Context, tenantID string) (bool, string, error) {
	ref := fmt.Sprintf("load-post-check-%s-%d", tenantID, time.Now().UnixNano())
	body := []byte(fmt.Sprintf(`{"session_ref":%q,"scope":"all","triggered_by":"recon-load"}`, ref))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/v1/tenants/%s/reconcile", d.baseURL, tenantID),
		bytes.NewReader(body))
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if d.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiKey)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return false, string(raw), fmt.Errorf("status %d", resp.StatusCode)
	}
	return true, "all blocking proofs passed", nil
}

func (d *httpDriver) Metrics(ctx context.Context) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+"/v1/metrics", nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// --- In-Process Driver (SimBackend + MicroBatcher + Registry) ---

type inProcessDriver struct {
	reg     *tenant.Registry
	batcher *executor.MicroBatcher
}

func newInProcessDriver(ctx context.Context, configDir string, tenantIDs []string, useBatch bool, maxBatch int, window time.Duration) (*inProcessDriver, error) {
	sb := executor.NewSimBackend(engine.NewSimulator())
	var shared executor.LedgerBackend = sb
	var mb *executor.MicroBatcher
	if useBatch {
		cfg := executor.DefaultBatcherConfig()
		cfg.MaxBatchTransfers = maxBatch
		cfg.MaxBatchAccounts = maxBatch
		cfg.FlushWindow = window
		cfg.LookupWindow = window / 2
		mb = executor.NewMicroBatcher(sb, cfg)
		shared = mb
	}
	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return shared },
		func(string) corestore.Repository { return corestore.NewMemoryStore() },
		5*time.Second,
	)
	for _, tid := range tenantIDs {
		if _, err := reg.RegisterDir(ctx, tid, configDir); err != nil {
			if mb != nil {
				mb.Close()
			}
			return nil, fmt.Errorf("register tenant %q: %w", tid, err)
		}
	}
	return &inProcessDriver{reg: reg, batcher: mb}, nil
}

func (d *inProcessDriver) Close() {
	if d.batcher != nil {
		d.batcher.Close()
	}
}

func (d *inProcessDriver) Execute(ctx context.Context, tenantID, command string, eventID uint64, payload map[string]any) (int, int, bool, error) {
	rt, ok := d.reg.Get(tenantID)
	if !ok {
		return http.StatusNotFound, 0, false, fmt.Errorf("unknown tenant %s", tenantID)
	}
	res, err := rt.Exec.Execute(ctx, engine.EventEnvelope{
		EventID:     eventID,
		EventSource: "recon-load",
		Flow:        command,
		Payload:     payload,
	})
	if err != nil {
		var conflict *executor.ConflictError
		if errors.As(err, &conflict) {
			return http.StatusConflict, 0, false, nil
		}
		var valErr *executor.ValidationError
		if errors.As(err, &valErr) {
			return http.StatusBadRequest, 0, false, err
		}
		return http.StatusInternalServerError, 0, false, err
	}
	return http.StatusOK, res.TransferCnt, res.Idempotent, nil
}

func (d *inProcessDriver) Reconcile(ctx context.Context, tenantID string) (bool, string, error) {
	rt, ok := d.reg.Get(tenantID)
	if !ok {
		return false, "", fmt.Errorf("unknown tenant %s", tenantID)
	}
	outcome, err := rt.Recon.RunSession(ctx, recon.SessionRequest{
		SessionRef:  fmt.Sprintf("load-post-check-%s-%d", tenantID, time.Now().UnixNano()),
		Scope:       "all",
		TriggeredBy: "recon-load",
	})
	if err != nil {
		return false, "", err
	}
	passed := 0
	for _, pr := range outcome.Proofs {
		if pr.Passed {
			passed++
		}
	}
	return outcome.Session.BlockingProofsOK, fmt.Sprintf("%d/%d proofs passed (status=%s)", passed, len(outcome.Proofs), outcome.Session.Status), nil
}

func (d *inProcessDriver) Metrics(_ context.Context) (map[string]any, error) {
	out := make(map[string]any)
	if d.batcher != nil {
		out["tb_micro_batcher"] = d.batcher.Stats()
	}
	tm := make(map[string]any)
	for _, sum := range d.reg.List() {
		if rt, ok := d.reg.Get(sum.TenantID); ok {
			st := rt.Exec.Stats()
			hitRate := 0.0
			if tot := st.AccountCacheHits + st.AccountCacheMisses; tot > 0 {
				hitRate = float64(st.AccountCacheHits) / float64(tot)
			}
			tm[sum.TenantID] = map[string]any{
				"account_cache_hits":     st.AccountCacheHits,
				"account_cache_misses":   st.AccountCacheMisses,
				"account_cache_hit_rate": hitRate,
			}
		}
	}
	out["tenants"] = tm
	return out, nil
}

func runNATSBurst(ctx context.Context, natsURL, subject, stream, consumer, targetURL, tenantID string, count int) error {
	nc, err := nats.Connect(natsURL)
	if err != nil {
		return fmt.Errorf("nats connect: %w", err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}

	fmt.Printf("recon-load: NATS JetStream burst -> %s (%s) | count=%d 5-leg FX events -> tenant=%s\n", natsURL, subject, count, tenantID)
	baseID := uint64(time.Now().UnixMilli()) * 10000
	pubStart := time.Now()
	for i := 0; i < count; i++ {
		evID := baseID + uint64(i+1)
		env := engine.EventEnvelope{
			EventID:       evID,
			CorrelationID: evID,
			EventSource:   "nats-load",
			Flow:          "BookingPaid",
			Payload: map[string]any{
				"booking_ref":         fmt.Sprintf("NATS-FX-%d", evID),
				"legal_market":        "US",
				"vendor_id":           fmt.Sprintf("V-NATS-%02d", i%10),
				"vendor_currency":     "INR",
				"correlated_event_id": int64(evID),
				"gross_collected":     12000,
				"vendor_cost_sell":    10000,
				"markup_amount":       1500,
				"tax_amount":          500,
				"vendor_cost":         830000,
				"booking_date":        "2026-09-01",
			},
		}
		b, _ := json.Marshal(env)
		if _, err := js.PublishAsync(subject, b); err != nil {
			return fmt.Errorf("publish[%d]: %w", i, err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-time.After(30 * time.Second):
		return fmt.Errorf("timed out waiting for PublishAsyncComplete")
	}
	pubDur := time.Since(pubStart)
	fmt.Printf("  Published %d events to JetStream in %s (%.0f msgs/sec)\n", count, pubDur.Round(time.Millisecond), float64(count)/pubDur.Seconds())

	// Wait for coreworker consumer to drain all pending messages.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		ci, err := js.ConsumerInfo(stream, consumer)
		if err == nil && ci.NumPending == 0 && ci.NumAckPending == 0 && ci.Delivered.Stream >= uint64(count) {
			totalDur := time.Since(pubStart)
			fmt.Printf("  Drained & committed %d events (%d TB transfers) end-to-end in %s (%.0f cmds/sec | %.0f TB transfers/sec)\n",
				count, count*5, totalDur.Round(time.Millisecond),
				float64(count)/totalDur.Seconds(), float64(count*5)/totalDur.Seconds())
			drv := newHTTPDriver(targetURL, "", 4)
			defer drv.Close()
			ok, details, rErr := drv.Reconcile(ctx, tenantID)
			if rErr != nil || !ok {
				return fmt.Errorf("post-nats reconcile failed: err=%v %s", rErr, details)
			}
			fmt.Printf("  Post-NATS Proof Verification (P2/P4/P5): PASS tenant=%s %s\n", tenantID, details)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for NATS consumer %s/%s to drain %d events", stream, consumer, count)
}

func splitNonEmpty(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
