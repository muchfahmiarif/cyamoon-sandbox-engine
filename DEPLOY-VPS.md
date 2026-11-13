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
ENGINE_DB_PATH=./data/engine.db
ENGINE_DATA_DIR=./data
DOCKER_RUNTIME=runsc                  # gVisor for every trial container
SANDBOX_BASE_IMAGE=sandbox-base:latest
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
docker compose -f docker-compose.prod.yml up -d --build
curl -s https://engine.cyamoon.com/healthz
curl -s -o /dev/null -w '%{http_code}\n' https://sandbox.cyamoon.com/
```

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

## 6. Register template images

Template images are pushed to Docker Hub as
`muchfahmiarif/sbx-tpl-<slug>:v1` (generated by
`images/web-template/admin-template/tools/dockerize.py` from the smoke-test
results). Register each with the engine — the prebuilt path skips the S4
upload/build flow entirely:

```bash
curl -X POST https://engine.cyamoon.com/api/v1/templates \
  -H "Authorization: Bearer $ENGINE_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"slug":"acorn-classic-dashboard","name":"Acorn — Classic Dashboard","image":"muchfahmiarif/sbx-tpl-acorn-classic-dashboard:v1"}'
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
