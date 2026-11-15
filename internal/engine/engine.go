// Package engine owns the Docker interaction: sandbox lifecycle, template
// publishing, and orphan reconciliation.
package engine

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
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
	// bindHost is the host address sandbox ports are published on. It must be
	// reachable from wherever the engine and the web app run: 127.0.0.1 when
	// both are on the host, the container network's gateway when they are
	// containers (loopback inside a container is not the host's loopback).
	bindHost string

	// phases is transient, per-sandbox stage telemetry ("pulling image",
	// "starting container", …) shown live in the web console. Deliberately
	// not persisted: it dies with the process and a fresh boot has nothing
	// to report anyway.
	phasesMu sync.Mutex
	phases   map[string]string
}

// SetPhase records what the engine is currently doing for a sandbox.
func (e *Engine) SetPhase(id, phase string) {
	e.phasesMu.Lock()
	defer e.phasesMu.Unlock()
	if e.phases == nil {
		e.phases = make(map[string]string)
	}
	e.phases[id] = phase
}

// Phase returns the current stage for a sandbox, or "" when none is recorded.
func (e *Engine) Phase(id string) string {
	e.phasesMu.Lock()
	defer e.phasesMu.Unlock()
	return e.phases[id]
}

// ClearPhase drops a sandbox's stage record (destroy, failure, terminal state).
func (e *Engine) ClearPhase(id string) {
	e.phasesMu.Lock()
	defer e.phasesMu.Unlock()
	delete(e.phases, id)
}

func New(cfg *config.Config, store *db.Store) (*Engine, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, store: store, cli: cli, runtime: cfg.DockerRuntime}
	e.resolveRuntime()
	e.resolveBindHost()
	return e, nil
}

// resolveBindHost picks the interface sandbox ports are published on and
// therefore the host that goes into each sandbox's upstream address.
func (e *Engine) resolveBindHost() {
	if h := e.cfg.SandboxBindHost; h != "" {
		e.bindHost = h
		log.Printf("sandbox ports published on %s (SANDBOX_BIND_HOST)", h)
		return
	}
	// A gateway only exists when this process is a container on a bridge
	// network; on a bare host we publish on loopback as before.
	gateway := e.containerGateway()
	if gateway == "" {
		e.bindHost = "127.0.0.1"
		if config.InContainer() {
			log.Printf("WARNING: running in a container but could not resolve the docker network gateway.")
			log.Printf("WARNING: sandbox ports will bind to 127.0.0.1, which the web app cannot reach.")
			log.Printf("WARNING: set SANDBOX_BIND_HOST (e.g. the compose network gateway) explicitly.")
		} else {
			log.Printf("sandbox ports published on 127.0.0.1 (host loopback)")
		}
		return
	}
	// Running in a container: 127.0.0.1 would be this container's own
	// loopback, so both the health probe and the web app's preview proxy
	// could never reach the sandbox. The compose network's gateway is the
	// host as seen from containers, and published ports bound to it are
	// reachable from the sibling containers — but not from the internet.
	e.bindHost = gateway
	log.Printf("sandbox ports published on %s (container network gateway)", gateway)
}

// containerGateway returns the gateway of the docker network this process is
// attached to, or "" when the process is not a container.
func (e *Engine) containerGateway() string {
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	insp, err := e.cli.ContainerInspect(context.Background(), host)
	if err != nil || insp.NetworkSettings == nil {
		return ""
	}
	// Several networks can be attached (compose default + extras). Pick the
	// lexicographically first non-empty gateway so the choice is stable.
	names := make([]string, 0, len(insp.NetworkSettings.Networks))
	for name := range insp.NetworkSettings.Networks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if n := insp.NetworkSettings.Networks[name]; n != nil && n.Gateway != "" {
			return n.Gateway
		}
	}
	return ""
}

// upstreamHost is the address clients should use to reach a published sandbox
// port. A wildcard bind means "every interface", which from inside the same
// host is loopback.
func (e *Engine) upstreamHost() string {
	if e.bindHost == "" || e.bindHost == "0.0.0.0" || e.bindHost == "::" {
		return "127.0.0.1"
	}
	return e.bindHost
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
