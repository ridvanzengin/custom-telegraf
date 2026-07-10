// Package celery implements a Telegraf output plugin that enqueues
// matched-rule metrics as Celery tasks onto a Redis-backed broker/queue, so
// a Celery worker (in the consuming application) can execute an action in
// response.
//
// Registered in Telegraf configuration as [[outputs.celery]].
//
// Consumed by github.com/ridvanzengin/IoTOps, which owns the Pydantic
// config models + TOML generation that produce this plugin's
// configuration — that generated shape is the interface contract this
// plugin must parse correctly, not the other way around. See
// iotops-workspace/ROADMAP.md for the finalized config shape.
//
// The enqueued message follows Celery's own protocol v2 wire format for
// its Redis broker transport (kombu's redis transport: a JSON envelope of
// body/headers/properties, LPUSHed onto a Redis list keyed by the target
// queue name) closely enough that an unmodified Python `celery` worker can
// consume it directly — no compatibility shim on the consuming side. This
// has been built from the documented protocol, not yet exercised against a
// live celery worker; that end-to-end check is still open (see
// iotops-workspace/ROADMAP.md Phase D).
package celery

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	_ "embed"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/outputs"
)

//go:embed sample.conf
var sampleConfig string

type Celery struct {
	RedisHost     string `toml:"redis_host"`
	RedisPort     int    `toml:"redis_port"`
	RedisPassword string `toml:"redis_password"`
	RedisDB       int    `toml:"redis_db"`
	TargetQueue   string `toml:"target_queue"`
	TaskName      string `toml:"task_name"`

	Log telegraf.Logger `toml:"-"`

	client *redis.Client
}

func (*Celery) SampleConfig() string {
	return sampleConfig
}

func (c *Celery) Init() error {
	if c.TaskName == "" {
		return errors.New("task_name is required")
	}
	if c.TargetQueue == "" {
		c.TargetQueue = "celery"
	}
	return nil
}

func (c *Celery) Connect() error {
	host := c.RedisHost
	if host == "" {
		host = "localhost"
	}
	port := c.RedisPort
	if port == 0 {
		port = 6379
	}
	c.client = redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", host, port),
		Password: c.RedisPassword,
		DB:       c.RedisDB,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.client.Ping(ctx).Err()
}

func (c *Celery) Close() error {
	return c.client.Close()
}

func (c *Celery) Write(metrics []telegraf.Metric) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, m := range metrics {
		msg, err := c.buildEnvelope(m)
		if err != nil {
			return fmt.Errorf("building celery task envelope: %w", err)
		}
		if err := c.client.LPush(ctx, c.TargetQueue, msg).Err(); err != nil {
			return fmt.Errorf("enqueueing celery task onto %q: %w", c.TargetQueue, err)
		}
	}
	return nil
}

// celeryEnvelope mirrors kombu's redis-transport wire message: an AMQP-
// shaped frame (body/headers/properties) even though there's no AMQP
// broker involved, because that's what Celery's Redis transport actually
// pushes and what its worker actually parses.
type celeryEnvelope struct {
	Body            string           `json:"body"`
	ContentEncoding string           `json:"content-encoding"`
	ContentType     string           `json:"content-type"`
	Headers         celeryHeaders    `json:"headers"`
	Properties      celeryProperties `json:"properties"`
}

type celeryHeaders struct {
	Lang       string  `json:"lang"`
	Task       string  `json:"task"`
	ID         string  `json:"id"`
	Shadow     *string `json:"shadow"`
	Eta        *string `json:"eta"`
	Expires    *string `json:"expires"`
	Group      *string `json:"group"`
	GroupIndex *int    `json:"group_index"`
	Retries    int     `json:"retries"`
	Timelimit  [2]*int `json:"timelimit"`
	RootID     string  `json:"root_id"`
	ParentID   *string `json:"parent_id"`
	Argsrepr   string  `json:"argsrepr"`
	Kwargsrepr string  `json:"kwargsrepr"`
	Origin     string  `json:"origin"`
}

type celeryProperties struct {
	CorrelationID string             `json:"correlation_id"`
	ReplyTo       string             `json:"reply_to"`
	DeliveryMode  int                `json:"delivery_mode"`
	DeliveryInfo  celeryDeliveryInfo `json:"delivery_info"`
	Priority      int                `json:"priority"`
	BodyEncoding  string             `json:"body_encoding"`
	DeliveryTag   string             `json:"delivery_tag"`
}

type celeryDeliveryInfo struct {
	Exchange   string `json:"exchange"`
	RoutingKey string `json:"routing_key"`
}

// buildEnvelope turns a matched-rule metric into a Celery protocol v2 task
// message. The task's sole kwarg is the metric itself (measurement name,
// tags — including the matched_rule tag the rule processor stamped on it —
// fields, and timestamp), which is all the v1.1 structured-logging action
// needs.
func (c *Celery) buildEnvelope(m telegraf.Metric) ([]byte, error) {
	taskID := uuid.NewString()

	kwargs := map[string]any{
		"measurement": m.Name(),
		"tags":        m.Tags(),
		"fields":      m.Fields(),
		"timestamp":   m.Time().UTC().Format(time.RFC3339Nano),
	}
	body, err := json.Marshal([]any{
		[]any{}, // args
		kwargs,
		map[string]any{"callbacks": nil, "errbacks": nil, "chain": nil, "chord": nil},
	})
	if err != nil {
		return nil, err
	}

	envelope := celeryEnvelope{
		Body:            base64.StdEncoding.EncodeToString(body),
		ContentEncoding: "utf-8",
		ContentType:     "application/json",
		Headers: celeryHeaders{
			Lang:       "py",
			Task:       c.TaskName,
			ID:         taskID,
			Retries:    0,
			RootID:     taskID,
			Argsrepr:   "()",
			Kwargsrepr: fmt.Sprintf("%v", kwargs),
			Origin:     "custom-telegraf",
		},
		Properties: celeryProperties{
			CorrelationID: taskID,
			ReplyTo:       uuid.NewString(),
			DeliveryMode:  2,
			DeliveryInfo:  celeryDeliveryInfo{Exchange: "", RoutingKey: c.TargetQueue},
			Priority:      0,
			BodyEncoding:  "base64",
			DeliveryTag:   uuid.NewString(),
		},
	}
	return json.Marshal(envelope)
}

func init() {
	outputs.Add("celery", func() telegraf.Output {
		return &Celery{}
	})
}
