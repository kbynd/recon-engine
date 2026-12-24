// Command recon-engine runs the multi-tenant Core Ledger Engine server.
// Each tenant loads a declarative CUE domain pack (restored from Postgres on
// restart or seeded via --tenant), gets cryptographically isolated TigerBeetle
// namespaces and tenant-scoped persistence, exposes every CUE flow as a typed
// business command API (POST /v1/tenants/{t}/commands/{f}) with live OpenAPI
// 3.1 generation, enforces per-tenant API key & admin authentication, runs
// durable TTL schedules (I5) + PendingSweeper crash recovery, relays CDC outbox
// events to NATS JetStream, coalesces TigerBeetle writes via MicroBatcher, and
// hosts the Option B Runtime Configurator UI at /admin.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	tigerbeetle_go "github.com/tigerbeetle/tigerbeetle-go"
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/internal/tbserver"
	"github.com/travel-recon/recon/pkg/auth"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/coreworker"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/metrics"
	"github.com/travel-recon/recon/pkg/tbbackend"
	"github.com/travel-recon/recon/pkg/tenant"
)

type tenantFlags []string

func (t *tenantFlags) String() string { return strings.Join(*t, ",") }
func (t *tenantFlags) Set(v string) error {
	*t = append(*t, v)
	return nil
}

func main() {
	var tenants tenantFlags
	flag.Var(&tenants, "tenant", "register seed tenant as <id>:<cue-dir> (repeatable; skipped if already active in Postgres)")
	configDir     := flag.String("config", "../configs/travel", "default tenant CUE pack directory (used if --tenant is omitted)")
	defaultID     := flag.String("tenant-id", "travel", "tenant ID for --config")
	listenAddr    := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	adminKey      := flag.String("admin-key", os.Getenv("RECON_ADMIN_KEY"), "Admin API bearer token (enables admin + per-tenant API key auth)")
	devNoAuth     := flag.Bool("dev-no-auth", false, "explicitly allow running without --admin-key against real DB/TB (local dev only)")
	tbAddr        := flag.String("tb-addr", "", "existing TigerBeetle address (optional)")
	tbDataDir     := flag.String("tb-data", "", "embedded TigerBeetle data directory (optional)")
	useSim        := flag.Bool("sim", false, "use in-memory TigerBeetle simulator (for local dev/testing)")
	tbBatch       := flag.Bool("tb-batch", true, "enable group-commit TigerBeetle micro-batching")
	tbBatchMax    := flag.Int("tb-batch-max", 4096, "max transfers/accounts per TigerBeetle micro-batch (<=8188)")
	tbBatchWindow := flag.Duration("tb-batch-window", 1*time.Millisecond, "max micro-batch coalescing wait window")
	dbDSN         := flag.String("db", os.Getenv("DATABASE_URL"), "Postgres DSN (optional; uses in-memory repo if empty)")
	dbMaxConns    := flag.Int("db-max-conns", 32, "Postgres pgxpool max connections")
	natsURL       := flag.String("nats", "", "NATS server URL (optional; enables multi-tenant JetStream worker + CDC outbox relay)")
	natsSubj      := flag.String("subject", "recon.events", "NATS JetStream inbound subject prefix (subscribes to <prefix> and <prefix>.>)")
	natsStream    := flag.String("stream", "RECON", "NATS JetStream inbound stream name")
	natsDur       := flag.String("consumer", "recon-engine", "NATS durable consumer name")
	cdcPrefix     := flag.String("cdc-prefix", "recon.cdc", "NATS JetStream outbound CDC subject prefix (<prefix>.<tenant>.<flow>)")
	cdcStream     := flag.String("cdc-stream", "RECON_CDC", "NATS JetStream outbound CDC stream name")
	schedPoll     := flag.Duration("sched-poll", 5*time.Second, "durable TTL scheduler poll interval")
	sweepPoll     := flag.Duration("sweep-poll", 15*time.Second, "pending-event crash recovery sweeper poll interval")
	syncPoll      := flag.Duration("sync-poll", 5*time.Second, "multi-pod tenant/config sync poll interval")
	logFormat     := flag.String("log-format", "json", "structured request log format: json | text | off")
	enablePprof   := flag.Bool("pprof", false, "expose /debug/pprof/* endpoints for load profiling")
	flag.Parse()

	// Fail-closed security guard: require --admin-key / RECON_ADMIN_KEY whenever
	// running with real persistence (--db) or real TigerBeetle (--tb-addr / --tb-data)
	// unless --dev-no-auth is explicitly passed for local dev/load testing.
	if strings.TrimSpace(*adminKey) == "" && !*devNoAuth && (!*useSim || *dbDSN != "") {
		log.Fatal("recon-engine: refusing to start with real TigerBeetle/Postgres without --admin-key or RECON_ADMIN_KEY (pass --dev-no-auth explicitly to disable auth in local dev)")
	}

	// 1. Connect shared RawBatchBackend (Simulator, external TB, or embedded TB).
	var rawBackend executor.RawBatchBackend
	var directBackend executor.LedgerBackend
	switch {
	case *useSim:
		sb := executor.NewSimBackend(engine.NewSimulator())
		rawBackend = sb
		directBackend = sb
		log.Printf("recon-engine: using shared in-memory TigerBeetle simulator")
	case *tbAddr != "":
		addrs := strings.Split(*tbAddr, ",")
		var dialErr error
		reachable := false
		for _, a := range addrs {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			conn, err := net.DialTimeout("tcp", a, 3*time.Second)
			if err == nil {
				_ = conn.Close()
				reachable = true
				break
			}
			dialErr = err
		}
		if !reachable {
			log.Fatalf("TB unreachable at %s: %v (start TigerBeetle there, or omit --tb-addr and use --tb-data for embedded TigerBeetle)", *tbAddr, dialErr)
		}
		tbClient, err := tigerbeetle_go.NewClient(types.ToUint128(0), addrs)
		if err != nil {
			log.Fatalf("TB connect %s: %v", *tbAddr, err)
		}
		defer tbClient.Close()
		tb := tbbackend.New(tbClient)
		rawBackend = tb
		directBackend = tb
		log.Printf("recon-engine: connected to TigerBeetle at %s", *tbAddr)
	case *tbDataDir != "":
		if err := os.MkdirAll(*tbDataDir, 0o755); err != nil {
			log.Fatalf("mkdir %s: %v", *tbDataDir, err)
		}
		tbClient, addr, stop := tbserver.StartAddr(*tbDataDir)
		defer stop()
		tb := tbbackend.New(tbClient)
		rawBackend = tb
		directBackend = tb
		log.Printf("recon-engine: started embedded TigerBeetle at %s", addr)
	default:
		log.Fatal("must pass one of --sim, --tb-addr, or --tb-data")
	}

	var sharedBackend executor.LedgerBackend = directBackend
	if *tbBatch {
		cfg := executor.DefaultBatcherConfig()
		cfg.MaxBatchTransfers = *tbBatchMax
		cfg.MaxBatchAccounts = *tbBatchMax
		cfg.FlushWindow = *tbBatchWindow
		cfg.LookupWindow = *tbBatchWindow / 2
		batcher := executor.NewMicroBatcher(rawBackend, cfg)
		defer batcher.Close()
		sharedBackend = batcher
		log.Printf("recon-engine: TB micro-batcher enabled (max=%d, window=%s)", cfg.MaxBatchTransfers, cfg.FlushWindow)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 2. Repository & PlatformStore factory (shared Postgres pool scoped per tenant, or MemoryPlatformStore).
	var repoFactory func(tenantID string) corestore.Repository
	var platformStore corestore.PlatformStore
	if *dbDSN != "" {
		pg, err := corestore.NewPostgresWithMaxConns(ctx, *dbDSN, int32(*dbMaxConns))
		if err != nil {
			log.Fatalf("postgres connect: %v", err)
		}
		defer pg.Close()
		log.Printf("recon-engine: Postgres corestore connected & migrated (max_conns=%d)", *dbMaxConns)
		repoFactory = func(tid string) corestore.Repository { return pg.ForTenant(tid) }
		platformStore = pg
	} else {
		log.Printf("recon-engine: using isolated in-memory corestore per tenant")
		mp := corestore.NewMemoryPlatformStore()
		repoFactory = func(tid string) corestore.Repository { return mp.ForTenant(tid) }
		platformStore = mp
	}

	// 3. Create Multi-Tenant Registry, restore persisted active tenants first,
	// then seed any remaining --tenant CLI directories.
	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return sharedBackend },
		repoFactory,
		*schedPoll,
	)

	restored, err := reg.BootstrapFromStore(ctx, platformStore)
	if err != nil {
		log.Fatalf("bootstrap active tenants from store: %v", err)
	}
	if restored > 0 {
		log.Printf("recon-engine: restored %d active tenant(s) from persistent store", restored)
	}

	if len(tenants) == 0 && restored == 0 {
		tenants = append(tenants, fmt.Sprintf("%s:%s", *defaultID, *configDir))
	}
	for _, specArg := range tenants {
		tid, dir, ok := strings.Cut(specArg, ":")
		if !ok || tid == "" || dir == "" {
			log.Fatalf("invalid --tenant %q (expected <tenant-id>:<cue-dir>)", specArg)
		}
		if _, exists := reg.Get(tid); exists {
			log.Printf("recon-engine: tenant=%q already active from persistent store (skipping CLI seed %q)", tid, dir)
			continue
		}
		rt, err := reg.RegisterDir(ctx, tid, dir)
		if err != nil {
			log.Fatalf("register tenant %q from %q: %v", tid, dir, err)
		}
		active := rt.Admin.GetActive()
		log.Printf("recon-engine: tenant=%q loaded %s v%s (hash=%s, commands=%d, accounts=%d, tables=%d)",
			rt.ID, active.Spec.Name, active.Spec.Version, active.ContentHash[:12],
			len(active.Spec.Flows), len(active.Spec.Accounts), len(active.Spec.Tables))
	}

	// 4. Start multi-tenant durable TTL scheduler (I5), PendingSweeper (Window A/B
	// crash recovery), and multi-pod tenant/config sync loop.
	go reg.RunSchedulers(ctx)
	go reg.RunSweepers(ctx, *sweepPoll)
	go reg.RunStoreSync(ctx, platformStore, *syncPoll)

	// 5. Optional NATS JetStream multi-tenant worker + CDC outbox relay.
	if *natsURL != "" {
		defRT, ok := reg.Default()
		if !ok {
			log.Fatal("no default tenant for NATS worker")
		}
		nc, err := nats.Connect(*natsURL,
			nats.RetryOnFailedConnect(true),
			nats.MaxReconnects(-1),
			nats.ReconnectWait(time.Second),
		)
		if err != nil {
			log.Fatalf("NATS connect %s: %v", *natsURL, err)
		}
		defer nc.Close()
		js, err := nc.JetStream()
		if err != nil {
			log.Fatalf("JetStream: %v", err)
		}
		baseSubj := strings.TrimSuffix(*natsSubj, ".>")
		if _, err := js.AddStream(&nats.StreamConfig{
			Name:      *natsStream,
			Subjects:  []string{baseSubj, baseSubj + ".>"},
			Retention: nats.LimitsPolicy,
			Storage:   nats.FileStorage,
		}); err != nil && err != nats.ErrStreamNameAlreadyInUse {
			log.Fatalf("AddStream %s: %v", *natsStream, err)
		}
		sub, err := js.PullSubscribe("", *natsDur, nats.BindStream(*natsStream), nats.DeliverAll())
		if err != nil {
			log.Fatalf("PullSubscribe %s: %v", *natsStream, err)
		}
		defer sub.Unsubscribe()
		mtWorker := coreworker.NewMultiTenant(sub, baseSubj, defRT.ID, func(tid string) (*executor.Executor, bool) {
			rt, ok := reg.Get(tid)
			if !ok {
				return nil, false
			}
			return rt.Exec, true
		})
		go mtWorker.Run(ctx)
		log.Printf("recon-engine: NATS multi-tenant worker running on %s (%s[.>], default=%q)", *natsStream, baseSubj, defRT.ID)

		// Outbound CDC Outbox Relay -> JetStream (<cdcPrefix>.<tenant>.<flow>)
		if _, err := js.AddStream(&nats.StreamConfig{
			Name:       *cdcStream,
			Subjects:   []string{*cdcPrefix + ".>"},
			Retention:  nats.LimitsPolicy,
			Storage:    nats.FileStorage,
			Duplicates: 2 * time.Minute,
		}); err != nil && err != nats.ErrStreamNameAlreadyInUse {
			log.Fatalf("AddStream %s: %v", *cdcStream, err)
		}
		relay := coreworker.NewOutboxRelay(js, *cdcPrefix, func() []coreworker.TenantRepo {
			sums := reg.List()
			out := make([]coreworker.TenantRepo, 0, len(sums))
			for _, sum := range sums {
				if rt, ok := reg.Get(sum.TenantID); ok {
					out = append(out, coreworker.TenantRepo{TenantID: rt.ID, Repo: rt.Exec.Repo()})
				}
			}
			return out
		}, 500*time.Millisecond)
		go relay.Run(ctx)
		log.Printf("recon-engine: NATS CDC outbox relay running -> %s (%s.>)", *cdcStream, *cdcPrefix)
	}

	// 6. Start multi-tenant HTTP server with Beta Auth, Prometheus /metrics,
	// structured slog, and Audit Log.
	authMgr := auth.NewManager(*adminKey, platformStore)
	if authMgr.Enabled() {
		log.Printf("recon-engine: authentication ENABLED (admin token + per-tenant SHA-256 API keys)")
	} else {
		log.Printf("recon-engine: authentication DISABLED (pass --admin-key or RECON_ADMIN_KEY to enforce)")
	}

	// Periodically refresh outbox & scheduled TTL lag counts in the background
	// so Prometheus /metrics scrapes stay O(1) and never block on Postgres.
	type lagCounter interface {
		CountUnpublishedOutbox(ctx context.Context) (int64, error)
		CountPendingScheduledActions(ctx context.Context) (int64, error)
	}
	type lagEntry struct {
		outbox    int64
		scheduled int64
	}
	var lagMu sync.RWMutex
	lagCache := make(map[string]lagEntry)
	refreshLag := func() {
		qCtx, qCancel := context.WithTimeout(ctx, 2*time.Second)
		defer qCancel()
		next := make(map[string]lagEntry)
		for _, sum := range reg.List() {
			rt, ok := reg.Get(sum.TenantID)
			if !ok {
				continue
			}
			if lc, ok := rt.Exec.Repo().(lagCounter); ok {
				ob, _ := lc.CountUnpublishedOutbox(qCtx)
				sc, _ := lc.CountPendingScheduledActions(qCtx)
				next[rt.ID] = lagEntry{outbox: ob, scheduled: sc}
			}
		}
		lagMu.Lock()
		lagCache = next
		lagMu.Unlock()
	}
	refreshLag()
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				refreshLag()
			}
		}
	}()

	promMetrics := metrics.New(func() []metrics.TenantSnapshot {
		sums := reg.List()
		out := make([]metrics.TenantSnapshot, 0, len(sums))
		lagMu.RLock()
		defer lagMu.RUnlock()
		for _, sum := range sums {
			rt, ok := reg.Get(sum.TenantID)
			if !ok {
				continue
			}
			var bs *executor.BatcherStats
			if mb, ok := rt.Exec.Backend().(*executor.MicroBatcher); ok {
				st := mb.Stats()
				bs = &st
			}
			lag := lagCache[rt.ID]
			out = append(out, metrics.TenantSnapshot{
				TenantID:          rt.ID,
				ExecStats:         rt.Exec.Stats(),
				BatchStats:        bs,
				OutboxUnpublished: lag.outbox,
				ScheduledPending:  lag.scheduled,
			})
		}
		return out
	})

	var reqLogger *slog.Logger
	switch strings.ToLower(*logFormat) {
	case "json":
		reqLogger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	case "text":
		reqLogger = slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	var handler http.Handler = tenant.NewServerWithOptions(reg, tenant.ServerOptions{
		Auth:     authMgr,
		Platform: platformStore,
		Metrics:  promMetrics,
		Logger:   reqLogger,
	})
	if *enablePprof {
		mux := http.NewServeMux()
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
		mux.Handle("/", handler)
		handler = mux
		log.Printf("recon-engine: pprof enabled at http://%s/debug/pprof/", *listenAddr)
	}

	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		log.Println("recon-engine: shutting down…")
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	}()

	log.Printf("recon-engine: HTTP API listening on http://%s", *listenAddr)
	log.Printf("recon-engine: Prometheus scrape at http://%s/metrics", *listenAddr)
	log.Printf("recon-engine: JSON metrics at      http://%s/v1/metrics", *listenAddr)
	log.Printf("recon-engine: Configurator UI at   http://%s/admin", *listenAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("ListenAndServe: %v", err)
	}
}
