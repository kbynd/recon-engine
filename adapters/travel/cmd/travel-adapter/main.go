// Command travel-adapter runs the external Travel Marketplace domain service
// (vendors, contracts, rate plans, booking enrichment) and submits canonical
// events to recon-engine over HTTP.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"

	travel "github.com/travel-recon/travel-adapter"
)

func main() {
	engineURL := flag.String("engine", "http://127.0.0.1:8080", "recon-engine base URL")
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

	srv := travel.NewServer(catalog, travel.NewEngineClient(*engineURL))
	log.Printf("travel-adapter: listening on http://%s -> engine %s", *listen, *engineURL)
	if err := http.ListenAndServe(*listen, srv); err != nil {
		log.Fatalf("ListenAndServe: %v", err)
	}
}
