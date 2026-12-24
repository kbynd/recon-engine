package executor

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
)

// SweepStats summarizes one PendingSweeper pass.
type SweepStats struct {
	Scanned int `json:"scanned"`
	Healed  int `json:"healed"`  // Window B: found in TB, healed forward to COMMITTED + outbox + schedule
	Failed  int `json:"failed"`  // Window A: not found in TB, marked FAILED
	Errors  int `json:"errors"`  // transient lookup/DB error (will retry next pass)
}

// PendingSweeper resolves stranded PENDING ledger_events rows left behind if a
// process crashes between Postgres UpsertPendingEvent and CommitEvent:
//   - Crash Window B (TB already committed transfers, PG still PENDING):
//     LookupTransfers confirms TB has the deterministic transfer IDs -> heals
//     forward by running CommitEvent (COMMITTED + 1x tb_cdc_outbox + 1x
//     scheduled_actions) without mutating TB!
//   - Crash Window A (crashed before TB applied transfers):
//     LookupTransfers confirms TB does NOT have the transfers -> marks the
//     abandoned row FAILED so it does not linger as PENDING.
type PendingSweeper struct {
	exec       *Executor
	interval   time.Duration
	staleAfter time.Duration
}

// NewPendingSweeper creates a PendingSweeper for exec.
func NewPendingSweeper(exec *Executor, interval, staleAfter time.Duration) *PendingSweeper {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	if staleAfter <= 0 {
		staleAfter = 30 * time.Second
	}
	return &PendingSweeper{
		exec:       exec,
		interval:   interval,
		staleAfter: staleAfter,
	}
}

// Run polls for stale PENDING events until ctx is cancelled.
func (s *PendingSweeper) Run(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			st, err := s.Sweep(ctx, time.Now().UTC())
			if err != nil {
				log.Printf("pending-sweeper: sweep error: %v", err)
			} else if st.Healed > 0 || st.Failed > 0 {
				log.Printf("pending-sweeper: scanned=%d healed=%d failed=%d errors=%d",
					st.Scanned, st.Healed, st.Failed, st.Errors)
			}
		}
	}
}

// Sweep inspects PENDING events older than (now - staleAfter) and reconciles
// each against TigerBeetle via LookupTransfers.
func (s *PendingSweeper) Sweep(ctx context.Context, now time.Time) (SweepStats, error) {
	cutoff := now.Add(-s.staleAfter)
	stale, err := s.exec.Repo().ListStalePendingEvents(ctx, cutoff, 100)
	if err != nil {
		return SweepStats{}, err
	}
	stats := SweepStats{Scanned: len(stale)}
	eng := s.exec.Engine()

	for _, ev := range stale {
		ts := ev.EventTimestamp
		if ts.IsZero() {
			ts = ev.CreatedAt
		}
		env := engine.EventEnvelope{
			EventID:       ev.EventID,
			CorrelationID: ev.CorrelationID,
			EventSource:   ev.EventSource,
			Flow:          ev.FlowName,
			Timestamp:     ts,
			Payload:       ev.Payload,
		}
		buildRes, bErr := eng.Build(env)
		if bErr != nil {
			// Invalid/unbuildable payload that never reached TB.
			if fErr := s.exec.Repo().FailEvent(ctx, ev.EventID, "sweeper build failed: "+bErr.Error()); fErr != nil && !errors.Is(fErr, corestore.ErrImmutableCommittedEvent) {
				stats.Errors++
			} else {
				stats.Failed++
			}
			continue
		}

		if len(buildRes.Plan.Transfers) == 0 {
			if _, cErr := s.exec.commitBuildResult(ctx, env, buildRes); cErr != nil {
				stats.Errors++
			} else {
				stats.Healed++
			}
			continue
		}

		// Look up all deterministic transfer IDs for this event in TigerBeetle.
		ids := make([]types.Uint128, len(buildRes.Plan.Transfers))
		for i, tr := range buildRes.Plan.Transfers {
			ids[i] = tr.ID
		}
		found, lErr := s.exec.Backend().LookupTransfers(ids)
		if lErr != nil {
			stats.Errors++
			continue
		}

		if len(found) == len(ids) {
			// Crash Window B: TigerBeetle ALREADY committed all transfers!
			// Ensure tb_account_map is populated (I1), verify post_checks, and
			// heal forward to COMMITTED + outbox + scheduled_actions.
			if err := s.exec.Repo().UpsertAccountMap(ctx, buildRes.Plan.AccountMetas); err != nil {
				stats.Errors++
				continue
			}
			if _, cErr := s.exec.commitBuildResult(ctx, env, buildRes); cErr != nil {
				stats.Errors++
				continue
			}
			stats.Healed++
		} else if len(found) == 0 {
			// Crash Window A: TigerBeetle never committed this event.
			if fErr := s.exec.Repo().FailEvent(ctx, ev.EventID, "sweeper: abandoned pending event before TigerBeetle commit"); fErr != nil && !errors.Is(fErr, corestore.ErrImmutableCommittedEvent) {
				stats.Errors++
				continue
			}
			stats.Failed++
		} else {
			// Should be impossible for linked chains; log/count as error for operator inspection.
			log.Printf("pending-sweeper: partial TB commit detected for event_id=%d (%d/%d transfers found)",
				ev.EventID, len(found), len(ids))
			stats.Errors++
		}
	}
	return stats, nil
}
