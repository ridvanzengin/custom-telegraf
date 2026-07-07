// Package rule implements a Telegraf processor plugin. Its intended
// purpose (not yet implemented — see the Rule type below) is evaluating
// structured rules (AND/OR groups of field/tag comparisons) against
// incoming metrics, deduplicating repeat matches via Redis: an event's
// identifying fields are hashed into a Redis key, set with a TTL on first
// match, and not re-fired again until that key expires or the underlying
// condition clears.
//
// Registered in Telegraf configuration as [[processors.rule]].
//
// Consumed by github.com/ridvanzengin/IoTOps, which owns the Pydantic
// config models + TOML generation that produce this plugin's
// configuration — that generated shape is the interface contract this
// plugin must parse correctly, not the other way around.
package rule

import (
	_ "embed"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/processors"
)

//go:embed sample.conf
var sampleConfig string

// Rule is currently a passthrough stub — real rule matching + Redis dedup
// is a separate, not-yet-scoped follow-up (see repo README). This much
// proves the custom-build toolchain (module setup, cmd/telegraf entrypoint,
// plugin registration, config loading, Docker packaging) end to end.
type Rule struct {
	Log telegraf.Logger `toml:"-"`
}

func (*Rule) SampleConfig() string {
	return sampleConfig
}

// TODO: real rule evaluation + Redis-backed dedup. For now, passes every
// metric through unchanged.
func (*Rule) Apply(in ...telegraf.Metric) []telegraf.Metric {
	return in
}

func init() {
	processors.Add("rule", func() telegraf.Processor {
		return &Rule{}
	})
}
