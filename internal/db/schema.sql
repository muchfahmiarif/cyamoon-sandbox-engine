-- schema v2: users, tokens, templates, nodes, sandboxes, exports.
-- Timestamps are Unix seconds.

CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY,
    email TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL DEFAULT '',
    is_admin INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS api_tokens (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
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
    -- Storefront merchandising, synced FROM the cyamoon backend (see
    -- internal/merchsync). `image` stays the runtime container image ref;
    -- thumb_url is the storefront cover/screenshot. active=false hides the
    -- template from listings without touching engine-owned status.
    active INTEGER NOT NULL DEFAULT 1,
    thumb_url TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

-- Kept for the future multi-node agent model: the engine registers itself
-- here on boot. Capacity is enforced per-node in code for now.
CREATE TABLE IF NOT EXISTS nodes (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    capacity INTEGER NOT NULL DEFAULT 0,
    last_seen_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sandboxes (
    id TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id),
    template_id INTEGER NOT NULL REFERENCES templates(id),
    node_id INTEGER NOT NULL DEFAULT 1,
    container_id TEXT NOT NULL DEFAULT '',
    upstream TEXT NOT NULL DEFAULT '',   -- 127.0.0.1:<port>, for the edge proxy
    url TEXT NOT NULL DEFAULT '',        -- https://<id>.<base_domain>
    status TEXT NOT NULL DEFAULT 'starting'
        CHECK (status IN ('starting', 'running', 'exporting', 'destroyed', 'failed')),
    created_at INTEGER NOT NULL,
    ttl_ends_at INTEGER NOT NULL,
    last_active_at INTEGER NOT NULL,
    destroyed_at INTEGER
);

CREATE INDEX IF NOT EXISTS idx_sandboxes_status ON sandboxes(status);
CREATE INDEX IF NOT EXISTS idx_sandboxes_ttl ON sandboxes(ttl_ends_at);

CREATE TABLE IF NOT EXISTS exports (
    id INTEGER PRIMARY KEY,
    sandbox_id TEXT NOT NULL REFERENCES sandboxes(id),
    user_id INTEGER NOT NULL REFERENCES users(id),
    token_hash TEXT NOT NULL UNIQUE,     -- sha256 of the download token
    storage_key TEXT NOT NULL,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    paid INTEGER NOT NULL DEFAULT 0,     -- wired to orders later
    status TEXT NOT NULL DEFAULT 'building'
        CHECK (status IN ('building', 'ready', 'purged', 'failed')),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,         -- retention cutoff
    downloads INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_exports_expires ON exports(expires_at);
