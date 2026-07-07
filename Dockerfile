# syntax=docker/dockerfile:1
# Builds a custom Telegraf binary bundling upstream Telegraf's stock
# plugins plus this repo's two custom plugins (processors/rule,
# outputs/celery). Consumed by github.com/ridvanzengin/IoTOps as a
# pre-built image, referenced by tag — that repo never imports this one's
# Go code directly.
#
# cmd/telegraf/ is upstream Telegraf's own CLI/agent-runner source, copied
# in and adapted (see cmd/telegraf/version.go) since Go forbids importing
# another module's internal/ packages from outside that module — this
# repo can't just depend on cmd/telegraf as a library. main.go blank-
# imports our two plugin packages alongside upstream's own plugin set, so
# a plain `go build ./cmd/telegraf` produces a full-featured Telegraf with
# both custom plugins compiled in.

FROM golang:1.26-alpine AS build
RUN apk add --no-cache build-base
WORKDIR /build

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod \
    go mod download

COPY . .
# Cache mounts (not baked into the image) persist Go's module and build
# caches across separate `docker build` invocations — without these,
# every build recompiles Telegraf's entire dependency tree from scratch
# (~3 minutes), even if only our own plugin code changed.
RUN --mount=type=cache,target=/root/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -o /out/telegraf ./cmd/telegraf

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/telegraf /usr/bin/telegraf
COPY --from=build /build/cmd/telegraf/agent.conf /etc/telegraf/telegraf.conf.default

ENTRYPOINT ["/usr/bin/telegraf"]
