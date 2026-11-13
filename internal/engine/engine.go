// Package engine owns the Docker interaction: sandbox lifecycle, template
// publishing, and orphan reconciliation.
package engine

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/docker/docker/client"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
)

const (
	LabelApp   = "app"
	LabelAppV  = "sandbox-engine"
	LabelSbxID = "sandbox-id"
)

type Engine struct {
	cfg     *config.Config
	store   *db.Store
	cli     *client.Client
	runtime string // resolved at boot; "" = daemon default
}

func New(cfg *config.Config, store *db.Store) (*Engine, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, store: store, cli: cli, runtime: cfg.DockerRuntime}
	e.resolveRuntime()
	return e, nil
}

// resolveRuntime falls back to the daemon default with a loud warning when the
// configured runtime (gVisor) is not installed, so dev machines on plain
// runc still work without editing the env.
func (e *Engine) resolveRuntime() {
	if e.runtime == "" {
		return
	}
	info, err := e.cli.Info(context.Background())
	if err != nil {
		log.Printf("docker info failed (%v); keeping runtime %q", err, e.runtime)
		return
	}
	if _, ok := info.Runtimes[e.runtime]; !ok {
		log.Printf("WARNING: docker runtime %q is not installed on this daemon.", e.runtime)
		log.Printf("WARNING: sandboxes will run on the daemon default (NOT gVisor).")
		log.Printf("WARNING: install gVisor (apt install runsc) or set DOCKER_RUNTIME=runc for dev.")
		e.runtime = ""
	} else {
		log.Printf("sandbox runtime: %s", e.runtime)
	}
}

func (e *Engine) Close() error { return e.cli.Close() }

func (e *Engine) sandboxDir(id string) string {
	// Bind mounts need absolute host paths; a relative ENGINE_DATA_DIR would
	// be misread by the daemon as a named volume. Resolve against the cwd.
	dir := e.cfg.DataDir
	if !filepath.IsAbs(dir) {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	return filepath.Join(dir, "sandboxes", id)
}

func sandboxLabels(id string) map[string]string {
	return map[string]string{LabelApp: LabelAppV, LabelSbxID: id}
}

func containerName(id string) string { return "sbx-" + id }

func networkName(id string) string { return "sbx-" + id }

// waitShort is the timeout for teardown calls; never block a destroy long.
const waitShort = 10 * time.Second
