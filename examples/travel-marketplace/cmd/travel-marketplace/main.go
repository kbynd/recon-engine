// Command travel-marketplace runs the interactive B2B Travel Marketplace demo
// (multiple travel agents booking against multiple hotel suppliers) backed by
// recon-engine's b2b-travel tenant.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	marketplace "github.com/travel-recon/travel-marketplace"
)

func main() {
	engineURL := flag.String("engine", "http://127.0.0.1:8080", "recon-engine base URL")
	tenantID := flag.String("tenant", envOr("RECON_TENANT", "b2b-travel"), "recon-engine tenant ID")
	apiKey := flag.String("api-key", os.Getenv("RECON_API_KEY"), "optional tenant API key for recon-engine")
	listen := flag.String("listen", "127.0.0.1:8095", "HTTP listen address")
	skipSeed := flag.Bool("no-seed", false, "skip initial supplier/agent seeding")
	flag.Parse()

	client := marketplace.NewEngineClient(*engineURL, *tenantID, *apiKey)

	// Wait for recon-engine readiness (first-time TigerBeetle datafile formatting can take 15-45s).
	var err error
	for i := 0; i < 180; i++ {
		if err = client.HealthCheck(context.Background()); err == nil {
			break
		}
		if i > 0 && i%10 == 0 {
			log.Printf("travel-marketplace: waiting for recon-engine at %s (%ds elapsed)...", *engineURL, i/2)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		log.Fatalf("recon-engine not reachable at %s: %v", *engineURL, err)
	}

	mp := marketplace.New(client)
	if !*skipSeed {
		if err := mp.Seed(context.Background()); err != nil {
			log.Fatalf("marketplace seed failed: %v", err)
		}
		log.Printf("travel-marketplace: seeded 4 suppliers, 4 agents, and starter bookings on tenant %q", *tenantID)
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           marketplace.NewServer(mp),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("travel-marketplace: UI listening on http://%s -> recon-engine %s (tenant=%s)", *listen, *engineURL, *tenantID)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("ListenAndServe: %v", err)
	}
}

func envOr(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}
