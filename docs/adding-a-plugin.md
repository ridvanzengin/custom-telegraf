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

### `processors.rule` / `outputs.celery`, finalized

The two existing custom plugins' config shape is settled (see
`iotops-workspace/ROADMAP.md` for the full decision history):

```toml
[[processors.rule]]
  redis_host = "redis"
  redis_port = 6379
  redis_password = ""
  redis_db = 0

  [[processors.rule.rules]]
    id = "b3f3f8b2-8f2a-4b1a-9b3a-2f6b3c4d5e6f"             # this Rule's own UUID; required
    automater_id = "a1b2c3d4-1111-2222-3333-444455556666"  # the Automater this rule is deployed under; required
    project_id = "f6e5d4c3-9999-8888-7777-666655554444"    # the Project that Automater belongs to; required
    name = "swarm-alert"
    description = "..."
    category = "hive-health"        # free text, UI grouping/filtering only
    event_type = "threshold_breach" # free text
    severity = "high"               # low | medium | high | critical
    message = "Hive {device_id} swarm risk: temperature {temperature}"
    enabled = true
    priority = 0
    table = "hive_metrics"    # measurement/hypertable this rule evaluates against
    ttl = "5m"                # Go duration string, time.ParseDuration; defaults to 5m
    identifiers = ["device_id"]  # tag/field names hashed into the firing-state key, in order;
                                  # names (not values) also stamped as the identifier_keys tag

    [[processors.rule.rules.conditions]]
      column = "temperature"   # column/field name on `table`
      operator = ">"           # > >= < <= == !=
      value = 36.0
      join = "AND"              # joins this condition to the *previous* one; ignored on the first condition

    [[processors.rule.rules.conditions]]
      column = "humidity"
      operator = "<"
      value = 40.0
      join = "OR"                # conditions fold left-to-right, no precedence/parentheses:
                                  # this rule means (temperature > 36.0) OR (humidity < 40.0)

[[outputs.celery]]
  redis_host = "redis"
  redis_port = 6379
  redis_password = ""
  redis_db = 0
  target_queue = "celery"
  task_name = "automater.tasks.log_rule_match"
```

Notes for anyone touching either plugin:
- `table` lives once per rule, not per condition — every condition in a
  rule always evaluates against the same measurement (no cross-table
  correlation, deferred; see roadmap). The rule processor skips a rule
  entirely for any metric whose `telegraf.Metric.Name()` doesn't match.
- On a match or clear, the rule processor stamps `matched_rule` (Name),
  `matched_rule_id` (ID), `automater_id`, `project_id`, `flag` (`"match"`
  or `"clear"`), `rule_category`, `rule_severity`, `rule_event_type`,
  `identifier_keys` tags and a `rule_message` field (its `{field}`
  placeholders already interpolated against the metric) onto it — these
  are fixed keys, not configurable. `matched_rule_id`/`automater_id`/
  `project_id` are what IoTOps's Celery worker uses to attribute a
  persisted Event back to a project without a reverse DB lookup
  (`matched_rule`/Name alone isn't enough — Name isn't required unique).
  `identifier_keys` is `rc.Identifiers`' *names*, comma-joined (values
  are already present under their own tag/field keys) — lets IoTOps tell
  which of a matched metric's flat tags are the rule's dedup identifiers
  vs. incidental tags like `host`, needed to group raw match/clear events
  into occurrences (see `iotops-workspace/ROADMAP.md`'s "Events sidebar
  polish" note). Omitted entirely when a rule has no configured
  identifiers, same as the other optional tags. The celery output plugin
  doesn't need to know about any of this; it just forwards the metric's
  full tag/field set as the Celery task's kwargs.
- Redis tracks each occurrence's firing state under
  `automater:firing:{rule_name}:{rule_id}:{identifiers_hash}`: the first matching
  metric sets it and emits `flag="match"`; further matches refresh its TTL
  (a heartbeat, not a reset) without re-emitting; the first metric that
  stops matching deletes it and emits `flag="clear"`. A metric that was
  never firing and still doesn't match produces nothing (no rule is
  "returned" for it) — a fresh deploy doesn't spam clear events for every
  currently-non-matching device, since `DEL` on a key that was never set
  reports zero keys removed. See `iotops-workspace/ROADMAP.md`'s
  match/clear design note for the full reasoning.
- The two plugins share one Redis instance in practice (firing state +
  Celery broker) but each gets its own `redis_db` — that's why both
  configs repeat the same four `redis_*` fields independently rather than
  sharing a single Redis config block.

## Version pinning

`go.mod`'s `github.com/influxdata/telegraf` version and the `go` directive
are coupled — Telegraf v1.39.1 requires Go ≥ 1.26.0 (Go's toolchain
management downloads the matching version automatically, but if you bump
the Telegraf dependency, expect the Go version requirement to move too,
and expect to re-check whether any *new* `internal.*` usage crept into the
copied `cmd/telegraf/` files in the newer release — re-run the diff
against upstream's `cmd/telegraf/` for your target version before
assuming nothing changed).
