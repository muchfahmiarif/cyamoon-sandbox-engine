package engine

import (
	"context"
	"log"
	"time"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
	"sandbox-engine/internal/storage"
)

// RunSweeper is the reaper goroutine: expired trials, stale starts, and
// expired export archives. It is intentionally the only code path that
// destroys things on a timer.
func RunSweeper(ctx context.Context, cfg *config.Config, store *db.Store, eng *Engine, st *storage.Storage) {
	ticker := time.NewTicker(cfg.SweepInterval)
	defer ticker.Stop()
	log.Printf("sweeper running every %s", cfg.SweepInterval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep(ctx, cfg, store, eng, st)
		}
	}
}

func sweep(ctx context.Context, cfg *config.Config, store *db.Store, eng *Engine, st *storage.Storage) {
	now := time.Now().Unix()

	// 1) expired trials
	expired, err := store.ListSandboxesExpired(now)
	if err != nil {
		log.Printf("sweep: list expired: %v", err)
	}
	for _, sb := range expired {
		log.Printf("sweep: sandbox %s ttl expired, destroying", sb.ID)
		if err := eng.DestroySandbox(ctx, sb.ID); err != nil {
			log.Printf("sweep: destroy %s: %v", sb.ID, err)
		}
	}

	// 2) stale "starting" rows (crashed probe / image that never binds) and
	// "exporting" rows stuck past any sane upload time
	stale, err := store.ListSandboxesStale(now, []string{"starting"}, int64((10 * time.Minute).Seconds()))
	if err != nil {
		log.Printf("sweep: list stale: %v", err)
	}
	expStale, err := store.ListSandboxesStale(now, []string{"exporting"}, int64((15 * time.Minute).Seconds()))
	if err != nil {
		log.Printf("sweep: list stale exporting: %v", err)
	}
	stale = append(stale, expStale...)
	for _, sb := range stale {
		log.Printf("sweep: sandbox %s stuck in %s, reaping", sb.ID, sb.Status)
		_ = store.SetSandboxStatus(sb.ID, "failed")
		if err := eng.DestroySandbox(ctx, sb.ID); err != nil {
			log.Printf("sweep: destroy %s: %v", sb.ID, err)
		}
	}

	// 3) export retention
	old, err := store.ListExportsExpired(now)
	if err != nil {
		log.Printf("sweep: list exports: %v", err)
	}
	for _, ex := range old {
		log.Printf("sweep: export %d past retention, purging", ex.ID)
		if err := st.DeleteObject(ctx, ex.StorageKey); err != nil {
			log.Printf("sweep: purge %s: %v", ex.StorageKey, err)
		}
		if err := store.SetExportStatus(ex.ID, "purged"); err != nil {
			log.Printf("sweep: mark purged: %v", err)
		}
	}
}
