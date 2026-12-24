package coreworker

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
)

// TenantResolver maps a tenant ID to its isolated Executor.
type TenantResolver func(tenantID string) (*executor.Executor, bool)

// MultiTenantWorker consumes JetStream messages from a wildcard subject
// (e.g. "recon.events.>") and routes each message to the matching tenant's
// Executor based on either the "X-Tenant-Id" NATS header or the subject suffix
// after subjectPrefix (e.g. "recon.events.travel-in" -> "travel-in").
// Messages with no tenant suffix fall back to defaultTenant.
type MultiTenantWorker struct {
	sub           *nats.Subscription
	subjectPrefix string
	defaultTenant string
	resolve       TenantResolver
	batchSize     int
	maxWait       time.Duration
}

// NewMultiTenant creates a MultiTenantWorker routing JetStream events to any
// registered tenant (including tenants onboarded live after startup).
func NewMultiTenant(sub *nats.Subscription, subjectPrefix, defaultTenant string, resolve TenantResolver) *MultiTenantWorker {
	return &MultiTenantWorker{
		sub:           sub,
		subjectPrefix: strings.TrimSuffix(subjectPrefix, "."),
		defaultTenant: defaultTenant,
		resolve:       resolve,
		batchSize:     DefaultBatchSize,
		maxWait:       DefaultMaxWait,
	}
}

func (w *MultiTenantWorker) WithBatchSize(n int) *MultiTenantWorker        { w.batchSize = n; return w }
func (w *MultiTenantWorker) WithMaxWait(d time.Duration) *MultiTenantWorker { w.maxWait = d; return w }

// Run consumes messages until ctx is cancelled.
func (w *MultiTenantWorker) Run(ctx context.Context) {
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
			log.Printf("coreworker(multi): fetch: %v — retrying in 1s", err)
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

// ProcessMessages groups messages by target tenant and executes each tenant's
// wave via ExecuteBatch.
func (w *MultiTenantWorker) ProcessMessages(ctx context.Context, msgs []*nats.Msg) {
	type bucket struct {
		exec *executor.Executor
		msgs []*nats.Msg
		envs []engine.EventEnvelope
	}
	byTenant := make(map[string]*bucket)

	for _, msg := range msgs {
		var env engine.EventEnvelope
		if err := json.Unmarshal(msg.Data, &env); err != nil {
			log.Printf("coreworker(multi): DEAD-LETTER bad JSON: %v", err)
			_ = msg.Term()
			continue
		}
		if env.Flow == "" {
			log.Printf("coreworker(multi): DEAD-LETTER missing flow field")
			_ = msg.Term()
			continue
		}
		tid := w.extractTenantID(msg)
		exec, ok := w.resolve(tid)
		if !ok {
			log.Printf("coreworker(multi): DEAD-LETTER unknown tenant %q (subject=%s)", tid, msg.Subject)
			_ = msg.Term()
			continue
		}
		b := byTenant[tid]
		if b == nil {
			b = &bucket{exec: exec}
			byTenant[tid] = b
		}
		b.msgs = append(b.msgs, msg)
		b.envs = append(b.envs, env)
	}

	for tid, b := range byTenant {
		errs := b.exec.ExecuteBatch(ctx, b.envs)
		for i, err := range errs {
			msg := b.msgs[i]
			if err == nil {
				_ = msg.Ack()
				continue
			}
			var valErr *executor.ValidationError
			var conflictErr *executor.ConflictError
			var postErr *executor.PostCheckError
			if errors.As(err, &valErr) || errors.As(err, &conflictErr) || errors.As(err, &postErr) {
				log.Printf("coreworker(multi): DEAD-LETTER tenant=%s event_id=%d flow=%s: %v", tid, b.envs[i].EventID, b.envs[i].Flow, err)
				_ = msg.Term()
				continue
			}
			log.Printf("coreworker(multi): transient error tenant=%s event_id=%d flow=%s (will retry): %v", tid, b.envs[i].EventID, b.envs[i].Flow, err)
		}
	}
}

func (w *MultiTenantWorker) extractTenantID(msg *nats.Msg) string {
	if msg.Header != nil {
		if hdr := strings.TrimSpace(msg.Header.Get("X-Tenant-Id")); hdr != "" {
			return hdr
		}
	}
	prefix := w.subjectPrefix + "."
	if strings.HasPrefix(msg.Subject, prefix) {
		rest := strings.TrimPrefix(msg.Subject, prefix)
		if dot := strings.IndexByte(rest, '.'); dot >= 0 {
			rest = rest[:dot]
		}
		if rest != "" {
			return rest
		}
	}
	return w.defaultTenant
}
