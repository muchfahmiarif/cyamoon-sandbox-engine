package engine

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types"

	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
	"sandbox-engine/internal/export"
	"sandbox-engine/internal/mail"
)

// TestSandboxE2E exercises the real Docker lifecycle: build a template image
// from the generated Dockerfile, start a sandbox, poll it healthy, fetch it,
// destroy it. Gated behind ENGINE_E2E=1 because it needs the local daemon and
// the sandbox-base image:
//
//	docker build -t sandbox-base:latest images/sandbox-laravel
//	ENGINE_E2E=1 go test ./internal/engine -run TestSandboxE2E -v
func TestSandboxE2E(t *testing.T) {
	if os.Getenv("ENGINE_E2E") == "" {
		t.Skip("set ENGINE_E2E=1 (needs local docker daemon + sandbox-base image)")
	}

	cfg := &config.Config{
		DataDir:          t.TempDir(),
		SandboxMemoryMB:  140,
		SandboxCPUs:      0.25,
		SandboxPids:      40,
		DockerRuntime:    "", // daemon default; dev daemons lack runsc
		SandboxBaseImage: "sandbox-base:latest",
	}
	store, err := db.Open(filepath.Join(cfg.DataDir, "engine.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	eng, err := New(cfg, store)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	defer eng.Close()
	ctx := context.Background()

	// --- build the template image exactly as the publisher does ---
	if err := eng.EnsureImage(ctx, cfg.SandboxBaseImage, func(string) {}); err != nil {
		t.Skipf("sandbox-base image missing: %v", err)
	}
	tmp := t.TempDir()
	appDir := filepath.Join(tmp, "ctx", "app")
	for _, d := range []string{"public", "vendor"} {
		if err := os.MkdirAll(filepath.Join(appDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(appDir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("public/index.php", "<?php echo 'SANDBOX_OK';")
	write("composer.json", `{"name":"test/template","require":{}}`)
	write("vendor/autoload.php", "// placeholder\n")
	if err := os.WriteFile(filepath.Join(tmp, "ctx", "Dockerfile"),
		[]byte(strings.ReplaceAll(templateDockerfile, "{{BASE}}", cfg.SandboxBaseImage)), 0o644); err != nil {
		t.Fatal(err)
	}
	ctxTar := filepath.Join(tmp, "ctx.tar")
	if err := writeTar(filepath.Join(tmp, "ctx"), ctxTar); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(ctxTar)
	if err != nil {
		t.Fatal(err)
	}
	buildResp, err := eng.cli.ImageBuild(ctx, f, types.ImageBuildOptions{
		Tags: []string{"tpl/e2e-blog:latest"}, Remove: true, ForceRemove: true,
	})
	if err != nil {
		t.Fatalf("image build: %v", err)
	}
	out, _ := io.ReadAll(buildResp.Body)
	buildResp.Body.Close()
	if bytes.Contains(out, []byte(`"error"`)) {
		t.Fatalf("image build failed: %s", truncate(string(out), 1000))
	}

	// --- template row + sandbox row ---
	tpl := &db.Template{Slug: "e2e-blog", Name: "E2E Blog", Image: "tpl/e2e-blog:latest", SourceKey: "unused"}
	if err := store.CreateTemplate(tpl); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTemplateStatus(tpl.ID, "ready", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedDemoUser("e2e@example.com", "E2E", true, "tok"); err != nil {
		t.Fatal(err)
	}
	user, err := store.GetUserByTokenHash(db.HashToken("tok"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	sb := &db.Sandbox{
		ID: db.RandomHex(5), UserID: user.ID, TemplateID: tpl.ID,
		URL: "https://e2e.sandbox.localhost", Status: "starting",
		CreatedAt: now, TTLEndsAt: now + 1800, LastActiveAt: now,
	}
	if err := store.InsertSandbox(sb); err != nil {
		t.Fatal(err)
	}

	// --- start + probe + fetch ---
	cid, upstream, err := eng.StartSandbox(ctx, sb, tpl.Image)
	if err != nil {
		t.Fatalf("start sandbox: %v", err)
	}
	if cid == "" || upstream == "" {
		t.Fatalf("expected container id and upstream, got %q / %q", cid, upstream)
	}
	eng.ProbeAsync(sb.ID, cid, upstream)
	t.Cleanup(func() { _ = eng.DestroySandbox(context.Background(), sb.ID) })

	deadline := time.Now().Add(90 * time.Second)
	for {
		row, err := store.GetSandbox(sb.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "running" {
			break
		}
		if row.Status == "failed" {
			t.Fatal("sandbox probe failed")
		}
		if time.Now().After(deadline) {
			t.Fatalf("sandbox never became healthy, status=%s", row.Status)
		}
		time.Sleep(time.Second)
	}

	resp, err := http.Get("http://" + upstream + "/")
	if err != nil {
		t.Fatalf("fetch sandbox: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "SANDBOX_OK" {
		t.Fatalf("unexpected body: %q", string(body))
	}

	// --- export without S4 must fail gracefully and restore the sandbox ---
	sb, err = store.GetSandbox(sb.ID) // reload: probe updated the status
	if err != nil {
		t.Fatal(err)
	}
	exp := export.New(cfg, store, nil, mail.New(cfg), eng)
	if _, _, err := exp.StartExport(ctx, sb, user); err != nil {
		t.Logf("export start error (acceptable): %v", err)
	}
	waitFor(t, 30*time.Second, func() bool {
		row, err := store.GetSandbox(sb.ID)
		return err == nil && row.Status == "running"
	}, "export failure did not restore sandbox to running")

	// --- destroy ---
	if err := eng.DestroySandbox(ctx, sb.ID); err != nil {
		t.Fatalf("destroy: %v", err)
	}
	row, err := store.GetSandbox(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "destroyed" {
		t.Fatalf("status = %s, want destroyed", row.Status)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "sandboxes", sb.ID, "work")); !os.IsNotExist(err) {
		t.Fatal("work dir still exists after destroy")
	}
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal(msg)
}
