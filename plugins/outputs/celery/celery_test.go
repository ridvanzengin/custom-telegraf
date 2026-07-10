package celery

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

var fixedTime = time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)

func TestInit_RequiresTaskName(t *testing.T) {
	c := &Celery{}

	if err := c.Init(); err == nil {
		t.Error("expected Init() to reject a missing task_name, got nil error")
	}
}

func TestInit_DefaultsTargetQueue(t *testing.T) {
	c := &Celery{TaskName: "automater.tasks.log_rule_match"}

	if err := c.Init(); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	if c.TargetQueue != "celery" {
		t.Errorf("expected default target_queue %q, got %q", "celery", c.TargetQueue)
	}
}

func TestBuildEnvelope_BodyDecodesToArgsKwargsEmbed(t *testing.T) {
	c := &Celery{TaskName: "automater.tasks.log_rule_match", TargetQueue: "celery"}
	m := metric.New(
		"hive_metrics",
		map[string]string{"matched_rule": "swarm-alert", "flag": "match"},
		map[string]interface{}{"temperature": 40.0},
		fixedTime,
	)

	raw, err := c.buildEnvelope(m)
	if err != nil {
		t.Fatalf("buildEnvelope failed: %v", err)
	}

	var envelope celeryEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("envelope is not valid JSON: %v", err)
	}
	if envelope.Headers.Task != "automater.tasks.log_rule_match" {
		t.Errorf("expected task name %q, got %q", "automater.tasks.log_rule_match", envelope.Headers.Task)
	}
	if envelope.ContentEncoding != "utf-8" || envelope.ContentType != "application/json" {
		t.Errorf("unexpected content-encoding/type: %+v", envelope)
	}

	bodyJSON, err := base64.StdEncoding.DecodeString(envelope.Body)
	if err != nil {
		t.Fatalf("body is not valid base64: %v", err)
	}
	// Celery protocol v2 body is [args, kwargs, embed].
	var body []json.RawMessage
	if err := json.Unmarshal(bodyJSON, &body); err != nil {
		t.Fatalf("decoded body is not a valid JSON array: %v", err)
	}
	if len(body) != 3 {
		t.Fatalf("expected body to have 3 elements (args, kwargs, embed), got %d", len(body))
	}

	var kwargs map[string]any
	if err := json.Unmarshal(body[1], &kwargs); err != nil {
		t.Fatalf("kwargs is not a valid JSON object: %v", err)
	}
	if kwargs["measurement"] != "hive_metrics" {
		t.Errorf("expected measurement %q, got %v", "hive_metrics", kwargs["measurement"])
	}
	tags, ok := kwargs["tags"].(map[string]any)
	if !ok || tags["matched_rule"] != "swarm-alert" {
		t.Errorf("expected tags to include matched_rule=swarm-alert, got %v", kwargs["tags"])
	}
	fields, ok := kwargs["fields"].(map[string]any)
	if !ok || fields["temperature"] != 40.0 {
		t.Errorf("expected fields to include temperature=40.0, got %v", kwargs["fields"])
	}
}

func TestBuildEnvelope_UniqueTaskIDPerCall(t *testing.T) {
	c := &Celery{TaskName: "automater.tasks.log_rule_match", TargetQueue: "celery"}
	m := metric.New("hive_metrics", nil, map[string]interface{}{"temperature": 40.0}, fixedTime)

	raw1, _ := c.buildEnvelope(m)
	raw2, _ := c.buildEnvelope(m)

	var env1, env2 celeryEnvelope
	json.Unmarshal(raw1, &env1)
	json.Unmarshal(raw2, &env2)

	if env1.Headers.ID == env2.Headers.ID {
		t.Error("expected each envelope to get its own unique task ID")
	}
}

func TestWrite_LPushesOneEnvelopePerMetricOntoTargetQueue(t *testing.T) {
	mr := miniredis.RunT(t)
	c := &Celery{
		RedisHost:   mr.Host(),
		RedisPort:   mustAtoi(t, mr.Port()),
		TaskName:    "automater.tasks.log_rule_match",
		TargetQueue: "celery",
		Log:         testutil.Logger{Name: "outputs.celery"},
	}
	if err := c.Init(); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	if err := c.Connect(); err != nil {
		t.Fatalf("Connect() failed: %v", err)
	}
	defer c.Close()

	m1 := metric.New("hive_metrics", nil, map[string]interface{}{"temperature": 40.0}, fixedTime)
	m2 := metric.New("hive_metrics", nil, map[string]interface{}{"temperature": 41.0}, fixedTime)

	if err := c.Write([]telegraf.Metric{m1, m2}); err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	items, err := mr.List("celery")
	if err != nil {
		t.Fatalf("reading queue %q: %v", "celery", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items LPUSHed onto %q, got %d", "celery", len(items))
	}
	var envelope celeryEnvelope
	if err := json.Unmarshal([]byte(items[0]), &envelope); err != nil {
		t.Errorf("queued item is not a valid envelope: %v", err)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			t.Fatalf("not a port number: %q", s)
		}
		n = n*10 + int(ch-'0')
	}
	return n
}
