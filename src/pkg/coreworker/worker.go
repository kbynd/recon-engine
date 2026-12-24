// Package coreworker consumes generic EventEnvelope JSON messages from NATS
// JetStream and processes them in dependency-ordered batches via pkg/executor.
// Unlike the legacy worker, it NEVER mutates publisher event_id values — so
// cross-event correlations (Hold -> Confirm/Void -> Paid -> Cancel -> Settle)
// remain intact while satisfying Invariants I1–I7.
package coreworker

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
)

const (
	DefaultBatchSize = 500
	DefaultMaxWait   = 100 * time.Millisecond
)

// Worker pulls EventEnvelope messages from a JetStream subscription and
// delegates execution to executor.Executor.
type Worker struct {
	sub       *nats.Subscription
	exec      *executor.Executor
	batchSize int
	maxWait   time.Duration
}

// New creates a generic JetStream Worker backed by exec.
func New(sub *nats.Subscription, exec *executor.Executor) *Worker {
	return &Worker{
		sub:       sub,
		exec:      exec,
		batchSize: DefaultBatchSize,
		maxWait:   DefaultMaxWait,
	}
}

func (w *Worker) WithBatchSize(n int) *Worker        { w.batchSize = n; return w }
func (w *Worker) WithMaxWait(d time.Duration) *Worker { w.maxWait = d; return w }

// Run consumes messages until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		msgs, err := w.sub.Fetch(w.batchSize, nats.MaxWait(w.maxWait))
		if errors.Is(err, nats.ErrTimeout) || len(msgs) == 0 {
			continue
		}
		if err != nil {
			log.Printf("coreworker: fetch: %v — retrying in 1s", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		w.ProcessMessages(ctx, msgs)
	}
}

// ProcessMessages decodes, executes in dependency-safe passes, and acks/terms
// each message according to permanent vs transient error semantics.
func (w *Worker) ProcessMessages(ctx context.Context, msgs []*nats.Msg) {
	validMsgs := make([]*nats.Msg, 0, len(msgs))
	envs := make([]engine.EventEnvelope, 0, len(msgs))

	for _, msg := range msgs {
		var env engine.EventEnvelope
		if err := json.Unmarshal(msg.Data, &env); err != nil {
			log.Printf("coreworker: DEAD-LETTER bad JSON: %v", err)
			_ = msg.Term()
			continue
		}
		if env.Flow == "" {
			log.Printf("coreworker: DEAD-LETTER missing flow field")
			_ = msg.Term()
			continue
		}
		validMsgs = append(validMsgs, msg)
		envs = append(envs, env)
	}

	if len(envs) == 0 {
		return
	}

	errs := w.exec.ExecuteBatch(ctx, envs)
	for i, err := range errs {
		msg := validMsgs[i]
		if err == nil {
			_ = msg.Ack()
			continue
		}
		var valErr *executor.ValidationError
		var conflictErr *executor.ConflictError
		var postErr *executor.PostCheckError
		if errors.As(err, &valErr) || errors.As(err, &conflictErr) || errors.As(err, &postErr) {
			log.Printf("coreworker: DEAD-LETTER event_id=%d flow=%s: %v", envs[i].EventID, envs[i].Flow, err)
			_ = msg.Term()
			continue
		}
		// Transient backend/DB failure: leave unacked so JetStream redelivers safely (idempotent).
		log.Printf("coreworker: transient error event_id=%d flow=%s (will retry): %v", envs[i].EventID, envs[i].Flow, err)
	}
}
