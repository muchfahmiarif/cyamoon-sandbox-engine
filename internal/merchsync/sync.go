// Package merchsync pulls storefront merchandising (names, prices, thumbnails,
// active flags) from the cyamoon backend into the engine's SQLite so the
// sandbox listing shows the same catalog the storefront sells.
//
// Pull-based, not push: the engine is the party that cares, pull survives an
// outage of either service (the next tick retries), and the backend gains no
// new write surface into the engine. Mongo is the source of truth; this store
// only caches — see db.Store.SyncMerch for what may and may not be overwritten
// (engine-owned fields: status, source_key, image).
//
// DB-hit profile (2-core/2GB VPS):
//   - the fetch carries If-None-Match; the backend answers 304 on an unchanged
//     catalog, costing it zero Mongo queries and costing us zero SQLite writes.
//   - a changed catalog lands as one transaction touching only changed rows
//     (see db.Store.SyncMerch).
package merchsync

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
)

type Syncer struct {
	url      string
	token    string
	interval time.Duration
	store    *db.Store
	client   *http.Client
	lastETag string
}

// New returns nil when the cyamoon backend is not configured — the caller
// simply skips starting the loop.
func New(cfg *config.Config, store *db.Store) *Syncer {
	if cfg.CyamoonURL == "" || cfg.CyamoonSyncToken == "" {
		return nil
	}
	return &Syncer{
		url:      strings.TrimRight(cfg.CyamoonURL, "/") + "/api/internal/templates",
		token:    cfg.CyamoonSyncToken,
		interval: cfg.MerchSyncInterval,
		store:    store,
		client:   &http.Client{Timeout: cfg.MerchSyncTimeout},
	}
}

func (s *Syncer) Run(ctx context.Context) {
	log.Printf("merch sync: pulling %s every %s", s.url, s.interval)
	s.tick(ctx) // first pull immediately so a fresh listing is correct on boot
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func (s *Syncer) tick(ctx context.Context) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		log.Printf("merch sync: build request: %v", err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	if s.lastETag != "" {
		req.Header.Set("If-None-Match", s.lastETag)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		log.Printf("merch sync: fetch: %v", err)
		return
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotModified:
		return // catalog unchanged — cheapest path, nothing to write
	case resp.StatusCode != http.StatusOK:
		log.Printf("merch sync: unexpected status %d from backend", resp.StatusCode)
		return
	}

	var payload struct {
		Version   string          `json:"version"`
		Templates []db.MerchEntry `json:"templates"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		log.Printf("merch sync: decode: %v", err)
		return
	}
	n, err := s.store.SyncMerch(ctx, payload.Templates)
	if err != nil {
		log.Printf("merch sync: apply: %v", err)
		return
	}
	// Only remember the ETag after a fully applied payload — a failed write
	// retries on the next tick against the same version.
	s.lastETag = resp.Header.Get("ETag")
	if n > 0 {
		log.Printf("merch sync: %d template(s) updated (catalog %s)", n, payload.Version)
	}
}
