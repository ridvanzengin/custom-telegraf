# custom-telegraf

A custom Telegraf build for [IoTOps](https://github.com/ridvanzengin/IoTOps)'s
Automation Engine (Milestone 5 / v1.1) — bundles two purpose-built Go
plugins that upstream Telegraf doesn't provide, alongside upstream's own
stock plugin set:

- **`processors/rule`** — evaluates structured rules (AND/OR groups of
  field/tag comparisons) against incoming metrics, with Redis-backed
  deduplication: an event's identifying fields are hashed into a Redis
  key, set with a TTL on first match, and not re-fired again until that
  key expires or the underlying condition clears.
- **`outputs/celery`** — enqueues matched-rule metrics as Celery tasks
  onto a Redis-backed broker/queue.

## Relationship to IoTOps

This repo owns all Go code, its own Dockerfile, and produces a custom
Telegraf image — an entirely separate toolchain/build/release process from
IoTOps's own Python (FastAPI) + TypeScript (React) stack.

**IoTOps only ever consumes the image this repo produces, by tag** — it
never imports this repo's Go code. IoTOps owns:

- the UI for authoring rules,
- the Pydantic config models + TOML generation that produce this
  plugin's `[[processors.rule]]` / `[[outputs.celery]]` configuration,
- the deployment mechanics that run an Automater container from this
  image plus that generated config (mirroring how it already runs stock
  Telegraf containers for its Collector pipeline).

Because IoTOps's generator is what actually produces this plugin's TOML
configuration, **that generated shape is the interface contract** this
repo's plugins must parse correctly — not the other way around. Keep the
two repos' assumptions about config field names/types in sync; when one
side changes the shape, the other needs a matching update.

## Status

The build toolchain works end-to-end: `go.mod` depends on
`github.com/influxdata/telegraf` as a real, pinned module; `cmd/telegraf/`
is upstream's own CLI/agent-runner source, copied in and adapted (see
`cmd/telegraf/version.go`) since Go forbids importing another module's
`internal/` packages from outside that module; both custom plugins
register correctly (`telegraf plugins processors|outputs` lists `rule` and
`celery`); and a real MQTT message has been run through the compiled
binary end-to-end (input → `processors.rule` → `outputs.celery`),
confirmed via container logs. The Dockerfile builds a working image (with
BuildKit cache mounts so incremental builds are ~30s instead of ~5min).

**What's still a stub, not real logic**: `processors/rule` currently
passes every metric through unchanged (no rule evaluation, no Redis dedup
yet), and `outputs/celery` currently just logs how many metrics it would
enqueue (no real Celery task envelope over Redis yet). Both are marked
with `TODO` comments at their real implementation sites
(`plugins/processors/rule/rule.go`, `plugins/outputs/celery/celery.go`).
The exact config field shapes (rules JSON, Redis connection settings, TTL,
task/queue naming) are also not yet finalized — see the "Relationship to
IoTOps" section above for why that shape is a cross-repo contract, not
this repo's to decide alone.

## Workspace layout

Expected to live as a sibling of `IoTOps/` under the same parent directory
(e.g. `~/personal/{IoTOps,custom-telegraf}`), so a single development
session has filesystem access to both repos.

## Adding another custom plugin

See [`docs/adding-a-plugin.md`](docs/adding-a-plugin.md) — covers the
Go `internal/`-package restriction that shapes this repo's whole
structure, the steps to add a new plugin, and how to verify it. A Claude
Code project skill (`.claude/skills/add-plugin/`) captures the same
recipe for future AI-assisted sessions.
