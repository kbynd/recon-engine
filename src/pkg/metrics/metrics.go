// Package metrics exposes Prometheus instrumentation for recon-engine:
// HTTP request rates & latencies, per-tenant business command counts/transfers,
// reconciliation proof pass/fail counters, live TigerBeetle MicroBatcher &
// account cache gauges/counters, and Go runtime/process collectors.
package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/travel-recon/recon/pkg/executor"
)

// TenantSnapshot provides live per-tenant counters scraped on /metrics.
type TenantSnapshot struct {
	TenantID          string
	ExecStats         executor.ExecutorStats
	BatchStats        *executor.BatcherStats
	OutboxUnpublished int64
	ScheduledPending  int64
}

// SnapshotFunc returns live runtime snapshots across all registered tenants.
type SnapshotFunc func() []TenantSnapshot

// Collector holds an isolated Prometheus Registry and all recon-engine metrics.
type Collector struct {
	reg *prometheus.Registry

	httpRequests   *prometheus.CounterVec
	httpDuration   *prometheus.HistogramVec
	commands       *prometheus.CounterVec
	cmdTransfers   *prometheus.CounterVec
	proofRuns      *prometheus.CounterVec
	outboxRelayed  *prometheus.CounterVec
	sweeperActions *prometheus.CounterVec
}

// New creates a Collector with an isolated Prometheus registry. snapshotFn may
// be nil if live runtime gauges are not needed.
func New(snapshotFn SnapshotFunc) *Collector {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	c := &Collector{
		reg: reg,
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "recon_http_requests_total",
			Help: "Total HTTP requests served by recon-engine.",
		}, []string{"tenant", "handler", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "recon_http_request_duration_seconds",
			Help:    "HTTP request latency distribution in seconds.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0},
		}, []string{"tenant", "handler"}),
		commands: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "recon_commands_total",
			Help: "Total business commands executed, partitioned by tenant, command, and outcome.",
		}, []string{"tenant", "command", "outcome"}),
		cmdTransfers: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "recon_command_transfers_total",
			Help: "Total TigerBeetle transfers committed by tenant and command.",
		}, []string{"tenant", "command"}),
		proofRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "recon_proof_runs_total",
			Help: "Total reconciliation proof evaluations by tenant, proof name, and result.",
		}, []string{"tenant", "proof", "passed"}),
		outboxRelayed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "recon_outbox_relayed_total",
			Help: "Total CDC outbox entries acknowledged or relayed to NATS.",
		}, []string{"tenant"}),
		sweeperActions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "recon_pending_sweeper_total",
			Help: "Total stale PENDING ledger events resolved by PendingSweeper.",
		}, []string{"outcome"}),
	}

	reg.MustRegister(
		c.httpRequests,
		c.httpDuration,
		c.commands,
		c.cmdTransfers,
		c.proofRuns,
		c.outboxRelayed,
		c.sweeperActions,
	)

	if snapshotFn != nil {
		reg.MustRegister(&runtimeCollector{snap: snapshotFn})
	}
	return c
}

// Handler returns the Prometheus HTTP scrape handler (GET /metrics).
func (c *Collector) Handler() http.Handler {
	return promhttp.HandlerFor(c.reg, promhttp.HandlerOpts{})
}

func (c *Collector) ObserveHTTP(tenant, handler string, status int, d time.Duration) {
	if c == nil {
		return
	}
	if tenant == "" {
		tenant = "global"
	}
	c.httpRequests.WithLabelValues(tenant, handler, strconv.Itoa(status)).Inc()
	c.httpDuration.WithLabelValues(tenant, handler).Observe(d.Seconds())
}

func (c *Collector) ObserveCommand(tenant, command, outcome string, transfers int) {
	if c == nil {
		return
	}
	c.commands.WithLabelValues(tenant, command, outcome).Inc()
	if transfers > 0 {
		c.cmdTransfers.WithLabelValues(tenant, command).Add(float64(transfers))
	}
}

func (c *Collector) ObserveProof(tenant, proof string, passed bool) {
	if c == nil {
		return
	}
	c.proofRuns.WithLabelValues(tenant, proof, strconv.FormatBool(passed)).Inc()
}

func (c *Collector) ObserveOutboxAck(tenant string, count int) {
	if c == nil || count <= 0 {
		return
	}
	c.outboxRelayed.WithLabelValues(tenant).Add(float64(count))
}

func (c *Collector) ObserveSweep(st executor.SweepStats) {
	if c == nil {
		return
	}
	if st.Healed > 0 {
		c.sweeperActions.WithLabelValues("healed").Add(float64(st.Healed))
	}
	if st.Failed > 0 {
		c.sweeperActions.WithLabelValues("failed").Add(float64(st.Failed))
	}
	if st.Errors > 0 {
		c.sweeperActions.WithLabelValues("error").Add(float64(st.Errors))
	}
}

// runtimeCollector exports live atomic snapshots from MicroBatcher and Executor.
type runtimeCollector struct {
	snap SnapshotFunc
}

var (
	descTenantsActive = prometheus.NewDesc("recon_tenants_active", "Number of active registered tenants.", nil, nil)
	descWriteBatches  = prometheus.NewDesc("recon_tb_write_batches_total", "Total TigerBeetle write batches flushed by MicroBatcher.", nil, nil)
	descAcctBatches   = prometheus.NewDesc("recon_tb_account_batches_total", "Total TigerBeetle CreateAccounts batches flushed.", nil, nil)
	descPlansCoalesced = prometheus.NewDesc("recon_tb_plans_coalesced_total", "Total event plans coalesced by MicroBatcher.", nil, nil)
	descTrSubmitted   = prometheus.NewDesc("recon_tb_transfers_submitted_total", "Total TigerBeetle transfers submitted by MicroBatcher.", nil, nil)
	descMaxBatchTr    = prometheus.NewDesc("recon_tb_max_batch_transfers", "Peak transfers committed in a single TigerBeetle RPC.", nil, nil)
	descAvgBatchTr    = prometheus.NewDesc("recon_tb_avg_batch_transfers", "Average transfers per TigerBeetle write batch.", nil, nil)
	descAvgFlushSec   = prometheus.NewDesc("recon_tb_avg_flush_seconds", "Average TigerBeetle write batch flush duration in seconds.", nil, nil)
	descLookupBatches = prometheus.NewDesc("recon_tb_lookup_batches_total", "Total coalesced LookupAccounts batches.", nil, nil)
	descLookupDeduped = prometheus.NewDesc("recon_tb_lookup_ids_deduped_total", "Total duplicate LookupAccounts IDs eliminated by MicroBatcher.", nil, nil)
	descCacheHits        = prometheus.NewDesc("recon_account_cache_hits_total", "Total knownAccounts cache hits per tenant.", []string{"tenant"}, nil)
	descCacheMisses      = prometheus.NewDesc("recon_account_cache_misses_total", "Total knownAccounts cache misses per tenant.", []string{"tenant"}, nil)
	descOutboxUnpub      = prometheus.NewDesc("recon_outbox_unpublished", "Current unpublished tb_cdc_outbox rows waiting for relay or ack.", []string{"tenant"}, nil)
	descScheduledPending = prometheus.NewDesc("recon_scheduled_pending", "Current PENDING scheduled_actions (e.g. active hold TTLs).", []string{"tenant"}, nil)
)

func (rc *runtimeCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- descTenantsActive
	ch <- descWriteBatches
	ch <- descAcctBatches
	ch <- descPlansCoalesced
	ch <- descTrSubmitted
	ch <- descMaxBatchTr
	ch <- descAvgBatchTr
	ch <- descAvgFlushSec
	ch <- descLookupBatches
	ch <- descLookupDeduped
	ch <- descCacheHits
	ch <- descCacheMisses
	ch <- descOutboxUnpub
	ch <- descScheduledPending
}

func (rc *runtimeCollector) Collect(ch chan<- prometheus.Metric) {
	snaps := rc.snap()
	ch <- prometheus.MustNewConstMetric(descTenantsActive, prometheus.GaugeValue, float64(len(snaps)))

	var batch *executor.BatcherStats
	for _, s := range snaps {
		ch <- prometheus.MustNewConstMetric(descCacheHits, prometheus.CounterValue, float64(s.ExecStats.AccountCacheHits), s.TenantID)
		ch <- prometheus.MustNewConstMetric(descCacheMisses, prometheus.CounterValue, float64(s.ExecStats.AccountCacheMisses), s.TenantID)
		ch <- prometheus.MustNewConstMetric(descOutboxUnpub, prometheus.GaugeValue, float64(s.OutboxUnpublished), s.TenantID)
		ch <- prometheus.MustNewConstMetric(descScheduledPending, prometheus.GaugeValue, float64(s.ScheduledPending), s.TenantID)
		if batch == nil && s.BatchStats != nil {
			batch = s.BatchStats
		}
	}
	if batch != nil {
		ch <- prometheus.MustNewConstMetric(descWriteBatches, prometheus.CounterValue, float64(batch.WriteBatches))
		ch <- prometheus.MustNewConstMetric(descAcctBatches, prometheus.CounterValue, float64(batch.AccountBatches))
		ch <- prometheus.MustNewConstMetric(descPlansCoalesced, prometheus.CounterValue, float64(batch.PlansCoalesced))
		ch <- prometheus.MustNewConstMetric(descTrSubmitted, prometheus.CounterValue, float64(batch.TransfersSubmitted))
		ch <- prometheus.MustNewConstMetric(descMaxBatchTr, prometheus.GaugeValue, float64(batch.MaxBatchTransfers))
		ch <- prometheus.MustNewConstMetric(descAvgBatchTr, prometheus.GaugeValue, batch.AvgBatchTransfers)
		ch <- prometheus.MustNewConstMetric(descAvgFlushSec, prometheus.GaugeValue, batch.AvgFlushMicros/1e6)
		ch <- prometheus.MustNewConstMetric(descLookupBatches, prometheus.CounterValue, float64(batch.LookupBatches))
		ch <- prometheus.MustNewConstMetric(descLookupDeduped, prometheus.CounterValue, float64(batch.LookupIDsDeduped))
	}
}
