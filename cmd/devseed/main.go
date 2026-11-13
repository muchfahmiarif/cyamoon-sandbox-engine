// Command devseed marks a template ready without going through the S4
// publish flow — for local development when storage isn't configured. The
// template's docker image must already exist on the node.
//
// Usage: go run ./cmd/devseed <slug> <name>
package main

import (
	"fmt"
	"log"
	"os"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) != 3 {
		log.Fatalf("usage: devseed <slug> <name>")
	}
	slug, name := os.Args[1], os.Args[2]
	image := fmt.Sprintf("tpl/%s:latest", slug)

	cfg := config.Load()
	store, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if err := store.DevUpsertTemplateReady(slug, name, image); err != nil {
		log.Fatalf("seed: %v", err)
	}
	log.Printf("template %s ready (image %s)", slug, image)
}
