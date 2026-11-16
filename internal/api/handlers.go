package api

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"time"

	"sandbox-engine/internal/db"
)

// ---------------------------------------------------------------------------
// templates

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	tpls, err := s.templateSnapshot()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tpls == nil {
		tpls = []db.Template{}
	}
	// Storefront-synced templates may be inactive (pruned/archived by the
	// merchandising sync). Regular users see only active ones; admins see
	// everything so they can debug a hidden template.
	if u := userFrom(r.Context()); u == nil || !u.IsAdmin {
		visible := make([]db.Template, 0, len(tpls))
		for _, t := range tpls {
			if t.Active {
				visible = append(visible, t)
			}
		}
		tpls = visible
	}
	writeJSON(w, http.StatusOK, tpls)
}

// templateSnapshot serves the template listing from memory. The store's
// change hook flips tplDirty on every templates-table write, so the listing
// reloads exactly once after the next mutation instead of on every request.
// On a transient SQLite read error the last good snapshot is served — the
// listing is cosmetic, correctness resumes on the next mutation or restart.
func (s *Server) templateSnapshot() ([]db.Template, error) {
	if snap := s.tplSnap.Load(); snap != nil && !s.tplDirty.Load() {
		return *snap, nil
	}
	tpls, err := s.store.ListTemplates()
	if err != nil {
		if snap := s.tplSnap.Load(); snap != nil {
			log.Printf("api: template list reload failed, serving snapshot: %v", err)
			return *snap, nil
		}
		return nil, err
	}
	s.tplSnap.Store(&tpls)
	s.tplDirty.Store(false)
	return tpls, nil
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)

type createTemplateReq struct {
	Slug       string `json:"slug"`
	Name       string `json:"name"`
	SourceKey  string `json:"source_key"` // S4 key of the template zip
	Image      string `json:"image"`      // prebuilt image ref (skips the S4/publish flow)
	PriceCents int64  `json:"price_cents"`
}

func (s *Server) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	var req createTemplateReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if !slugRe.MatchString(req.Slug) {
		writeErr(w, http.StatusBadRequest, "slug must match [a-z0-9-]")
		return
	}

	// Prebuilt registration: the image was pushed from elsewhere (e.g. Docker
	// Hub) and pulled to the node at trial start — no source zip, no build.
	// Idempotent per slug, so re-registering an updated tag just updates.
	if req.Image != "" {
		if req.SourceKey != "" {
			writeErr(w, http.StatusBadRequest, "give either image or source_key, not both")
			return
		}
		if err := s.store.DevUpsertTemplateReady(req.Slug, req.Name, req.Image); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		tpl, err := s.store.GetTemplateBySlug(req.Slug)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, tpl)
		return
	}

	if req.SourceKey == "" {
		writeErr(w, http.StatusBadRequest, "source_key is required")
		return
	}
	tpl := &db.Template{
		Slug:       req.Slug,
		Name:       req.Name,
		Image:      "tpl/" + req.Slug + ":latest",
		SourceKey:  req.SourceKey,
		PriceCents: req.PriceCents,
	}
	if err := s.store.CreateTemplate(tpl); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, tpl)
}

func (s *Server) handlePublishTemplate(w http.ResponseWriter, r *http.Request) {
	slug := pathValue(r, "slug")
	if err := s.pub.PublishTemplate(r.Context(), slug); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "template not found")
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"slug": slug, "status": "building"})
}

// ---------------------------------------------------------------------------
// sandboxes

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request) {
	sbs, err := s.store.ListSandboxesByUser(userFrom(r.Context()).ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if sbs == nil {
		sbs = []db.Sandbox{}
	}
	writeJSON(w, http.StatusOK, sandboxViews(s, sbs, time.Now().Unix()))
}

type createSandboxReq struct {
	Template string `json:"template"`
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request) {
	var req createSandboxReq
	if !decodeJSON(w, r, &req) {
		return
	}
	user := userFrom(r.Context())

	tpl, err := s.store.GetTemplateBySlug(req.Template)
	if err != nil {
		writeErr(w, http.StatusNotFound, "template not found")
		return
	}
	if tpl.Status != "ready" {
		writeErr(w, http.StatusConflict, "template is not ready (status="+tpl.Status+")")
		return
	}
	if !tpl.Active {
		// Pruned/archived by the merchandising sync — the storefront no
		// longer sells this template, so no new trials.
		writeErr(w, http.StatusConflict, "template is not available")
		return
	}

	// Admission control: this is what protects the 2GB box. Beyond capacity
	// the API queues instead of overcommitting (product: "join the queue").
	if mine, _ := s.store.CountSandboxesForUser(user.ID, "starting", "running", "exporting"); mine > 0 {
		if !user.IsAdmin { // admins may debug with a second sandbox
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": "sandbox_already_active",
			})
			return
		}
	}
	if n, _ := s.store.CountSandboxesInStatuses("starting", "running", "exporting"); n >= s.cfg.MaxActive {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "all_trial_slots_busy",
		})
		return
	}

	now := time.Now().Unix()
	sb := &db.Sandbox{
		ID:           db.RandomHex(5),
		UserID:       user.ID,
		TemplateID:   tpl.ID,
		URL:          "https://" + db.RandomHex(5) + "." + s.cfg.BaseDomain,
		Status:       "starting",
		CreatedAt:    now,
		TTLEndsAt:    now + int64(s.cfg.SandboxTTLMinutes*60),
		LastActiveAt: now,
	}
	sb.URL = "https://" + sb.ID + "." + s.cfg.BaseDomain
	if err := s.store.InsertSandbox(sb); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	containerID, upstream, err := s.eng.StartSandbox(r.Context(), sb, tpl.Image)
	if err != nil {
		_ = s.store.SetSandboxStatus(sb.ID, "failed")
		writeErr(w, http.StatusInternalServerError, "start sandbox: "+err.Error())
		return
	}
	s.eng.ProbeAsync(sb.ID, containerID, upstream)

	writeJSON(w, http.StatusCreated, sandboxView(sb, tpl.Slug, now, s.eng.Phase(sb.ID)))
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.ownedSandbox(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, sandboxView(sb, sb.TemplateSlug, time.Now().Unix(), s.eng.Phase(sb.ID)))
}

func (s *Server) handleDestroySandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.ownedSandbox(w, r)
	if !ok {
		return
	}
	if err := s.eng.DestroySandbox(r.Context(), sb.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleExportSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.ownedSandbox(w, r)
	if !ok {
		return
	}
	if sb.Status != "running" {
		writeErr(w, http.StatusConflict, "sandbox must be running to export (status="+sb.Status+")")
		return
	}
	e, token, err := s.exp.StartExport(r.Context(), sb, userFrom(r.Context()))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"export_id":    e.ID,
		"status":       e.Status,
		"expires_at":   e.ExpiresAt,
		"download_url": s.cfg.PublicBaseURL + "/d/" + token,
	})
}

// ---------------------------------------------------------------------------
// users (guest accounts for the web frontend)

type createUserReq struct {
	Email  string `json:"email"`
	Name   string `json:"name"`
	Upsert bool   `json:"upsert"`
}

// handleCreateUser provisions a user + token in one call. The web frontend
// calls this with the admin token on a visitor's first request, then keeps
// the returned token in an httpOnly cookie; the token never reaches page JS.
// With upsert=true the call is idempotent per email: an existing user gets a
// fresh token instead of a conflict. This is how SSO logins attach to (or
// create) the engine account behind the IdP identity.
func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req createUserReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Upsert && req.Email != "" {
		if existing, err := s.store.GetUserByEmail(req.Email); err == nil {
			token := db.RandomHex(32)
			if err := s.store.AddTokenForUser(existing.ID, token); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"id": existing.ID, "email": existing.Email, "name": existing.Name, "token": token,
			})
			return
		} else if !errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if req.Email == "" {
		req.Email = "guest-" + db.RandomHex(5) + "@trial.local"
	}
	if req.Name == "" {
		req.Name = "Guest"
	}
	u, err := s.store.CreateUser(req.Email, req.Name, false)
	if err != nil {
		writeErr(w, http.StatusConflict, "could not create user (email already taken?)")
		return
	}
	token := db.RandomHex(32)
	if err := s.store.AddTokenForUser(u.ID, token); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": u.ID, "email": u.Email, "name": u.Name, "token": token,
	})
}

// handleMe reports who the bearer token belongs to. The web frontend uses it
// to show the signed-in identity in the header.
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "email": u.Email, "name": u.Name, "is_admin": u.IsAdmin,
	})
}

// ownedSandbox loads the sandbox from the path and enforces ownership
// (admins may access any sandbox).
func (s *Server) ownedSandbox(w http.ResponseWriter, r *http.Request) (*db.Sandbox, bool) {
	id := pathValue(r, "id")
	sb, err := s.store.GetSandbox(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "sandbox not found")
		return nil, false
	}
	u := userFrom(r.Context())
	if sb.UserID != u.ID && !u.IsAdmin {
		writeErr(w, http.StatusForbidden, "not your sandbox")
		return nil, false
	}
	return sb, true
}

// ---------------------------------------------------------------------------
// download (token auth, no bearer)

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	token := pathValue(r, "token")
	e, err := s.store.GetExportByTokenHash(db.HashToken(token))
	if err != nil {
		writeErr(w, http.StatusNotFound, "unknown download link")
		return
	}
	now := time.Now().Unix()
	if e.Status != "ready" {
		writeErr(w, http.StatusGone, "export is not available (status="+e.Status+")")
		return
	}
	if e.ExpiresAt <= now {
		writeErr(w, http.StatusGone, "export archive expired")
		return
	}
	if s.cfg.PaywallEnforced && !e.Paid {
		writeErr(w, http.StatusPaymentRequired, "purchase required before download")
		return
	}
	presigned, err := s.presign(r.Context(), e.StorageKey)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.store.IncrementExportDownloads(e.ID)
	http.Redirect(w, r, presigned, http.StatusFound)
}

// ---------------------------------------------------------------------------
// view models

type sandboxVM struct {
	ID           string `json:"id"`
	Template     string `json:"template"`
	URL          string `json:"url"`
	Upstream     string `json:"upstream"`
	Status       string `json:"status"`
	Phase        string `json:"phase,omitempty"` // transient stage telemetry, may be empty
	CreatedAt    int64  `json:"created_at"`
	TTLEndsAt    int64  `json:"ttl_ends_at"`
	ExpiresInSec int64  `json:"expires_in_seconds"`
}

func sandboxView(sb *db.Sandbox, slug string, now int64, phase string) sandboxVM {
	remaining := sb.TTLEndsAt - now
	if remaining < 0 {
		remaining = 0
	}
	return sandboxVM{
		ID: sb.ID, Template: slug, URL: sb.URL, Upstream: sb.Upstream,
		Status: sb.Status, Phase: phase, CreatedAt: sb.CreatedAt,
		TTLEndsAt: sb.TTLEndsAt, ExpiresInSec: remaining,
	}
}

func sandboxViews(s *Server, sbs []db.Sandbox, now int64) []sandboxVM {
	out := make([]sandboxVM, 0, len(sbs))
	for i := range sbs {
		out = append(out, sandboxView(&sbs[i], sbs[i].TemplateSlug, now, s.eng.Phase(sbs[i].ID)))
	}
	return out
}
