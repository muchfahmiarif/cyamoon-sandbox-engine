// Command s4put uploads a local file to the configured S4/S3 bucket —
// the way template source zips get into storage before publishing.
//
// Usage: go run ./cmd/s4put <local-file> <key>
package main

import (
	"context"
	"log"
	"os"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/storage"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) != 3 {
		log.Fatalf("usage: s4put <local-file> <key>")
	}
	cfg := config.Load()
	st, err := storage.New(cfg)
	if err != nil || st == nil {
		log.Fatalf("storage not configured: %v", err)
	}
	ctx := context.Background()
	if err := st.EnsureBucket(ctx); err != nil {
		log.Fatalf("ensure bucket: %v", err)
	}
	f, err := os.Open(os.Args[1])
	if err != nil {
		log.Fatalf("open: %v", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		log.Fatalf("stat: %v", err)
	}
	if err := st.PutObject(ctx, os.Args[2], f, info.Size(), "application/zip"); err != nil {
		log.Fatalf("put: %v", err)
	}
	log.Printf("uploaded %s (%d bytes) -> %s/%s", os.Args[1], info.Size(), cfg.S4Bucket, os.Args[2])
}
