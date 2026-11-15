# The engine talks to the HOST Docker daemon through the mounted socket, so
# sandbox containers (under gVisor) always run on the host daemon regardless.
# The container itself only needs the static binary + CA certs for S3/SMTP.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/engine ./cmd/engine

FROM alpine:3.21
# Runs as root on purpose. Two reasons, both structural:
#   - /var/run/docker.sock is root:docker 0660; a non-root user cannot talk to
#     the daemon without an extra group_add of the host's docker gid.
#   - the engine chowns each sandbox work dir to uid 33 (www-data) and deletes
#     container-written trees on teardown, both of which need CAP_CHOWN /
#     unconstrained unlink.
# This is not a privilege boundary: whoever can reach docker.sock already has
# root on the host. The sandbox containers it spawns are the ones that are
# locked down (non-root, cap-drop ALL, read-only rootfs, gVisor).
#
# WORKDIR matters: a relative ENGINE_DATA_DIR resolves against it, and the data
# dir must be a path the HOST daemon can resolve too (sandbox /work dirs are
# bind-mounted from it) — see docker-compose.prod.yml.
WORKDIR /app
RUN mkdir -p /app/data
COPY --from=build /out/engine /usr/local/bin/engine
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/engine"]
