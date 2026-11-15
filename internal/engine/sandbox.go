package engine

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/go-connections/nat"

	"sandbox-engine/internal/db"
)

// StartSandbox creates and starts the container for an already-inserted
// sandbox row. It returns the container ID and the loopback upstream
// ("127.0.0.1:<port>") the edge proxy should route to.
func (e *Engine) StartSandbox(ctx context.Context, sb *db.Sandbox, imageRef string) (containerID, upstream string, err error) {
	if err := e.EnsureImage(ctx, imageRef, func(p string) { e.SetPhase(sb.ID, p) }); err != nil {
		e.ClearPhase(sb.ID)
		return "", "", err
	}
	e.SetPhase(sb.ID, "starting container")

	netRes, err := e.cli.NetworkCreate(ctx, networkName(sb.ID), network.CreateOptions{
		Driver:  "bridge",
		Options: map[string]string{"com.docker.network.bridge.enable_icc": "false"},
		Labels:  sandboxLabels(sb.ID),
	})
	if err != nil {
		return "", "", fmt.Errorf("create network: %w", err)
	}
	rollbackNet := func() {
		_ = e.cli.NetworkRemove(context.Background(), networkName(sb.ID))
	}

	workDir := e.sandboxDir(sb.ID) + "/work"
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		rollbackNet()
		return "", "", fmt.Errorf("work dir: %w", err)
	}
	// The container's PHP runtime is uid 33 (www-data). On the node the
	// engine runs as root, so hand the dir to it; when the engine itself is
	// unprivileged (dev), open the dir up instead so the container can write.
	if err := os.Chown(workDir, 33, 33); err != nil {
		if chErr := os.Chmod(workDir, 0o777); chErr != nil {
			rollbackNet()
			return "", "", fmt.Errorf("work dir perms: %w", chErr)
		}
	}

	pids := int64(e.cfg.SandboxPids)
	hc := &container.HostConfig{
		Runtime: e.runtime,
		Resources: container.Resources{
			Memory:    int64(e.cfg.SandboxMemoryMB) * 1024 * 1024,
			NanoCPUs:  int64(e.cfg.SandboxCPUs * 1e9),
			PidsLimit: &pids,
		},
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: true,
		Tmpfs: map[string]string{
			"/tmp":    "size=16m,mode=1777",
			"/run":    "size=8m,mode=1777",
			"/data":   "size=32m,uid=33,gid=33", // caddy data (www-data)
			"/config": "size=16m,uid=33,gid=33", // caddy config
		},
		Binds: []string{workDir + ":/work"},
		PortBindings: nat.PortMap{
			"8080/tcp": []nat.PortBinding{{HostIP: e.bindHost, HostPort: ""}},
		},
	}

	cc := &container.Config{
		Image:        imageRef,
		Env:          []string{"SERVER_NAME=:8080", "SANDBOX_ID=" + sb.ID},
		Labels:       sandboxLabels(sb.ID),
		ExposedPorts: nat.PortSet{"8080/tcp": {}},
		// Run as www-data (matches the /data//config tmpfs uid and the
		// pre-chowned /work dir); the container never has root, even
		// momentarily.
		User: "33:33",
	}

	nc := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
		networkName(sb.ID): {NetworkID: netRes.ID, Aliases: []string{"app"}},
	}}

	resp, err := e.cli.ContainerCreate(ctx, cc, hc, nc, nil, containerName(sb.ID))
	if err != nil {
		rollbackNet()
		return "", "", fmt.Errorf("create container: %w", err)
	}
	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		_ = e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true})
		rollbackNet()
		return "", "", fmt.Errorf("start container: %w", err)
	}

	insp, err := e.cli.ContainerInspect(ctx, resp.ID)
	if err != nil {
		return resp.ID, "", fmt.Errorf("inspect container: %w", err)
	}
	port := ""
	if insp.NetworkSettings != nil {
		if binds, ok := insp.NetworkSettings.Ports[nat.Port("8080/tcp")]; ok && len(binds) > 0 {
			port = binds[0].HostPort
		}
	}
	if port == "" {
		_ = e.DestroySandbox(context.Background(), sb.ID)
		return resp.ID, "", fmt.Errorf("container published no 8080 port")
	}
	return resp.ID, e.upstreamHost() + ":" + port, nil
}

// DestroySandbox force-removes the container, its network and its on-disk
// work directory, then marks the row destroyed. Safe to call repeatedly.
func (e *Engine) DestroySandbox(ctx context.Context, id string) error {
	tctx, cancel := context.WithTimeout(ctx, waitShort)
	defer cancel()

	if err := e.cli.ContainerRemove(tctx, containerName(id), container.RemoveOptions{Force: true}); err != nil {
		log.Printf("sandbox %s: container remove: %v", id, err)
	}
	if err := e.cli.NetworkRemove(tctx, networkName(id)); err != nil {
		log.Printf("sandbox %s: network remove: %v", id, err)
	}

	dir := e.sandboxDir(id)
	if err := os.RemoveAll(dir); err != nil {
		// Unprivileged dev engine vs container-written files (uid 33): let
		// the daemon's root do the removal through a throwaway container.
		if ferr := e.removeViaContainer(ctx, dir); ferr != nil {
			log.Printf("sandbox %s: work dir cleanup incomplete: %v", id, ferr)
		}
		// The bind mount can take a moment to release; retry briefly.
		removed := false
		for i := 0; i < 5; i++ {
			time.Sleep(300 * time.Millisecond)
			if err := os.RemoveAll(dir); err == nil {
				removed = true
				break
			}
		}
		if !removed {
			log.Printf("sandbox %s: could not remove %s (remove manually)", id, dir)
		}
	}

	if err := e.store.MarkSandboxDestroyed(id); err != nil {
		return err
	}
	e.ClearPhase(id)
	log.Printf("sandbox %s destroyed", id)
	return nil
}

// removeViaContainer deletes dir using the docker daemon's privileges (the
// sandbox image is guaranteed local, so no pull is involved).
func (e *Engine) removeViaContainer(ctx context.Context, dir string) error {
	name := "sbx-cleanup-" + db.RandomHex(3)
	resp, err := e.cli.ContainerCreate(ctx,
		&container.Config{
			Image:      e.cfg.SandboxBaseImage,
			Entrypoint: []string{"/bin/sh", "-c"},
			Cmd:        []string{"rm -rf /target"},
		},
		&container.HostConfig{
			Binds:      []string{dir + ":/target"},
			AutoRemove: true,
		},
		nil, nil, name)
	if err != nil {
		return err
	}
	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		_ = e.cli.ContainerRemove(ctx, resp.ID, container.RemoveOptions{Force: true})
		return err
	}
	select {
	case err := <-errCh:
		return err
	case st := <-statusCh:
		if st.Error != nil {
			return fmt.Errorf("cleanup container: %s", st.Error.Message)
		}
		if st.StatusCode != 0 {
			return fmt.Errorf("cleanup container exited %d", st.StatusCode)
		}
		return nil
	}
}

// EnsureImage verifies the template image exists on this node. Locally baked
// images (publish flow) are guaranteed present; registry refs (prebuilt,
// pushed from elsewhere) are pulled on demand so trial start stays
// zero-config on a fresh node. setPhase reports the visible "pulling image"
// stage — the cached fast-path is too fast to be worth announcing.
func (e *Engine) EnsureImage(ctx context.Context, ref string, setPhase func(string)) error {
	imgs, err := e.cli.ImageList(ctx, image.ListOptions{
		Filters: filters.NewArgs(filters.Arg("reference", ref)),
	})
	if err != nil {
		return err
	}
	if len(imgs) > 0 {
		return nil
	}
	if strings.Contains(ref, "/") && !strings.HasPrefix(ref, "tpl/") {
		log.Printf("image %q not local — pulling from registry", ref)
		setPhase("pulling image")
		rc, perr := e.cli.ImagePull(ctx, ref, image.PullOptions{})
		if perr != nil {
			return fmt.Errorf("pull %s: %w", ref, perr)
		}
		_, _ = io.Copy(io.Discard, rc)
		rc.Close()
		imgs, err = e.cli.ImageList(ctx, image.ListOptions{
			Filters: filters.NewArgs(filters.Arg("reference", ref)),
		})
		if err != nil {
			return err
		}
		if len(imgs) > 0 {
			return nil
		}
	}
	return fmt.Errorf("image %q not found on node — publish the template first", ref)
}

// ProbeAsync polls the sandbox's loopback upstream until FrankenPHP answers
// (any HTTP response counts), then marks it running. On failure the sandbox
// is destroyed so the slot is freed.
func (e *Engine) ProbeAsync(id, containerID, upstream string) {
	go func() {
		ctx := context.Background()
		url := "http://" + upstream + "/"
		deadline := time.Now().Add(45 * time.Second)
		client := &http.Client{Timeout: 2 * time.Second}
		e.SetPhase(id, "checking app is up")
		for {
			resp, err := client.Get(url)
			if err == nil {
				resp.Body.Close()
				if err := e.store.UpdateSandboxUpstream(id, containerID, upstream); err != nil {
					log.Printf("sandbox %s: mark upstream: %v", id, err)
				}
				if err := e.store.SetSandboxStatus(id, "running"); err != nil {
					log.Printf("sandbox %s: mark running: %v", id, err)
				}
				e.SetPhase(id, "serving")
				log.Printf("sandbox %s is up at %s", id, url)
				return
			}
			if time.Now().After(deadline) {
				log.Printf("sandbox %s never became healthy (%v); destroying", id, err)
				_ = e.store.SetSandboxStatus(id, "failed")
				_ = e.DestroySandbox(ctx, id)
				return
			}
			time.Sleep(time.Second)
		}
	}()
}

// ReconcileOrphans destroys containers/networks from a previous run whose
// sandbox rows are no longer live. Called once at boot; prevents slot leaks
// on a small node after crashes.
func (e *Engine) ReconcileOrphans(ctx context.Context) {
	containers, err := e.cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", LabelApp+"="+LabelAppV)),
	})
	if err != nil {
		log.Printf("reconcile: list containers: %v", err)
		return
	}
	for _, c := range containers {
		id, ok := c.Labels[LabelSbxID]
		if !ok {
			continue
		}
		sb, err := e.store.GetSandbox(id)
		if err == nil && (sb.Status == "starting" || sb.Status == "running" || sb.Status == "exporting") {
			continue // live row: container may belong to it
		}
		status := "missing row"
		if err == nil {
			status = sb.Status
		}
		log.Printf("reconcile: removing orphan container for sandbox %s (%s)", id, status)
		_ = e.cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true})
		_ = e.cli.NetworkRemove(ctx, networkName(id))
	}

	nets, err := e.cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", LabelApp+"="+LabelAppV)),
	})
	if err != nil {
		return
	}
	for _, n := range nets {
		id, ok := n.Labels[LabelSbxID]
		if !ok {
			continue
		}
		if sb, err := e.store.GetSandbox(id); err == nil &&
			(sb.Status == "starting" || sb.Status == "running" || sb.Status == "exporting") {
			continue
		}
		_ = e.cli.NetworkRemove(ctx, n.ID)
	}
}
