---
name: add-plugin
description: Add a new custom Telegraf processor or output plugin to this repo (custom-telegraf), and verify it builds/registers/runs correctly. Use this whenever asked to add/create a new Telegraf plugin, processor, or output in this repo.
---

Read `docs/adding-a-plugin.md` in full before starting — it has the
complete walkthrough and the one critical fact that shapes everything
else here: **Go forbids importing another module's `internal/` packages
from outside that module**, which is why `cmd/telegraf/` in this repo is
upstream Telegraf's own entrypoint source copied in and adapted (see
`cmd/telegraf/NOTICE.md`), not a thin wrapper depending on Telegraf as a
library the "normal" way. Do not attempt to write a fresh `main.go` that
imports `github.com/influxdata/telegraf/cmd/telegraf` or anything under
`telegraf/internal` — it will not compile, confirmed by direct testing.

## Quick recipe

1. `mkdir -p plugins/{processors,outputs}/<name>` — mirror the shape of
   the existing `plugins/processors/rule/` or `plugins/outputs/celery/`
   exactly (a `<name>.go` implementing the real `telegraf.Processor` or
   `telegraf.Output` interface + `init()` registration, plus a
   `sample.conf`).
2. Add one blank import to `cmd/telegraf/main.go`, next to the existing
   two custom-plugin imports. Nothing else in `cmd/telegraf/` changes.
3. Verify: `go build ./cmd/telegraf`, then
   `./telegraf plugins processors` (or `outputs`) should list your
   plugin's name, and `./telegraf config --section-filter processors
   --processor-filter <name>` should print its sample config.
4. For a real functional check, run the built binary against a config
   with an MQTT input pointed at the local Mosquitto broker (`docker ps`
   for the running `iotops-mosquitto-1` container, or start one), publish
   a test message, and confirm your plugin's logic actually ran (not just
   that it registered).
5. `docker build -t custom-telegraf:test .` — first build after a
   `go.mod`/`go.sum` change is slow (one-time dependency-tree cost); a
   plugin-only change should rebuild in ~30s. If it's slow every time,
   the Dockerfile's `--mount=type=cache` lines are missing or broken —
   don't remove them.

## Before designing a new plugin's config fields

The TOML config shape your plugin's struct exposes is a contract with the
sibling `github.com/ridvanzengin/IoTOps` repo — that repo's Pydantic
models + generator produce the config this repo's plugins parse. Don't
finalize a new plugin's field names/types without checking IoTOps's side
first (or flagging to the user that it's a cross-repo decision).
