package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// openV1 creates a store file at schema v1 (pre-merchsync columns), so the
// next Open exercises the chained v1 -> v2 migration on a real deployment
// shape rather than a fresh install.
func openV1(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "engine.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// The v1 templates table exactly as schema.sql had it before v2.
	v1 := `
CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY,
    email TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL DEFAULT '',
    is_admin INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS templates (
    id INTEGER PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    image TEXT NOT NULL,
    source_key TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'building', 'ready', 'failed')),
    status_message TEXT NOT NULL DEFAULT '',
    price_cents INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
INSERT INTO templates (slug, name, image, source_key, status, price_cents, created_at, updated_at)
VALUES ('acorn-classic', 'Acorn Classic', 'muchfahmiarif/sbx-tpl-acorn-classic:v1', '', 'ready', 1190000, 1, 1);
PRAGMA user_version = 1;`
	if _, err := raw.Exec(v1); err != nil {
		t.Fatalf("seed v1 schema: %v", err)
	}
	return path
}

func TestMigrationV1ToV2AndSyncMerch(t *testing.T) {
	path := openV1(t)
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open+migrate: %v", err)
	}
	defer store.Close()

	var v int
	if err := store.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != schemaVersion {
		t.Fatalf("user_version = %d (err=%v), want %d", v, err, schemaVersion)
	}

	// The migrated row keeps its data and gains the v2 defaults.
	tpl, err := store.GetTemplateBySlug("acorn-classic")
	if err != nil {
		t.Fatalf("get after migrate: %v", err)
	}
	if !tpl.Active || tpl.ThumbURL != "" || tpl.PriceCents != 1190000 {
		t.Fatalf("migrated row wrong: %+v", tpl)
	}

	// A template the storefront no longer knows — it must get pruned.
	if err := store.CreateTemplate(&Template{
		Slug: "legacy-only", Name: "Legacy", Image: "legacy-img", SourceKey: "", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}

	// SyncMerch: one changed row updates, unknown payload slugs are skipped,
	// and the template missing from the payload is pruned to inactive.
	entries := []MerchEntry{
		{Slug: "acorn-classic", Name: "Acorn Classic Dashboard", PriceCents: 1290000,
			ThumbURL: "https://img.example/acorn.png", Active: true},
		{Slug: "not-on-engine", Name: "Ghost", PriceCents: 1, ThumbURL: "x", Active: false},
	}
	n, err := store.SyncMerch(context.Background(), entries)
	if err != nil {
		t.Fatalf("sync merch: %v", err)
	}
	if n != 2 {
		t.Fatalf("changed = %d, want 2 (acorn update + legacy prune)", n)
	}

	tpl, err = store.GetTemplateBySlug("acorn-classic")
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Name != "Acorn Classic Dashboard" || tpl.PriceCents != 1290000 ||
		tpl.ThumbURL != "https://img.example/acorn.png" || !tpl.Active {
		t.Fatalf("sync did not apply: %+v", tpl)
	}
	// Engine-owned fields untouched.
	if tpl.Status != "ready" || tpl.Image != "muchfahmiarif/sbx-tpl-acorn-classic:v1" {
		t.Fatalf("engine-owned fields were modified: %+v", tpl)
	}
	legacy, err := store.GetTemplateBySlug("legacy-only")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Active {
		t.Fatal("template missing from the payload was not pruned")
	}
	// CreateTemplate inserts with the schema-default status; assert prune
	// left it (and the image ref) untouched.
	if legacy.Status != "pending" || legacy.Image != "legacy-img" {
		t.Fatalf("prune modified engine-owned fields: %+v", legacy)
	}

	// Identical payload → zero writes.
	n, err = store.SyncMerch(context.Background(), entries)
	if err != nil || n != 0 {
		t.Fatalf("second sync changed = %d (err=%v), want 0", n, err)
	}

	// Deactivation flows through the same path.
	entries[0].Active = false
	if n, _ := store.SyncMerch(context.Background(), entries); n != 1 {
		t.Fatalf("deactivate changed = %d, want 1", n)
	}
	tpl, _ = store.GetTemplateBySlug("acorn-classic")
	if tpl.Active {
		t.Fatal("active flag did not clear")
	}
}

func TestTemplatesChangedHook(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "engine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	fired := 0
	store.SetTemplatesChangedHook(func() { fired++ })

	if err := store.CreateTemplate(&Template{Slug: "t1", Name: "T1", Image: "img"}); err != nil {
		t.Fatal(err)
	}
	tpl, _ := store.GetTemplateBySlug("t1")
	if err := store.SetTemplateStatus(tpl.ID, "ready", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SyncMerch(context.Background(), []MerchEntry{
		{Slug: "t1", Name: "T1 v2", PriceCents: 990000, ThumbURL: "u", Active: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SyncMerch(context.Background(), []MerchEntry{
		{Slug: "t1", Name: "T1 v2", PriceCents: 990000, ThumbURL: "u", Active: true},
	}); err != nil {
		t.Fatal(err)
	}

	// create + status + changed-sync = 3; the no-op sync must not fire it.
	if fired != 3 {
		t.Fatalf("hook fired %d times, want 3", fired)
	}
}
