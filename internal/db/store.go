package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

var ErrNotFound = errors.New("not found")

type User struct {
	ID        int64
	Email     string
	Name      string
	IsAdmin   bool
	CreatedAt int64
}

type Template struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Image         string `json:"image"`
	SourceKey     string `json:"source_key"`
	Status        string `json:"status"`
	StatusMessage string `json:"status_message"`
	PriceCents    int64  `json:"price_cents"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}

type Sandbox struct {
	ID           string
	UserID       int64
	TemplateID   int64
	NodeID       int64
	ContainerID  string
	Upstream     string
	URL          string
	Status       string
	CreatedAt    int64
	TTLEndsAt    int64
	LastActiveAt int64
	DestroyedAt  sql.NullInt64

	// joined, filled by ListSandboxesByUser/GetSandbox
	TemplateSlug string
	UserEmail    string
}

type Export struct {
	ID         int64
	SandboxID  string
	UserID     int64
	TokenHash  string
	StorageKey string
	SizeBytes  int64
	Paid       bool
	Status     string
	CreatedAt  int64
	ExpiresAt  int64
	Downloads  int64
}

// RandomHex returns n crypto-random bytes, hex-encoded (length 2n).
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand failure is not recoverable
	}
	return hex.EncodeToString(b)
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// seed / nodes

// SeedDemoUser creates (or updates) the dev user and registers the given
// plaintext API token for it. Token may be empty to only ensure the user.
func (s *Store) SeedDemoUser(email, name string, isAdmin bool, token string) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`
		INSERT INTO users (email, name, is_admin, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET is_admin = excluded.is_admin`,
		email, name, boolInt(isAdmin), now)
	if err != nil {
		return err
	}
	if token == "" {
		return nil
	}
	var uid int64
	if err := s.db.QueryRow(`SELECT id FROM users WHERE email = ?`, email).Scan(&uid); err != nil {
		return err
	}
	_, err = s.db.Exec(`
		INSERT INTO api_tokens (user_id, token_hash, created_at) VALUES (?, ?, ?)
		ON CONFLICT(token_hash) DO NOTHING`,
		uid, HashToken(token), now)
	return err
}

func (s *Store) EnsureNode(name string, capacity int) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`
		INSERT INTO nodes (name, capacity, last_seen_at, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET capacity = excluded.capacity, last_seen_at = excluded.last_seen_at`,
		name, capacity, now, now)
	return err
}

// CreateUser inserts a brand-new user; fails on duplicate email.
func (s *Store) CreateUser(email, name string, isAdmin bool) (*User, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec(`
		INSERT INTO users (email, name, is_admin, created_at) VALUES (?, ?, ?, ?)`,
		email, name, boolInt(isAdmin), now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Email: email, Name: name, IsAdmin: isAdmin, CreatedAt: now}, nil
}

// AddTokenForUser registers a token for an existing user.
func (s *Store) AddTokenForUser(userID int64, token string) error {
	_, err := s.db.Exec(`
		INSERT INTO api_tokens (user_id, token_hash, created_at) VALUES (?, ?, ?)
		ON CONFLICT(token_hash) DO NOTHING`,
		userID, HashToken(token), time.Now().Unix())
	return err
}

// ---------------------------------------------------------------------------
// auth

func (s *Store) GetUserByTokenHash(hash string) (*User, error) {
	u := &User{}
	var admin int
	err := s.db.QueryRow(`
		SELECT u.id, u.email, u.name, u.is_admin, u.created_at
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ?`, hash).
		Scan(&u.ID, &u.Email, &u.Name, &admin, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.IsAdmin = admin == 1
	return u, nil
}

func (s *Store) GetUserByEmail(email string) (*User, error) {
	u := &User{}
	var admin int
	err := s.db.QueryRow(`SELECT id, email, name, is_admin, created_at FROM users WHERE email = ?`, email).
		Scan(&u.ID, &u.Email, &u.Name, &admin, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.IsAdmin = admin == 1
	return u, nil
}

func (s *Store) GetUserByID(id int64) (*User, error) {
	u := &User{}
	var admin int
	err := s.db.QueryRow(`SELECT id, email, name, is_admin, created_at FROM users WHERE id = ?`, id).
		Scan(&u.ID, &u.Email, &u.Name, &admin, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.IsAdmin = admin == 1
	return u, nil
}

// ---------------------------------------------------------------------------
// templates

func (s *Store) CreateTemplate(t *Template) error {
	now := time.Now().Unix()
	res, err := s.db.Exec(`
		INSERT INTO templates (slug, name, image, source_key, price_cents, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.Slug, t.Name, t.Image, t.SourceKey, t.PriceCents, now, now)
	if err != nil {
		return err
	}
	t.ID, _ = res.LastInsertId()
	t.CreatedAt, t.UpdatedAt = now, now
	return nil
}

func (s *Store) ListTemplates() ([]Template, error) {
	rows, err := s.db.Query(`
		SELECT id, slug, name, image, source_key, status, status_message, price_cents, created_at, updated_at
		FROM templates ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Template
	for rows.Next() {
		var t Template
		if err := rows.Scan(&t.ID, &t.Slug, &t.Name, &t.Image, &t.SourceKey,
			&t.Status, &t.StatusMessage, &t.PriceCents, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetTemplateBySlug(slug string) (*Template, error) {
	t := &Template{}
	err := s.db.QueryRow(`
		SELECT id, slug, name, image, source_key, status, status_message, price_cents, created_at, updated_at
		FROM templates WHERE slug = ?`, slug).
		Scan(&t.ID, &t.Slug, &t.Name, &t.Image, &t.SourceKey,
			&t.Status, &t.StatusMessage, &t.PriceCents, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

func (s *Store) SetTemplateStatus(id int64, status, message string) error {
	_, err := s.db.Exec(`UPDATE templates SET status = ?, status_message = ?, updated_at = ? WHERE id = ?`,
		status, message, time.Now().Unix(), id)
	return err
}

// DevUpsertTemplateReady creates or updates a template row and marks it
// ready without going through the S4 publish flow — a dev helper for when
// storage isn't configured. The docker image must already exist on the node.
func (s *Store) DevUpsertTemplateReady(slug, name, image string) error {
	now := time.Now().Unix()
	_, err := s.db.Exec(`
		INSERT INTO templates (slug, name, image, source_key, status, status_message, created_at, updated_at)
		VALUES (?, ?, ?, '', 'ready', '', ?, ?)
		ON CONFLICT(slug) DO UPDATE SET
			name = excluded.name, image = excluded.image, status = 'ready',
			status_message = '', updated_at = excluded.updated_at`,
		slug, name, image, now, now)
	return err
}

// ResetBuildingTemplates marks any template stuck in "building" (e.g. after a
// process restart mid-publish) as failed so it can be retried.
func (s *Store) ResetBuildingTemplates() error {
	_, err := s.db.Exec(`UPDATE templates SET status = 'failed', status_message = 'interrupted by restart' WHERE status = 'building'`)
	return err
}

// ---------------------------------------------------------------------------
// sandboxes

func (s *Store) InsertSandbox(sb *Sandbox) error {
	_, err := s.db.Exec(`
		INSERT INTO sandboxes (id, user_id, template_id, node_id, url, status, created_at, ttl_ends_at, last_active_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sb.ID, sb.UserID, sb.TemplateID, sb.NodeID, sb.URL, sb.Status,
		sb.CreatedAt, sb.TTLEndsAt, sb.LastActiveAt)
	return err
}

func scanSandbox(row interface{ Scan(...any) error }) (*Sandbox, error) {
	sb := &Sandbox{}
	var slug, email sql.NullString
	err := row.Scan(&sb.ID, &sb.UserID, &sb.TemplateID, &sb.ContainerID, &sb.Upstream, &sb.URL,
		&sb.Status, &sb.CreatedAt, &sb.TTLEndsAt, &sb.LastActiveAt, &sb.DestroyedAt, &slug, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sb.TemplateSlug = slug.String
	sb.UserEmail = email.String
	return sb, nil
}

const sandboxSelect = `
	SELECT s.id, s.user_id, s.template_id, s.container_id, s.upstream, s.url, s.status,
	       s.created_at, s.ttl_ends_at, s.last_active_at, s.destroyed_at,
	       t.slug, u.email
	FROM sandboxes s
	JOIN templates t ON t.id = s.template_id
	JOIN users u ON u.id = s.user_id`

func (s *Store) GetSandbox(id string) (*Sandbox, error) {
	return scanSandbox(s.db.QueryRow(sandboxSelect+` WHERE s.id = ?`, id))
}

func (s *Store) ListSandboxesByUser(userID int64) ([]Sandbox, error) {
	rows, err := s.db.Query(sandboxSelect+` WHERE s.user_id = ? ORDER BY s.created_at DESC LIMIT 50`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sandbox
	for rows.Next() {
		sb, err := scanSandbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sb)
	}
	return out, rows.Err()
}

func (s *Store) CountSandboxesInStatuses(statuses ...string) (int, error) {
	q := `SELECT COUNT(*) FROM sandboxes WHERE status IN (` +
		strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + `)`
	args := make([]any, len(statuses))
	for i, st := range statuses {
		args[i] = st
	}
	var n int
	err := s.db.QueryRow(q, args...).Scan(&n)
	return n, err
}

// CountSandboxesForUser counts one user's sandboxes in the given statuses —
// the per-user "one trial at a time" limit.
func (s *Store) CountSandboxesForUser(userID int64, statuses ...string) (int, error) {
	q := `SELECT COUNT(*) FROM sandboxes WHERE user_id = ? AND status IN (` +
		strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + `)`
	args := make([]any, 0, len(statuses)+1)
	args = append(args, userID)
	for _, st := range statuses {
		args = append(args, st)
	}
	var n int
	err := s.db.QueryRow(q, args...).Scan(&n)
	return n, err
}

func (s *Store) UpdateSandboxUpstream(id, containerID, upstream string) error {
	_, err := s.db.Exec(`UPDATE sandboxes SET container_id = ?, upstream = ? WHERE id = ?`,
		containerID, upstream, id)
	return err
}

func (s *Store) SetSandboxStatus(id, status string) error {
	_, err := s.db.Exec(`UPDATE sandboxes SET status = ? WHERE id = ?`, status, id)
	return err
}

func (s *Store) MarkSandboxDestroyed(id string) error {
	_, err := s.db.Exec(`UPDATE sandboxes SET status = 'destroyed', destroyed_at = ? WHERE id = ?`,
		time.Now().Unix(), id)
	return err
}

func (s *Store) ListSandboxesExpired(now int64) ([]Sandbox, error) {
	rows, err := s.db.Query(sandboxSelect+` WHERE s.status IN ('starting','running') AND s.ttl_ends_at <= ?`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sandbox
	for rows.Next() {
		sb, err := scanSandbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sb)
	}
	return out, rows.Err()
}

// ListSandboxesStale finds sandboxes stuck in the given statuses for longer
// than maxAge seconds (crashed probe, deadlocked export, ...).
func (s *Store) ListSandboxesStale(now int64, statuses []string, maxAge int64) ([]Sandbox, error) {
	q := sandboxSelect + ` WHERE s.status IN (` +
		strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + `) AND s.created_at <= ?`
	args := make([]any, 0, len(statuses)+1)
	for _, st := range statuses {
		args = append(args, st)
	}
	args = append(args, now-maxAge)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sandbox
	for rows.Next() {
		sb, err := scanSandbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sb)
	}
	return out, rows.Err()
}

// ResetExportingSandboxes moves rows left in "exporting" by a restart back to
// "running" so the sweeper can age them out normally.
func (s *Store) ResetExportingSandboxes() error {
	_, err := s.db.Exec(`UPDATE sandboxes SET status = 'running' WHERE status = 'exporting'`)
	return err
}

// ---------------------------------------------------------------------------
// exports

func (s *Store) InsertExport(e *Export) error {
	res, err := s.db.Exec(`
		INSERT INTO exports (sandbox_id, user_id, token_hash, storage_key, paid, status, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.SandboxID, e.UserID, e.TokenHash, e.StorageKey, boolInt(e.Paid), e.Status, e.CreatedAt, e.ExpiresAt)
	if err != nil {
		return err
	}
	e.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) GetExportByTokenHash(hash string) (*Export, error) {
	e := &Export{}
	var paid int
	err := s.db.QueryRow(`
		SELECT id, sandbox_id, user_id, token_hash, storage_key, size_bytes, paid, status, created_at, expires_at, downloads
		FROM exports WHERE token_hash = ?`, hash).
		Scan(&e.ID, &e.SandboxID, &e.UserID, &e.TokenHash, &e.StorageKey, &e.SizeBytes, &paid, &e.Status, &e.CreatedAt, &e.ExpiresAt, &e.Downloads)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	e.Paid = paid == 1
	return e, nil
}

func (s *Store) SetExportStatus(id int64, status string) error {
	_, err := s.db.Exec(`UPDATE exports SET status = ? WHERE id = ?`, status, id)
	return err
}

func (s *Store) UpdateExportReady(id int64, storageKey string, sizeBytes int64) error {
	_, err := s.db.Exec(`UPDATE exports SET storage_key = ?, size_bytes = ?, status = 'ready' WHERE id = ?`,
		storageKey, sizeBytes, id)
	return err
}

func (s *Store) MarkExportPaid(id int64) error {
	_, err := s.db.Exec(`UPDATE exports SET paid = 1 WHERE id = ?`, id)
	return err
}

func (s *Store) IncrementExportDownloads(id int64) error {
	_, err := s.db.Exec(`UPDATE exports SET downloads = downloads + 1 WHERE id = ?`, id)
	return err
}

func (s *Store) ListExportsExpired(now int64) ([]Export, error) {
	rows, err := s.db.Query(`
		SELECT id, sandbox_id, user_id, token_hash, storage_key, size_bytes, paid, status, created_at, expires_at, downloads
		FROM exports WHERE status = 'ready' AND expires_at <= ?`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Export
	for rows.Next() {
		var e Export
		var paid int
		if err := rows.Scan(&e.ID, &e.SandboxID, &e.UserID, &e.TokenHash, &e.StorageKey, &e.SizeBytes, &paid, &e.Status, &e.CreatedAt, &e.ExpiresAt, &e.Downloads); err != nil {
			return nil, err
		}
		e.Paid = paid == 1
		out = append(out, e)
	}
	return out, rows.Err()
}

// ResetStuckExports marks exports left in "building" by a restart as failed.
func (s *Store) ResetStuckExports() error {
	_, err := s.db.Exec(`UPDATE exports SET status = 'failed' WHERE status = 'building'`)
	return err
}

// ---------------------------------------------------------------------------

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
