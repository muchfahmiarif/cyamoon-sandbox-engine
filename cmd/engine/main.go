// Command engine is the single control-plane binary: HTTP API, Docker
// sandbox engine, TTL sweeper, template publisher, and exporter.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sandbox-engine/internal/api"
	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
	"sandbox-engine/internal/engine"
	"sandbox-engine/internal/export"
	"sandbox-engine/internal/mail"
	"sandbox-engine/internal/merchsync"
	"sandbox-engine/internal/storage"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	cfg := config.Load()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// Boot reconciliations: anything left mid-flight by a previous process.
	for _, task := range []struct {
		name string
		fn   func() error
	}{
		{"reset building templates", store.ResetBuildingTemplates},
		{"reset stuck exports", store.ResetStuckExports},
		{"reset exporting sandboxes", store.ResetExportingSandboxes},
	} {
		if err := task.fn(); err != nil {
			log.Printf("boot: %s: %v", task.name, err)
		}
	}
	if err := store.EnsureNode(cfg.NodeName, cfg.MaxActive); err != nil {
		log.Printf("boot: register node: %v", err)
	}
	if cfg.DemoAPIToken != "" {
		if err := store.SeedDemoUser(cfg.DemoUserEmail, "Demo User", true, cfg.DemoAPIToken); err != nil {
			log.Printf("boot: seed demo user: %v", err)
		}
	}

	st, err := storage.New(cfg)
	if err != nil {
		log.Fatalf("storage: %v", err)
	}
	if st != nil {
		if err := st.EnsureBucket(ctx); err != nil {
			log.Printf("boot: ensure bucket %q: %v", cfg.S4Bucket, err)
		}
	} else {
		log.Printf("WARNING: S4 storage not configured — publish/export disabled")
	}

	eng, err := engine.New(cfg, store)
	if err != nil {
		log.Fatalf("docker: %v", err)
	}
	defer eng.Close()
	eng.ReconcileOrphans(ctx)

	publisher := engine.NewPublisher(cfg, store, eng, st)
	exporter := export.New(cfg, store, st, mail.New(cfg), eng)

	go engine.RunSweeper(ctx, cfg, store, eng, st)

	// Storefront merchandising pull (names/prices/thumbs/active from the
	// cyamoon backend). Disabled unless CYAMOON_URL + CYAMOON_SYNC_TOKEN set.
	if ms := merchsync.New(cfg, store); ms != nil {
		go ms.Run(ctx)
	} else {
		log.Printf("merch sync disabled (set CYAMOON_URL + CYAMOON_SYNC_TOKEN to enable)")
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.New(cfg, store, eng, publisher, exporter, st).Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("engine listening on %s (runtime=%s max_active=%d ttl=%dm base=%s)",
		cfg.HTTPAddr, orDefault(cfg.DockerRuntime, "daemon-default"),
		cfg.MaxActive, cfg.SandboxTTLMinutes, cfg.BaseDomain)
	// Print the resolved storage paths: they are absolute now, so a wrong
	// .env or a surprise cwd shows up here instead of as an empty UI.
	log.Printf("engine storage: db=%s data=%s", cfg.DBPath, cfg.DataDir)
	if config.InContainer() {
		// Sandbox /work dirs are bind-mounted from DataDir, and the daemon
		// resolves bind sources on the HOST — so this path must exist on the
		// host too, at the same location (see docker-compose.prod.yml).
		log.Printf("engine: running in a container — %s must be a host path mounted at the same location", cfg.DataDir)
	}
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http: %v", err)
	}
	log.Printf("engine stopped")
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
