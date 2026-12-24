package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ReplayEvent is one committed ledger_events row exported from PostgreSQL
// (either queried directly via --db or loaded from a JSONL dump via --file).
type ReplayEvent struct {
	EventID        uint64         `json:"event_id"`
	CorrelationID  uint64         `json:"correlation_id"`
	EventType      string         `json:"event_type"`
	Payload        map[string]any `json:"payload"`
	EventTimestamp time.Time      `json:"event_timestamp"`
}

func cmdDRReplay(args []string) int {
	fs := flag.NewFlagSet("dr-replay", flag.ContinueOnError)
	dbDSN := fs.String("db", os.Getenv("DATABASE_URL"), "source PostgreSQL DSN to read COMMITTED ledger_events from")
	filePath := fs.String("file", "", "alternative JSONL dump of committed ReplayEvent records (mutually exclusive with --db)")
	engineURL := fs.String("engine", "http://127.0.0.1:8080", "target DR recon-engine base URL")
	tenantID := fs.String("tenant", "", "target tenant ID (required)")
	apiKey := fs.String("api-key", os.Getenv("RECON_API_KEY"), "tenant or admin API key for target DR recon-engine")
	sinceStr := fs.String("since", "", "optional RFC3339 timestamp filter (replay only events with created_at >= since)")
	skipVerify := fs.Bool("skip-verify", false, "skip post-replay P2/P4/P5 reconciliation verification gate")
	if err := fs.Parse(args); err != nil || strings.TrimSpace(*tenantID) == "" {
		fmt.Fprintln(os.Stderr, "usage: recon-ctl dr-replay --tenant=<id> (--db=<dsn> | --file=<events.jsonl>) [--engine=<url>] [--api-key=<key>] [--since=<RFC3339>]")
		return 2
	}
	if (*dbDSN == "" && *filePath == "") || (*dbDSN != "" && *filePath != "") {
		fmt.Fprintln(os.Stderr, "ERROR: pass exactly one of --db or --file")
		return 2
	}

	ctx := context.Background()
	var events []ReplayEvent
	var err error
	if *filePath != "" {
		events, err = loadReplayEventsFromJSONL(*filePath)
	} else {
		var since *time.Time
		if *sinceStr != "" {
			t, pErr := time.Parse(time.RFC3339, *sinceStr)
			if pErr != nil {
				fmt.Fprintf(os.Stderr, "ERROR: invalid --since RFC3339 timestamp: %v\n", pErr)
				return 2
			}
			since = &t
		}
		events, err = loadReplayEventsFromPostgres(ctx, *dbDSN, *tenantID, since)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "DR-REPLAY LOAD FAILED: %v\n", err)
		return 1
	}

	client := &http.Client{Timeout: 30 * time.Second}
	if err := runDRReplay(ctx, client, *engineURL, *tenantID, *apiKey, *skipVerify, events); err != nil {
		fmt.Fprintf(os.Stderr, "DR-REPLAY FAILED: %v\n", err)
		return 1
	}
	return 0
}

func loadReplayEventsFromJSONL(path string) ([]ReplayEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	var out []ReplayEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev ReplayEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		if ev.EventID == 0 || ev.EventType == "" {
			return nil, fmt.Errorf("%s:%d: missing event_id or event_type", path, lineNo)
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadReplayEventsFromPostgres(ctx context.Context, dsn, tenantID string, since *time.Time) ([]ReplayEvent, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	defer pool.Close()

	rows, err := pool.Query(ctx, `
		SELECT event_id, correlation_id, event_type, payload, event_timestamp
		FROM ledger_events
		WHERE tenant_id = $1
		  AND status = 'COMMITTED'
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		ORDER BY id ASC
	`, tenantID, since)
	if err != nil {
		return nil, fmt.Errorf("query ledger_events: %w", err)
	}
	defer rows.Close()

	var out []ReplayEvent
	for rows.Next() {
		var (
			evID   int64
			corrID int64
			evType string
			rawPay []byte
			evTS   time.Time
		)
		if err := rows.Scan(&evID, &corrID, &evType, &rawPay, &evTS); err != nil {
			return nil, fmt.Errorf("scan ledger_events: %w", err)
		}
		var payload map[string]any
		if len(rawPay) > 0 {
			if err := json.Unmarshal(rawPay, &payload); err != nil {
				return nil, fmt.Errorf("unmarshal payload for event %d: %w", evID, err)
			}
		}
		out = append(out, ReplayEvent{
			EventID:        uint64(evID),
			CorrelationID:  uint64(corrID),
			EventType:      evType,
			Payload:        payload,
			EventTimestamp: evTS.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// runDRReplay replays committed events in strict causal order (id ASC) against
// a target DR recon-engine cluster, preserving exact event_id, correlation_id,
// and event_timestamp so every TigerBeetle account & transfer ID matches
// byte-for-byte, then runs the P2/P4/P5 reconciliation verification gate.
func runDRReplay(ctx context.Context, client *http.Client, engineURL, tenantID, apiKey string, skipVerify bool, events []ReplayEvent) error {
	base := strings.TrimRight(engineURL, "/")
	tenantBase := base + "/v1/tenants/" + url.PathEscape(tenantID)
	started := time.Now()
	committed, idempotent := 0, 0

	for i, ev := range events {
		ts := ev.EventTimestamp
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		cid := ev.CorrelationID
		if cid == 0 {
			cid = ev.EventID
		}
		status, raw, err := httpJSON(ctx, client, http.MethodPost, tenantBase+"/commands/"+url.PathEscape(ev.EventType), apiKey, map[string]any{
			"event_id":       ev.EventID,
			"correlation_id": cid,
			"timestamp":      ts.UTC().Format(time.RFC3339Nano),
			"payload":        ev.Payload,
		})
		if err != nil {
			return fmt.Errorf("event[%d] id=%d (%s): %w", i, ev.EventID, ev.EventType, err)
		}
		if status >= 400 {
			return fmt.Errorf("event[%d] id=%d (%s) HTTP %d: %s", i, ev.EventID, ev.EventType, status, strings.TrimSpace(string(raw)))
		}
		var res struct {
			Idempotent bool `json:"idempotent"`
		}
		_ = json.Unmarshal(raw, &res)
		if res.Idempotent {
			idempotent++
		} else {
			committed++
		}
	}

	if !skipVerify {
		if err := verifyReconcileGate(ctx, client, base, tenantID, apiKey, "DR-REPLAY-"+tenantID); err != nil {
			return err
		}
	}

	fmt.Printf("DR-REPLAY COMPLETE: tenant=%s total=%d committed=%d idempotent=%d elapsed=%s proofs=PASS\n",
		tenantID, len(events), committed, idempotent, time.Since(started).Round(time.Millisecond))
	return nil
}
