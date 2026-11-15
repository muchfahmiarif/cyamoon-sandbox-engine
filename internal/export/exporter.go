// Package export implements the buyer hand-off: tar the sandbox's writable
// /work directory, upload it to S4, and email a single-token download link.
package export

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"sandbox-engine/internal/archivex"
	"sandbox-engine/internal/config"
	"sandbox-engine/internal/db"
	"sandbox-engine/internal/mail"
	"sandbox-engine/internal/storage"
)

// PhaseRecorder is the slice of the engine the exporter needs for the
// console's live stage display. Satisfied by *engine.Engine; kept as an
// interface so export does not import engine (which imports export in tests).
type PhaseRecorder interface {
	SetPhase(id, phase string)
	ClearPhase(id string)
}

type Exporter struct {
	cfg    *config.Config
	store  *db.Store
	st     *storage.Storage
	mailer *mail.Mailer
	// eng provides the transient phase telemetry shown in the web console.
	eng PhaseRecorder
}

func New(cfg *config.Config, store *db.Store, st *storage.Storage, mailer *mail.Mailer, eng PhaseRecorder) *Exporter {
	return &Exporter{cfg: cfg, store: store, st: st, mailer: mailer, eng: eng}
}

// StartExport marks the sandbox as exporting, inserts an export row, and
// runs the build asynchronously. It returns the row plus the download token
// (the token is also emailed; returning it lets the API show it in dev).
func (x *Exporter) StartExport(ctx context.Context, sb *db.Sandbox, user *db.User) (*db.Export, string, error) {
	if sb.Status != "running" && sb.Status != "exporting" {
		return nil, "", fmt.Errorf("sandbox %s is not exportable (status=%s)", sb.ID, sb.Status)
	}
	if sb.Status == "exporting" {
		return nil, "", errors.New("an export is already in progress for this sandbox")
	}
	if err := x.store.SetSandboxStatus(sb.ID, "exporting"); err != nil {
		return nil, "", err
	}

	now := time.Now().Unix()
	token := db.RandomHex(32)
	e := &db.Export{
		SandboxID:  sb.ID,
		UserID:     user.ID,
		TokenHash:  db.HashToken(token),
		StorageKey: fmt.Sprintf("exports/sbx-%s-%d.tar.gz", sb.ID, now),
		Paid:       !x.cfg.PaywallEnforced, // paywall wiring lands with orders
		Status:     "building",
		CreatedAt:  now,
		ExpiresAt:  now + int64(x.cfg.ExportTTLDays*24*3600),
	}
	if err := x.store.InsertExport(e); err != nil {
		_ = x.store.SetSandboxStatus(sb.ID, "running")
		return nil, "", err
	}

	go x.build(context.Background(), e, user, token)
	return e, token, nil
}

func (x *Exporter) build(ctx context.Context, e *db.Export, user *db.User, token string) {
	fail := func(msg string) {
		log.Printf("export %d: FAILED: %s", e.ID, msg)
		_ = x.store.SetExportStatus(e.ID, "failed")
		_ = x.store.SetSandboxStatus(e.SandboxID, "running")
		x.eng.ClearPhase(e.SandboxID)
	}

	workDir := filepath.Join(x.cfg.DataDir, "sandboxes", e.SandboxID, "work")
	if _, err := os.Stat(workDir); err != nil {
		fail("work dir missing: " + err.Error())
		return
	}

	x.eng.SetPhase(e.SandboxID, "packing your files")
	if err := x.upload(ctx, e, workDir); err != nil {
		fail(err.Error())
		return
	}
	if err := x.store.UpdateExportReady(e.ID, e.StorageKey, e.SizeBytes); err != nil {
		fail(err.Error())
		return
	}
	_ = x.store.SetSandboxStatus(e.SandboxID, "running")
	x.eng.SetPhase(e.SandboxID, "serving")

	link := x.cfg.PublicBaseURL + "/d/" + token
	subject := "Your exported project is ready"
	body := fmt.Sprintf(
		"Hi %s,\n\nYour customized project from trial sandbox %s is ready.\n\n"+
			"Download it here (valid for %d days):\n\n  %s\n\n"+
			"The link is single-purpose and expires with the archive.\n",
		user.Name, e.SandboxID, x.cfg.ExportTTLDays, link)
	if err := x.mailer.Send(user.Email, subject, body); err != nil {
		log.Printf("export %d: email failed: %v (archive stays downloadable via /d/<token>)", e.ID, err)
	}
	log.Printf("export %d: ready (%d bytes) for sandbox %s", e.ID, e.SizeBytes, e.SandboxID)
}

// upload streams workDir as a gzipped tar into S4. Size is unknown until the
// tar finishes, so we count bytes on the way through and PATCH the row after.
func (x *Exporter) upload(ctx context.Context, e *db.Export, workDir string) error {
	pr, pw := io.Pipe()
	cw := &countingWriter{w: pw}

	// Producer: walk → tar → gzip → counting → pipe → S4.
	prodErr := make(chan error, 1)
	go func() {
		gz := gzip.NewWriter(cw)
		tw := tar.NewWriter(gz)
		tarErr := archivex.TarDir(workDir, tw)
		// Close in order; each Close flushes. A tar error poisons the pipe so
		// the concurrent PutObject fails too.
		if err := tw.Close(); err != nil && tarErr == nil {
			tarErr = err
		}
		if err := gz.Close(); err != nil && tarErr == nil {
			tarErr = err
		}
		if tarErr != nil {
			prodErr <- pw.CloseWithError(tarErr)
			return
		}
		if err := pw.Close(); err != nil {
			prodErr <- err
			return
		}
		prodErr <- nil
	}()

	putErr := x.st.PutObject(ctx, e.StorageKey, pr, -1, "application/gzip")
	e.SizeBytes = cw.n
	if putErr != nil {
		// Unblock the tar producer: with no reader draining the pipe it
		// would block on write forever, leaking the goroutine and leaving
		// the sandbox stuck in "exporting".
		_ = pw.CloseWithError(putErr)
		return fmt.Errorf("s4 upload: %w", putErr)
	}
	if err := <-prodErr; err != nil {
		return fmt.Errorf("tar: %w", err)
	}
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
