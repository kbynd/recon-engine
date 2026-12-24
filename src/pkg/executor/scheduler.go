package executor

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/travel-recon/recon/pkg/engine"
)

// scheduledEventIDOffset namespaces scheduler-generated event IDs into the
// upper positive int64 range so they never collide with normal source event IDs
// while remaining deterministic across retries.
const scheduledEventIDOffset uint64 = 1 << 60

// Scheduler polls Repository.ListDueScheduledActions and executes expired
// delayed actions (e.g., Invariant I5: auto-voiding expired HOLD transfers).
type Scheduler struct {
	exec     *Executor
	interval time.Duration
}

// NewScheduler creates a durable TTL Scheduler backed by exec.
func NewScheduler(exec *Executor, pollInterval time.Duration) *Scheduler {
	if pollInterval <= 0 {
		pollInterval = 5 * time.Second
	}
	return &Scheduler{exec: exec, interval: pollInterval}
}

// Run polls for due scheduled actions until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.ProcessDue(ctx, time.Now().UTC()); err != nil {
				log.Printf("scheduler: ProcessDue: %v", err)
			}
		}
	}
}

// ProcessDue executes all PENDING scheduled_actions with fire_at <= now.
// Returns the number of actions processed (fired or cancelled as already settled).
func (s *Scheduler) ProcessDue(ctx context.Context, now time.Time) (int, error) {
	due, err := s.exec.Repo().ListDueScheduledActions(ctx, now, 100)
	if err != nil {
		return 0, err
	}
	processed := 0
	for _, row := range due {
		env := engine.EventEnvelope{
			EventID:       scheduledEventIDOffset + row.SourceEventID,
			CorrelationID: row.SourceEventID,
			EventSource:   "core-scheduler",
			Flow:          row.TargetFlow,
			Timestamp:     now,
			Payload:       row.Payload,
		}
		_, execErr := s.exec.Execute(ctx, env)
		if execErr == nil {
			_ = s.exec.Repo().MarkScheduledAction(ctx, row.ID, "FIRED", "")
			processed++
			continue
		}
		var conflict *ConflictError
		if errors.As(execErr, &conflict) {
			// Benign: e.g. the pending hold was already posted or voided before TTL fired.
			_ = s.exec.Repo().MarkScheduledAction(ctx, row.ID, "CANCELLED", execErr.Error())
			processed++
			continue
		}
		var valErr *ValidationError
		if errors.As(execErr, &valErr) {
			_ = s.exec.Repo().MarkScheduledAction(ctx, row.ID, "FAILED", execErr.Error())
			processed++
			continue
		}
		// Transient error: leave PENDING so next poll retries.
		log.Printf("scheduler: action %d (source=%d flow=%s) transient error: %v",
			row.ID, row.SourceEventID, row.TargetFlow, execErr)
	}
	return processed, nil
}
