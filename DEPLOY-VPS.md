# Deploy the sandbox stack on the VPS

Targets: `engine.cyamoon.com` (Go engine API) and `sandbox.cyamoon.com`
(SvelteKit web app). Sandbox containers themselves never get public
hostnames — the web app proxies each trial through
`sandbox.cyamoon.com/preview/<id>/...`, so **no wildcard DNS is needed**.

## 1. Host prerequisites

```bash
# Docker + compose plugin (if not already there)
curl -fsSL https://get.docker.com | sh
```

### gVisor (runsc)

Sandbox containers run under gVisor on the HOST daemon — the engine only
talks to the daemon through the mounted socket, so install runsc on the host,
not in any container.

Use the automated installer (downloads the latest GitHub release tarball,
verifies its SHA256, registers the runtime):

```bash
scp deploy/install-gvisor.sh root@<vps>:/root/
ssh root@<vps> 'sudo /root/install-gvisor.sh'
```

> Note: Google removed the old gVisor apt repo (`storage.googleapis.com/gvisor/releases
> release/main` now 404s "no Release file"). If a guide tells you to add that
> sources line, it's outdated — the installer handles the new tarball flow and
> cleans up any stale `gvisor.list` left by a failed attempt.

Manual equivalent, if you prefer:

```bash
ARCH=$(uname -m)   # x86_64 or aarch64
TAG=$(curl -fsSL https://api.github.com/repos/google/gvisor/releases?per_page=1 \
      | grep tag_name | cut -d'"' -f4)
curl -fSL -o /tmp/gvisor.tar.bz2 \
  "https://github.com/google/gvisor/releases/download/${TAG}/gvisor-${ARCH}.tar.bz2"
tar -xjf /tmp/gvisor.tar.bz2 runsc -C /tmp
install -m 0755 /tmp/runsc /usr/local/bin/runsc
```

Register it as a Docker runtime in `/etc/docker/daemon.json`:

```json
{
  "runtimes": {
    "runsc": {
      "path": "runsc",
      "runtimeArgs": ["--debug=false"]
    }
  }
}
```

```bash
sudo systemctl restart docker
docker info | grep -i runtimes   # must list runsc
```

If runsc is missing/broken, the engine logs a warning and falls back to the
daemon default (runc) — check `docker compose logs engine`.

### Base image

Build the FrankenPHP sandbox base on the node once (templates are built FROM
it, and trial containers derive from template images):

```bash
cd images/sandbox-laravel && docker build -t sandbox-base:latest .
```

## 2. DNS (Cloudflare Tunnel — recommended)

Nothing is exposed publicly: cloudflared dials out to Cloudflare and ingress
routes hostnames to loopback ports on the VPS. See
`deploy/cloudflared-config.yml` for the mapping:

| hostname | tunnel service (loopback) |
|---|---|
| `engine.cyamoon.com` | `http://127.0.0.1:5050` → engine container :8080 |
| `sandbox.cyamoon.com` | `http://127.0.0.1:5051` → web container :3000 |

```bash
cloudflared tunnel create sandbox
cloudflared tunnel route dns sandbox engine.cyamoon.com
cloudflared tunnel route dns sandbox sandbox.cyamoon.com
cp deploy/cloudflared-config.yml /etc/cloudflared/config.yml  # fill <TUNNEL-ID>
systemctl enable --now cloudflared
```

With the tunnel, the compose `caddy` service is not needed — comment it (and
its 80/443 port mappings) out, or just leave it stopped.

### Alternative: direct A records + Caddy

| record | type | value | proxy |
|---|---|---|---|
| `engine.cyamoon.com` | A | VPS IP | DNS only (grey cloud) until Caddy has a cert, then optional |
| `sandbox.cyamoon.com` | A | VPS IP | same |

If you keep the records orange-clouded, switch SSL/TLS mode to **Full**
(strict) so Cloudflare talks HTTPS to Caddy; with Flexible the ACME
HTTP-01 challenge still works (port 80 passes through) but traffic inside
is unencrypted — prefer Full.

## 3. Environment files

```bash
cd /opt/sandbox                       # clone/copy the sandbox/ directory here
cp deploy/.env.example deploy/.env    # fill MinIO root creds
cp engine/.env.example engine/.env    # adjust (see below)
cp web/.env.example web/.env.production

# Sandbox work dirs are bind-mounted into trial containers by the HOST daemon,
# so the engine's data dir must live at the same absolute path on the host and
# in the container (see the volumes: entry in docker-compose.prod.yml).
mkdir -p /opt/sandbox/data
```

`engine/.env` (production values):

```
ENGINE_HTTP_ADDR=:8080
PUBLIC_BASE_URL=https://engine.cyamoon.com
BASE_DOMAIN=sandbox.cyamoon.com       # informational only (preview proxy path)
NODE_NAME=vps-1
MAX_ACTIVE=8
SANDBOX_MEMORY_MB=140
SANDBOX_CPUS=0.25
SANDBOX_PIDS=40
SANDBOX_TTL_MINUTES=30
SWEEP_INTERVAL=30s
# Absolute, and identical on host and container: the daemon resolves the
# per-trial /work bind sources against the host filesystem.
ENGINE_DB_PATH=/opt/sandbox/data/engine.db
ENGINE_DATA_DIR=/opt/sandbox/data
DOCKER_RUNTIME=runsc                  # gVisor for every trial container
SANDBOX_BASE_IMAGE=sandbox-base:latest
# Storefront merchandising sync: pull names/prices/thumbnails/active from the
# cyamoon backend every MERCH_SYNC_INTERVAL. Both values required; the token
# must match the backend's SANDBOX_SYNC_TOKEN. Unchanged catalogs are 304s —
# no Mongo queries, no SQLite writes.
CYAMOON_URL=https://api.cyamoon.id
CYAMOON_SYNC_TOKEN=<same value as backend SANDBOX_SYNC_TOKEN>
MERCH_SYNC_INTERVAL=5m
MERCH_SYNC_TIMEOUT=5s
# Leave empty to auto-detect: inside a container the engine publishes sandbox
# ports on the compose network's gateway (e.g. 172.18.0.1) so the health probe
# and the web preview proxy can reach them. Set it explicitly only if you
# attach the engine to a network whose gateway is not the right address.
SANDBOX_BIND_HOST=
S4_ENDPOINT=http://s4:9000            # MinIO service in the compose stack
S4_BUCKET=sandbox
S4_USE_SSL=false
# S4_ACCESS_KEY / S4_SECRET_KEY: create via MinIO console or mc
```

`web/.env.production`:

```
ENGINE_URL=http://engine:8080         # compose-internal
ENGINE_ADMIN_TOKEN=<DEMO_API_TOKEN from engine/.env>
CYAMOON_MAIN_ORIGIN=https://cyamoon.com
CYAMOON_API_ORIGIN=https://api.cyamoon.id
SSO_CLIENT_SECRET=<same value as backend, if set>
APP_ORIGIN=https://sandbox.cyamoon.com
```

## 4. Bring the stack up

```bash
# --env-file: compose interpolates ${S4_ROOT_USER}/${S4_ROOT_PASSWORD} from
# deploy/.env (it only auto-loads .env from the project dir, not deploy/).
docker compose --env-file deploy/.env -f docker-compose.prod.yml up -d --build
curl -s https://engine.cyamoon.com/healthz
curl -s -o /dev/null -w '%{http_code}\n' https://sandbox.cyamoon.com/
```

Check that the engine sees the shared data dir (not an empty container-only
path):

```bash
docker compose -f docker-compose.prod.yml logs engine | grep 'engine storage'
#   engine storage: db=/opt/sandbox/data/engine.db data=/opt/sandbox/data
```

The engine also logs where sandbox ports are published. Inside a container it
auto-detects the compose network's gateway (loopback inside the engine
container is *not* the host's loopback, so probes and the web preview proxy
would otherwise never reach a sandbox):

```bash
docker compose -f docker-compose.prod.yml logs engine | grep 'published on'
#   sandbox ports published on 172.18.0.1 (container network gateway)
```

> Upgrading an older deployment? The engine data used to live in the
> `sandbox_engine-data` named volume at `/app/data`. Copy it out once before
> switching:
> ```bash
> docker run --rm -v sandbox_engine-data:/from -v /opt/sandbox/data:/to \
>   alpine sh -c 'cp -a /from/. /to/'
> ```

## 5. Backend SSO wiring (on the backend VPS)

Add to the backend's `.env.production` (see
`backend/.env.production.example`) and restart the backend service:

```
TRUSTED_ORIGINS=https://cyamoon.id,https://cyamoon.com,https://sandbox.cyamoon.com
SSO_RETURN_ORIGINS=https://sandbox.cyamoon.com
# optional but recommended: shared secret, mirrored in web/.env.production
# SSO_CLIENT_SECRET=<random 32+ chars>
```

No backend code changes are needed — the `sso/bridge` + `sso/exchange`
handshake already exists. Flow: a visitor who is not signed in anywhere hits
`sandbox.cyamoon.com` → `/login` → `cyamoon.com/api/auth/sso/bridge` →
`cyamoon.com/sign-in?redirect=...` → after sign-in the bridge returns a
one-time code → sandbox web exchanges it server-side → engine account
created/attached → storefront. Already-signed-in cyamoon.com users skip the
login page entirely (Google → YouTube).

### Merchandising sync (backend ↔ engine)

Two directions, both token-authed:

- **backend → Mongo (existing sweep):** the backend pulls engine templates
  (`ENGINE_URL` + `ENGINE_ADMIN_TOKEN`) and upserts `tpl-*` products — see
  `backend/src/lib/template-catalog.ts`.
- **engine → SQLite (new pull loop):** the engine pulls product merchandising
  (name, price, thumbnail, active) from the backend's
  `GET /api/internal/templates` every `MERCH_SYNC_INTERVAL` — see
  `internal/merchsync/`. Configure the shared secret on both sides:

  - backend `.env.production`: `SANDBOX_SYNC_TOKEN=<random 32+ chars>`
  - engine `.env`: `CYAMOON_URL=https://api.cyamoon.id` +
    `CYAMOON_SYNC_TOKEN=<same value>`

  Generate with `openssl rand -hex 32`. The engine never writes Mongo-owned
  truth (it skips unknown slugs and never touches `status`/`source_key`/
  `image`), so a wrong token degrades to an unmodified local catalog, not a
  data loss.

## 6. Register template images

### Publishing to a private GHCR

Template images can live in a **private** GHCR (linked to a private repo).
CI pushes with the repo's own `GITHUB_TOKEN` — no PAT needed for the push
side:

```yaml
# .github/workflows/docker.yml
permissions:
  contents: read
  packages: write
steps:
  - uses: docker/login-action@v3
    with:
      registry: ghcr.io
      username: ${{ github.actor }}
      password: ${{ secrets.GITHUB_TOKEN }}
  - uses: docker/build-push-action@v6
    with:
      push: true
      tags: ghcr.io/${{ github.repository }}/sbx-tpl-acorn-classic-dashboard:v1
```

(Owner must be lowercase; the image name does not have to match the repo
name. Link the package to the repo — Settings → Packages — so it inherits
visibility.)

### Pulling on the VPS

GHCR manual auth still requires a **classic** PAT (fine-grained PATs are not
supported for Packages). Create one with **only `read:packages`** — ideally
via a dedicated machine-user so it is revocable independently — then on the
VPS **host**:

```bash
echo "$GHCR_TOKEN" | docker login ghcr.io -u <github-username> --password-stdin
```

One host login covers everything: the engine container talks to the host
Docker daemon, so trial-container pulls, `docker compose pull`, and any
manual `docker pull` all use the daemon's stored credentials. Keep the token
out of compose files and git entirely.

Run `docker compose pull` (or `docker pull ghcr.io/.../sbx-tpl-<slug>:v1`)
during deploys so images are warm before a trial click needs one — a
cold GHCR pull would otherwise dominate the container-start latency.

### Registering with the engine

Template images are pushed as `muchfahmiarif/sbx-tpl-<slug>:v1` (Docker Hub)
or `ghcr.io/<owner>/<repo>/sbx-tpl-<slug>:v1` (private GHCR; generated by
`images/web-template/admin-template/tools/dockerize.py` from the smoke-test
results). Register each with the engine — the prebuilt path skips the S4
upload/build flow entirely:

```bash
curl -X POST https://engine.cyamoon.com/api/v1/templates \
  -H "Authorization: Bearer $ENGINE_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"slug":"acorn-classic-dashboard","name":"Acorn — Classic Dashboard","image":"ghcr.io/<owner>/<repo>/sbx-tpl-acorn-classic-dashboard:v1"}'
```

The image is pulled on the node automatically at first trial start
(`EnsureImage` pulls registry refs it doesn't have locally). Idempotent per
slug — re-registering with a new tag updates the row.

## 7. Smoke test

1. Open `https://sandbox.cyamoon.com` → sign in via cyamoon.com (or fresh).
2. Pick a template → trial starts → console shows the preview at
   `/preview/<id>/`.
3. `docker ps` on the VPS should show the trial container with
   `runtime: runsc` (check `docker inspect <id> | grep -i runtime`).
4. Export → download link arrives via email (S4 + SMTP configured) or the
   token-gated `/d/<token>` URL.

## 8. Ops notes

- SQLite lives in the `engine-data` volume — back it up (it is small).
- The engine runs as non-root inside its container; the Docker socket mount
  gives it daemon access (that is the trust boundary — the engine is the
  control plane).
- Trial containers: read-only rootfs, cap-drop ALL, no-new-privileges, per
  sandbox bridge network with ICC disabled, loopback-only published port.
  gVisor adds syscall interception on top.
- `docker compose -f docker-compose.prod.yml logs -f engine` for trial
  lifecycle; the sweeper destroys expired trials every `SWEEP_INTERVAL`.
