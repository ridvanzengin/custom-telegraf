# Provenance

Most files in this directory (`main.go`, `telegraf.go`, `printer.go`,
`cmd_config.go`, `cmd_plugins.go`, `cmd_secretstore.go`, `pprof.go`,
`telegraf_posix.go`, `cmd_win_service_notwindows.go`, `agent.conf`) are
copied from InfluxData's Telegraf (`cmd/telegraf/`,
https://github.com/influxdata/telegraf), MIT licensed — see `/LICENSE` at
the repo root for the full original notice, preserved as required by that
license.

`version.go` is new: it replaces the handful of
`github.com/influxdata/telegraf/internal` helpers the copied files used
(`FormatFullVersion`, `ProductToken`, `choice.Contains`), since Go forbids
importing another module's `internal/` packages from outside that module.
It also drops the upstream `--plugin-directory` (dynamic `.so` plugin
loading, itself already deprecated upstream in favor of `execd`) rather
than reimplementing it, since it's unrelated to this repo's approach of
compiling plugins directly into the binary.

Windows-specific and test files were intentionally not copied — this
build only targets Linux containers.
