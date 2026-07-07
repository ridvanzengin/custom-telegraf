// Package celery implements a Telegraf output plugin. Its intended
// purpose (not yet implemented — see the Celery type below) is enqueueing
// matched-rule metrics as Celery tasks onto a Redis-backed broker/queue,
// so a Celery worker (in the consuming application) can execute an action
// in response.
//
// Registered in Telegraf configuration as [[outputs.celery]].
//
// Consumed by github.com/ridvanzengin/IoTOps, which owns the Pydantic
// config models + TOML generation that produce this plugin's
// configuration — that generated shape is the interface contract this
// plugin must parse correctly, not the other way around.
package celery

import (
	_ "embed"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/outputs"
)

//go:embed sample.conf
var sampleConfig string

// Celery is currently a logging-only stub — real Celery task-envelope
// publishing over Redis is a separate, not-yet-scoped follow-up (see repo
// README). This much proves the custom-build toolchain (module setup,
// cmd/telegraf entrypoint, plugin registration, config loading, Docker
// packaging) end to end.
type Celery struct {
	Log telegraf.Logger `toml:"-"`
}

func (*Celery) SampleConfig() string {
	return sampleConfig
}

func (*Celery) Connect() error {
	return nil
}

func (*Celery) Close() error {
	return nil
}

// TODO: real Celery task enqueueing over Redis. For now, just logs how
// many metrics would have been sent.
func (c *Celery) Write(metrics []telegraf.Metric) error {
	c.Log.Infof("celery output stub: would enqueue %d metric(s)", len(metrics))
	return nil
}

func init() {
	outputs.Add("celery", func() telegraf.Output {
		return &Celery{}
	})
}
