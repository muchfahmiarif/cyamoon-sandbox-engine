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
RUN adduser -D -u 10001 engine
COPY --from=build /out/engine /usr/local/bin/engine
USER engine
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/engine"]
