# Adding a new custom plugin

This repo builds a custom Telegraf binary with our own Go plugins compiled
in, alongside upstream Telegraf's full stock plugin set. This doc captures
the mechanics, found through real trial-and-error setting up the first two
plugins (`processors/rule`, `outputs/celery`) — read it before assuming
you can just `go get` Telegraf and write a plugin the "normal" way.

## The one thing that shapes everything else here

**Go forbids importing another module's `internal/` packages from outside
that module.** This is a compiler-enforced rule, not a convention —
verified directly: a separate module importing `telegraf/internal` fails
with `use of internal package ... not allowed`.

Telegraf's own `cmd/telegraf/main.go` (the CLI/agent-runner entrypoint)
imports a few things from `telegraf/internal` (a version-string formatter,
a User-Agent formatter, a plain membership-check helper, and a now-
deprecated dynamic `.so`-plugin-loading feature we don't need). That means
**you cannot simply `go get github.com/influxdata/telegraf` and write your
own thin `main.go`** that imports Telegraf's real entrypoint logic —
that logic isn't importable from a separate module at all.

**The fix already in place**: `cmd/telegraf/` in this repo is upstream's
own entrypoint source, copied in directly and adapted — see
`cmd/telegraf/NOTICE.md` for exactly which files, and
`cmd/telegraf/version.go` for the small local replacements (~30 lines
total) for the handful of `internal.*` call sites. This is a one-time cost
already paid; you don't need to redo it to add a new plugin.

## Steps to add a new plugin

1. Create `plugins/processors/<name>/` or `plugins/outputs/<name>/`,
   mirroring `plugins/processors/rule/` or `plugins/outputs/celery/`
   exactly:
   - `<name>.go` — package doc comment, a struct implementing the real
     interface (`telegraf.Processor` = `SampleConfig() string` +
     `Apply(in ...telegraf.Metric) []telegraf.Metric`; `telegraf.Output` =
     `SampleConfig() string` + `Connect() error` + `Close() error` +
     `Write(metrics []telegraf.Metric) error` — both defined in this
     repo's `github.com/influxdata/telegraf` dependency, `processor.go`/
     `output.go`), an `init()` registering it via `processors.Add("name",
     ...)` / `outputs.Add("name", ...)`.
   - `sample.conf` — the `[[processors.name]]` / `[[outputs.name]]` TOML
     block Telegraf embeds and shows via `telegraf config`.
2. Add a blank import in `cmd/telegraf/main.go`, alongside the existing
   two: `_ "github.com/ridvanzengin/custom-telegraf/plugins/.../name"`.
   **This is the only place a new plugin needs wiring in** — nothing else
   in `cmd/telegraf/` needs to change.
3. Rebuild and verify:
   ```
   go build ./cmd/telegraf
   ./telegraf plugins processors | grep name   # or `outputs`
   ./telegraf config --section-filter processors --processor-filter name
   ```
4. For an actual functional check (not just "it registers"), run a real
   config against the local Mosquitto broker and confirm your plugin
   actually processes a message — see the git history for the exact
   MQTT-input → your-plugin → `outputs.exec`/`tee` pattern used to verify
   the first two plugins this way, if you want to reuse that recipe.
5. Rebuild the Docker image: `docker build -t custom-telegraf:test .`
   First build after a `go.mod`/`go.sum` change will be slow (Telegraf's
   full dependency tree, one-time cost, cached after). A build that only
   touches plugin source should take **~30 seconds**, not ~5 minutes —
   if you see the slow path every time, check the Dockerfile's two
   `--mount=type=cache` lines haven't been removed; those are what make
   repeat builds fast (BuildKit persists Go's module/build cache across
   separate `docker build` invocations, which Go's own cache doesn't do by
   default).

## The config shape is a cross-repo contract, not yours alone to decide

Whatever TOML fields your plugin's struct exposes (via `toml:"..."` tags)
must match exactly what `github.com/ridvanzengin/IoTOps`'s Pydantic config
models + TOML generator produce — that repo owns the UI for authoring
config and the generation step, this repo only parses what it's given. If
you're designing a new plugin's config shape, that's a two-repo
conversation, not something to finalize unilaterally here.

## Version pinning

`go.mod`'s `github.com/influxdata/telegraf` version and the `go` directive
are coupled — Telegraf v1.39.1 requires Go ≥ 1.26.0 (Go's toolchain
management downloads the matching version automatically, but if you bump
the Telegraf dependency, expect the Go version requirement to move too,
and expect to re-check whether any *new* `internal.*` usage crept into the
copied `cmd/telegraf/` files in the newer release — re-run the diff
against upstream's `cmd/telegraf/` for your target version before
assuming nothing changed).
