// Command recon-engine runs the multi-tenant Core Ledger Engine server.
// Each tenant loads a declarative CUE domain pack, gets cryptographically
// isolated TigerBeetle namespaces and tenant-scoped persistence, exposes every
// CUE flow as a typed business command API (POST /v1/tenants/{t}/commands/{f})
// with live OpenAPI 3.1 generation, runs durable TTL schedules (Invariant I5),
// coalesces concurrent TigerBeetle writes via MicroBatcher, and hosts the
// Option B Runtime Configurator UI at /admin.
//
// Usage:
//
//	go run ./cmd/recon-engine --config=../configs/travel --sim --listen=127.0.0.1:8080
//	go run ./cmd/recon-engine --tenant=travel:../configs/travel --tb-data=/tmp/tb-data --tb-batch
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	tigerbeetle_go "github.com/tigerbeetle/tigerbeetle-go"
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/internal/tbserver"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/coreworker"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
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
	flag.Var(&tenants, "tenant", "register tenant as <id>:<cue-dir> (repeatable)")
	configDir     := flag.String("config", "../configs/travel", "default tenant CUE pack directory (used if --tenant is omitted)")
	defaultID     := flag.String("tenant-id", "travel", "tenant ID for --config")
	listenAddr    := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	tbAddr        := flag.String("tb-addr", "", "existing TigerBeetle address (optional)")
	tbDataDir     := flag.String("tb-data", "", "embedded TigerBeetle data directory (optional)")
	useSim        := flag.Bool("sim", false, "use in-memory TigerBeetle simulator (for local dev/testing)")
	tbBatch       := flag.Bool("tb-batch", true, "enable group-commit TigerBeetle micro-batching")
	tbBatchMax    := flag.Int("tb-batch-max", 4096, "max transfers/accounts per TigerBeetle micro-batch (<=8188)")
	tbBatchWindow := flag.Duration("tb-batch-window", 1*time.Millisecond, "max micro-batch coalescing wait window")
	dbDSN         := flag.String("db", os.Getenv("DATABASE_URL"), "Postgres DSN (optional; uses in-memory repo if empty)")
	dbMaxConns    := flag.Int("db-max-conns", 32, "Postgres pgxpool max connections")
	natsURL       := flag.String("nats", "", "NATS server URL (optional; enables JetStream worker for default tenant)")
	natsSubj      := flag.String("subject", "recon.events", "NATS JetStream subject")
	natsStream    := flag.String("stream", "RECON", "NATS JetStream stream name")
	natsDur       := flag.String("consumer", "recon-engine", "NATS durable consumer name")
	schedPoll     := flag.Duration("sched-poll", 5*time.Second, "durable TTL scheduler poll interval")
	enablePprof   := flag.Bool("pprof", false, "expose /debug/pprof/* endpoints for load profiling")
	flag.Parse()

	// 1. Connect shared RawBatchBackend (Simulator, external TB, or embedded TB).
	// All tenants safely share one TB cluster via cryptographic tenant namespacing.
	var rawBackend executor.RawBatchBackend
	var directBackend executor.LedgerBackend
	switch {
	case *useSim:
		sb := executor.NewSimBackend(engine.NewSimulator())
		rawBackend = sb
		directBackend = sb
		log.Printf("recon-engine: using shared in-memory TigerBeetle simulator")
	case *tbAddr != "":
		tbClient, err := tigerbeetle_go.NewClient(types.ToUint128(0), []string{*tbAddr})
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

	// 2. Repository factory (shared Postgres pool scoped per tenant, or isolated MemoryStores).
	var repoFactory func(tenantID string) corestore.Repository
	if *dbDSN != "" {
		pg, err := corestore.NewPostgresWithMaxConns(ctx, *dbDSN, int32(*dbMaxConns))
		if err != nil {
			log.Fatalf("postgres connect: %v", err)
		}
		defer pg.Close()
		log.Printf("recon-engine: Postgres corestore connected & migrated (max_conns=%d)", *dbMaxConns)
		repoFactory = func(tid string) corestore.Repository { return pg.ForTenant(tid) }
	} else {
		log.Printf("recon-engine: using isolated in-memory corestore per tenant")
		repoFactory = func(string) corestore.Repository { return corestore.NewMemoryStore() }
	}

	// 3. Create Multi-Tenant Registry and register initial tenant(s).
	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return sharedBackend },
		repoFactory,
		*schedPoll,
	)

	if len(tenants) == 0 {
		tenants = append(tenants, fmt.Sprintf("%s:%s", *defaultID, *configDir))
	}
	for _, specArg := range tenants {
		tid, dir, ok := strings.Cut(specArg, ":")
		if !ok || tid == "" || dir == "" {
			log.Fatalf("invalid --tenant %q (expected <tenant-id>:<cue-dir>)", specArg)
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

	// 4. Start multi-tenant durable TTL scheduler (Invariant I5 across all tenants).
	go reg.RunSchedulers(ctx)

	// 5. Optional NATS JetStream worker for default tenant.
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
		if _, err := js.AddStream(&nats.StreamConfig{
			Name:      *natsStream,
			Subjects:  []string{*natsSubj},
			Retention: nats.LimitsPolicy,
			Storage:   nats.FileStorage,
		}); err != nil && err != nats.ErrStreamNameAlreadyInUse {
			log.Fatalf("AddStream %s: %v", *natsStream, err)
		}
		sub, err := js.PullSubscribe(*natsSubj, *natsDur, nats.DeliverAll())
		if err != nil {
			log.Fatalf("PullSubscribe %s: %v", *natsSubj, err)
		}
		defer sub.Unsubscribe()
		go coreworker.New(sub, defRT.Exec).Run(ctx)
		log.Printf("recon-engine: NATS worker running on %s/%s -> tenant %q", *natsStream, *natsSubj, defRT.ID)
	}

	// 6. Start multi-tenant HTTP server.
	var handler http.Handler = tenant.NewServer(reg)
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
	log.Printf("recon-engine: Metrics endpoint at  http://%s/v1/metrics", *listenAddr)
	log.Printf("recon-engine: Configurator UI at   http://%s/admin", *listenAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("ListenAndServe: %v", err)
	}
}
