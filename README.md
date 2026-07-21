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

Both plugins have real, production logic, not stubs. The build toolchain
works end-to-end: `go.mod` depends on `github.com/influxdata/telegraf` as
a real, pinned module; `cmd/telegraf/` is upstream's own CLI/agent-runner
source, copied in and adapted (see `cmd/telegraf/version.go`) since Go
forbids importing another module's `internal/` packages from outside that
module; both custom plugins register correctly (`telegraf plugins
processors|outputs` lists `rule` and `celery`). The Dockerfile builds a
working image (with BuildKit cache mounts so incremental builds are ~30s
instead of ~5min).

**`processors/rule`**: evaluates every enabled rule on a matching table
independently (not first-match-wins), with per-condition `AND`/`OR`
chains folded strictly left-to-right (`a==1 AND b>3 OR c<5` is
expressible), condition lookups checking both tags and fields. Firing
state — whether a rule is newly matching, still matching (a suppressed
repeat), or has just cleared — is tracked in Redis (`SETNX`-with-TTL /
`DEL`), scoped by Rule `id` and a SHA-256 hash of its configured
`identifiers`. On a match or clear it stamps `matched_rule`/
`matched_rule_id`/`rule_category`/`rule_severity`/`rule_event_type`/
`identifier_keys` tags and an interpolated `rule_message` field onto the
metric.

**`outputs/celery`**: enqueues a real Celery protocol v2 task envelope,
`LPUSH`ed onto Redis, consumed by an unmodified Python `celery` worker
with no compatibility shim.

Verified end-to-end against real Mosquitto + Redis + a real Python
`celery` worker, not just unit-level — see IoTOps's
[`CHANGELOG.md`](https://github.com/ridvanzengin/IoTOps/blob/main/CHANGELOG.md)
for dated history. Both plugins have unit and Redis-backed integration
test coverage
(`plugins/processors/rule/rule_test.go` +
`plugins/processors/rule/rule_redis_test.go`,
`plugins/outputs/celery/celery_test.go`).

The config field shapes (rules JSON, Redis connection settings, TTL,
task/queue naming) are finalized and live — see the "Relationship to
IoTOps" section above for why that shape is a cross-repo contract, not
this repo's to decide alone.

## Prerequisites

- Go 1.26+ (see `go.mod`)
- Docker, for building the image (BuildKit cache mounts keep incremental
  builds to ~30s instead of ~5min)

## Testing

```bash
go test ./...
```

Redis-backed tests (`plugins/processors/rule/rule_redis_test.go`) run
against an in-process fake (`miniredis`) — no real Redis instance needed.

## Workspace layout

Lives as a subdirectory of the `iotops-workspace` coordination repo,
alongside `IoTOps/` as a sibling subdirectory (`iotops-workspace/{IoTOps,
custom-telegraf}`) — each independently git-tracked with its own remote —
so a single development session has filesystem access to both.

## Adding another custom plugin

See [`docs/adding-a-plugin.md`](docs/adding-a-plugin.md) — covers the
Go `internal/`-package restriction that shapes this repo's whole
structure, the steps to add a new plugin, and how to verify it. A Claude
Code project skill (`.claude/skills/add-plugin/`) captures the same
recipe for future AI-assisted sessions.

## Contributing

Issues and pull requests are welcome. Since the config shapes these
plugins parse are a cross-repo contract with
[IoTOps](https://github.com/ridvanzengin/IoTOps) (see "Relationship to
IoTOps" above), please open an issue first for any change to a plugin's
config fields so the two repos can stay in lockstep.

## License

MIT — see [LICENSE](LICENSE). `cmd/telegraf/` is copied and adapted from
upstream [Telegraf](https://github.com/influxdata/telegraf), also
MIT-licensed; its original copyright notice is preserved in that
`LICENSE` file.
