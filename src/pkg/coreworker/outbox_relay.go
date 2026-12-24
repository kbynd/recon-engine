package coreworker

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/travel-recon/recon/pkg/corestore"
)

// OutboxTenantSource lists all registered tenants and their repositories for
// the CDC outbox relay.
type OutboxTenantSource func() []TenantRepo

// TenantRepo pairs a tenant ID with its scoped corestore.Repository.
type TenantRepo struct {
	TenantID string
	Repo     corestore.Repository
}

// CDCEvent is the JSON payload published to JetStream subject
// "<prefix>.<tenant>.<flow>" by OutboxRelay.
type CDCEvent struct {
	OutboxID        int64          `json:"outbox_id"`
	TenantID        string         `json:"tenant_id"`
	EventID         uint64         `json:"event_id"`
	FlowName        string         `json:"flow_name"`
	TBTransferID    string         `json:"tb_transfer_id"`
	Ledger          uint32         `json:"ledger"`
	Amount          uint64         `json:"amount"`
	DebitAccountID  string         `json:"debit_account_id"`
	CreditAccountID string         `json:"credit_account_id"`
	TransferCode    uint16         `json:"transfer_code"`
	UserData128     string         `json:"user_data_128"`
	Payload         map[string]any `json:"payload"`
	CreatedAt       time.Time      `json:"created_at"`
}

// OutboxRelay drains unpublished tb_cdc_outbox rows across all tenants and
// publishes them to NATS JetStream with deterministic Nats-Msg-Id deduplication
// before marking them published = true.
type OutboxRelay struct {
	js            nats.JetStreamContext
	subjectPrefix string
	source        OutboxTenantSource
	interval      time.Duration
	batchSize     int
}

// NewOutboxRelay creates a JetStream CDC OutboxRelay.
func NewOutboxRelay(js nats.JetStreamContext, subjectPrefix string, source OutboxTenantSource, interval time.Duration) *OutboxRelay {
	if subjectPrefix == "" {
		subjectPrefix = "recon.cdc"
	}
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	return &OutboxRelay{
		js:            js,
		subjectPrefix: subjectPrefix,
		source:        source,
		interval:      interval,
		batchSize:     500,
	}
}

// Run polls and relays unpublished outbox entries until ctx is cancelled.
func (r *OutboxRelay) Run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := r.RelayOnce(ctx); err != nil {
				log.Printf("outbox-relay: %v", err)
			}
		}
	}
}

// RelayOnce drains up to batchSize unpublished rows per tenant and publishes
// them to JetStream with deduplication message IDs.
func (r *OutboxRelay) RelayOnce(ctx context.Context) (int, error) {
	total := 0
	for _, tr := range r.source() {
		entries, err := tr.Repo.ListUnpublishedOutbox(ctx, r.batchSize)
		if err != nil {
			return total, fmt.Errorf("tenant %q list outbox: %w", tr.TenantID, err)
		}
		if len(entries) == 0 {
			continue
		}
		publishedIDs := make([]int64, 0, len(entries))
		for _, ob := range entries {
			tidHex := hex.EncodeToString(ob.TBTransferID)
			ev := CDCEvent{
				OutboxID:        ob.ID,
				TenantID:        tr.TenantID,
				EventID:         ob.EventID,
				FlowName:        ob.FlowName,
				TBTransferID:    tidHex,
				Ledger:          ob.Ledger,
				Amount:          ob.Amount,
				DebitAccountID:  hex.EncodeToString(ob.DebitAccountID),
				CreditAccountID: hex.EncodeToString(ob.CreditAccountID),
				TransferCode:    ob.TransferCode,
				UserData128:     hex.EncodeToString(ob.UserData128),
				Payload:         ob.Payload,
				CreatedAt:       ob.CreatedAt,
			}
			data, err := json.Marshal(ev)
			if err != nil {
				return total, fmt.Errorf("marshal cdc outbox %d: %w", ob.ID, err)
			}
			subj := fmt.Sprintf("%s.%s.%s", r.subjectPrefix, tr.TenantID, ob.FlowName)
			msgID := fmt.Sprintf("%s-%s", tr.TenantID, tidHex)
			if _, err := r.js.Publish(subj, data, nats.MsgId(msgID)); err != nil {
				// Mark whatever succeeded so far before returning transient error.
				if len(publishedIDs) > 0 {
					_ = tr.Repo.MarkOutboxPublished(ctx, publishedIDs)
					total += len(publishedIDs)
				}
				return total, fmt.Errorf("publish %s: %w", subj, err)
			}
			publishedIDs = append(publishedIDs, ob.ID)
		}
		if err := tr.Repo.MarkOutboxPublished(ctx, publishedIDs); err != nil {
			return total, fmt.Errorf("tenant %q mark outbox published: %w", tr.TenantID, err)
		}
		total += len(publishedIDs)
	}
	return total, nil
}
