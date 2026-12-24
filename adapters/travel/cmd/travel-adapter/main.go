// Command travel-adapter runs the external Travel Marketplace domain service
// (vendors, contracts, rate plans, booking enrichment) and submits canonical
// business commands to recon-engine over HTTP.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	travel "github.com/travel-recon/travel-adapter"
)

func main() {
	engineURL := flag.String("engine", "http://127.0.0.1:8080", "recon-engine base URL")
	tenantID  := flag.String("tenant", os.Getenv("RECON_TENANT"), "target tenant ID on recon-engine (e.g. travel-in)")
	apiKey    := flag.String("api-key", os.Getenv("RECON_API_KEY"), "tenant API key (Bearer token) for recon-engine")
	listen    := flag.String("listen", "127.0.0.1:8090", "HTTP listen address")
	dsn       := flag.String("db", os.Getenv("TRAVEL_DATABASE_URL"), "Postgres DSN for travel master data (optional)")
	flag.Parse()

	var catalog travel.Catalog
	if *dsn != "" {
		pg, err := travel.NewPostgresCatalog(context.Background(), *dsn)
		if err != nil {
			log.Fatalf("travel-adapter postgres: %v", err)
		}
		defer pg.Close()
		catalog = pg
		log.Printf("travel-adapter: connected to Postgres travel catalog")
	} else {
		catalog = travel.NewMemoryCatalog()
		log.Printf("travel-adapter: using in-memory travel catalog")
	}

	client := travel.NewEngineClient(*engineURL).WithTenant(*tenantID).WithAPIKey(*apiKey)
	srv := travel.NewServer(catalog, client)
	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("travel-adapter: listening on http://%s -> engine %s (tenant=%q, auth=%v)",
		*listen, *engineURL, *tenantID, *apiKey != "")
	if err := httpSrv.ListenAndServe(); err != nil {
		log.Fatalf("ListenAndServe: %v", err)
	}
}
