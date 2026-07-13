// Package rule implements a Telegraf processor plugin that evaluates
// structured rules (AND/OR groups of field comparisons) against incoming
// metrics. An event's identifying fields are hashed into a Redis key that
// tracks whether the rule is currently "firing" for that occurrence: the
// first metric that matches sets the key and emits a match event; further
// matching metrics refresh the key's TTL (a heartbeat, not a reset) without
// emitting again; the first subsequent metric that stops matching deletes
// the key and emits a clear event. See ROADMAP.md's match/clear design note.
//
// Registered in Telegraf configuration as [[processors.rule]].
//
// Consumed by github.com/ridvanzengin/IoTOps, which owns the Pydantic
// config models + TOML generation that produce this plugin's
// configuration — that generated shape is the interface contract this
// plugin must parse correctly, not the other way around. See
// iotops-workspace/ROADMAP.md for the finalized config shape and dedup
// key construction this implementation follows.
package rule

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/processors"
)

//go:embed sample.conf
var sampleConfig string

// Fixed tag/field keys a matched metric is stamped with — deliberately not
// per-Automater configurable "Output Field"s (see ROADMAP.md's "already
// decided" list). matchedRuleTag is the original fixed key; the rest carry
// the rest of the Rule's metadata through to whatever consumes the matched
// metric (the celery output plugin, in v1.1).
const (
	matchedRuleTag    = "matched_rule"
	matchedRuleIDTag  = "matched_rule_id"
	automaterIDTag    = "automater_id"
	projectIDTag      = "project_id"
	ruleCategoryTag   = "rule_category"
	ruleSeverityTag   = "rule_severity"
	ruleEventTypeTag  = "rule_event_type"
	identifierKeysTag = "identifier_keys"
	resolveModeTag    = "resolve_mode"
	ruleMessageField  = "rule_message"

	// flagTag carries which side of the match/clear transition this event
	// is. flagValueMatch: the rule just started firing for this occurrence.
	// flagValueClear: it just stopped.
	flagTag        = "flag"
	flagValueMatch = "match"
	flagValueClear = "clear"

	// resolveModeAuto (default): a clear event auto-fires the moment a
	// condition stops matching, same as every rule behaved before this
	// field existed. resolveModeManual: evaluate() never auto-clears --
	// the firing key is held (refreshed only by repeat-match heartbeats)
	// until IoTOps's backend deletes it via a manual resolve action. See
	// iotops-workspace/ROADMAP.md's "Event resolution mode" note.
	resolveModeAuto   = "auto"
	resolveModeManual = "manual"
)

// messagePlaceholder matches {name} placeholders in a Rule's Message
// template, substituted with the named tag/field's value off the matched
// metric (same tag-then-field lookup as dedup identifiers use).
var messagePlaceholder = regexp.MustCompile(`\{([a-zA-Z0-9_]+)\}`)

// defaultTTL applies when a rule doesn't set one, so an empty ttl means
// "5 minutes", not "suppress this rule's alerts forever".
const defaultTTL = 5 * time.Minute

// Condition is a single field comparison. Value's concrete type comes from
// however the TOML/JSON source represented it (float64, int64, string,
// bool); evaluateCondition coerces as needed per operator.
//
// Join is how this condition combines with the *running result of every
// condition before it* in the list -- AND or OR, evaluated strictly
// left-to-right (no operator precedence, no parentheses: "a AND b OR c" is
// always (a AND b) OR c, never a AND (b OR c)). This makes mixed chains
// like "a==1 AND b>3 OR c<5" expressible, which a single per-Rule AND/OR
// (the original flat design, see ROADMAP.md) couldn't. Join is ignored for
// Conditions[0] -- there's no prior result for the first condition to
// combine with.
type Condition struct {
	Column   string `toml:"column"`
	Operator string `toml:"operator"`
	Value    any    `toml:"value"`
	Join     string `toml:"join"`
}

// RuleConfig is one rule: the measurement/table it applies to, an AND/OR
// group of Conditions, and the dedup parameters used once it matches.
type RuleConfig struct {
	// ID is the Rule's own UUID (from IoTOps's Pydantic Rule.id), required
	// so two rules can't collide on the same firing-state key just because
	// they (or rules in two entirely separate Automaters) happen to share
	// a Name -- Name alone isn't guaranteed unique anywhere upstream. See
	// ROADMAP.md's match/clear design note.
	ID          string `toml:"id"`
	Name        string `toml:"name"`
	Description string `toml:"description"`
	Category    string `toml:"category"`
	EventType   string `toml:"event_type"`
	Severity    string `toml:"severity"`
	Message     string `toml:"message"`
	Enabled     bool   `toml:"enabled"`
	Priority    int    `toml:"priority"`

	// ResolveMode: "auto" (default, including "") auto-clears the moment a
	// condition stops matching, same as every rule before this field
	// existed. "manual" never auto-clears -- see resolveModeManual's own
	// comment. Validated in Init(), read in evaluate().
	ResolveMode string `toml:"resolve_mode"`

	// AutomaterID/ProjectID identify which Automater/Project this rule was
	// deployed under (from IoTOps's Pydantic DeployedRule, synthesized at
	// TOML-generation time from the Automater being deployed -- never user
	// input, and not part of the persisted Rule document itself). Stamped
	// onto every matched metric (see annotate()) so the Celery worker can
	// attribute a persisted Event back to a project without a reverse DB
	// lookup. See iotops-workspace/ROADMAP.md's "Events sidebar" note.
	AutomaterID string `toml:"automater_id"`
	ProjectID   string `toml:"project_id"`

	// Table is the measurement name this rule evaluates against (Telegraf's
	// m.Name(), which equals the TimescaleDB hypertable a topic writes to).
	// A single Automater's MQTT input can carry more than one measurement
	// if it subscribes to more than one topic, so this scopes the rule to
	// the one it's meant for and prevents a same-named column on a
	// different measurement from spuriously matching.
	Table string `toml:"table"`

	TTL         string      `toml:"ttl"`
	Identifiers []string    `toml:"identifiers"`
	Conditions  []Condition `toml:"conditions"`

	ttl time.Duration
}

type Rule struct {
	RedisHost     string       `toml:"redis_host"`
	RedisPort     int          `toml:"redis_port"`
	RedisPassword string       `toml:"redis_password"`
	RedisDB       int          `toml:"redis_db"`
	Rules         []RuleConfig `toml:"rules"`

	Log telegraf.Logger `toml:"-"`

	client *redis.Client
}

func (*Rule) SampleConfig() string {
	return sampleConfig
}

func (r *Rule) Init() error {
	if len(r.Rules) == 0 {
		return errors.New("at least one rule must be configured")
	}
	for i := range r.Rules {
		rc := &r.Rules[i]
		if rc.Name == "" {
			return fmt.Errorf("rule at index %d: name is required", i)
		}
		if rc.ID == "" {
			return fmt.Errorf("rule %q: id is required", rc.Name)
		}
		if rc.AutomaterID == "" {
			return fmt.Errorf("rule %q: automater_id is required", rc.Name)
		}
		if rc.ProjectID == "" {
			return fmt.Errorf("rule %q: project_id is required", rc.Name)
		}
		if rc.Table == "" {
			return fmt.Errorf("rule %q: table is required", rc.Name)
		}
		if len(rc.Conditions) == 0 {
			return fmt.Errorf("rule %q: at least one condition is required", rc.Name)
		}
		// Conditions[0].Join is never read (nothing precedes the first
		// condition to combine with), so it's not validated here either --
		// only the ones that actually get evaluated.
		for j, c := range rc.Conditions[1:] {
			switch strings.ToUpper(c.Join) {
			case "AND", "OR":
			default:
				return fmt.Errorf(
					"rule %q: condition %d: join must be AND or OR, got %q", rc.Name, j+1, c.Join,
				)
			}
		}
		switch rc.ResolveMode {
		case "", resolveModeAuto, resolveModeManual:
		default:
			return fmt.Errorf(
				"rule %q: resolve_mode must be %q or %q, got %q", rc.Name, resolveModeAuto, resolveModeManual, rc.ResolveMode,
			)
		}
		if rc.TTL == "" {
			rc.ttl = defaultTTL
			continue
		}
		d, err := time.ParseDuration(rc.TTL)
		if err != nil {
			return fmt.Errorf("rule %q: invalid ttl %q: %w", rc.Name, rc.TTL, err)
		}
		rc.ttl = d
	}

	// Every enabled rule is evaluated independently now (see Apply) --
	// Priority no longer decides which one "wins" a metric. Kept sorted
	// anyway for stable, predictable iteration/log order.
	sort.SliceStable(r.Rules, func(i, j int) bool {
		return r.Rules[i].Priority < r.Rules[j].Priority
	})

	host := r.RedisHost
	if host == "" {
		host = "localhost"
	}
	port := r.RedisPort
	if port == 0 {
		port = 6379
	}
	r.client = redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", host, port),
		Password: r.RedisPassword,
		DB:       r.RedisDB,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("connecting to redis at %s: %w", r.client.Options().Addr, err)
	}
	return nil
}

// Apply evaluates every enabled rule whose table matches, independently,
// against each incoming metric -- two rules on the same table (e.g. one on
// temperature, one on humidity) are unrelated conditions and both get their
// own chance to report, not just whichever is first by priority. A single
// input metric can therefore produce zero, one, or several output metrics:
// one per rule with something to report (a match -- this rule just started
// firing for this occurrence, a clear -- it just stopped) via its own
// tagged Copy(); mutating the same metric object for multiple rules would
// have each rule's tags stomp the last. A rule with nothing to report
// (not currently matching and was never firing, or a still-firing rule's
// repeat match being suppressed) contributes nothing. Everything else is
// dropped; this plugin's whole purpose is filtering telemetry down to
// state *transitions*, not general-purpose passthrough processing.
//
// Every input metric m is explicitly Drop()ped, unconditionally -- this is
// required, not cosmetic, and not the same thing as the zero-matches case
// alone. m itself is *never* included in out (only tagged Copy()s of it
// are, since a single m can independently produce zero, one, or several
// output events -- see above), so from telegraf's tracking-metric
// bookkeeping's perspective m is *always* an input that produced no
// directly-corresponding output, matches or not. A tracking-wrapped
// metric's Copy() (github.com/influxdata/telegraf/metric's
// trackingMetric.Copy(), not the plain metric.Copy() this comment might
// suggest) correctly increments the shared reference count for each copy
// made -- but m's own original reference is never decremented unless
// something explicitly calls Accept/Reject/Drop on m itself, which
// nothing else in this pipeline does. Skip that call (e.g. gating it on
// "no rule matched") and m's reference leaks forever every time a rule
// *does* match, not just when none do.
//
// docs/METRICS.md: mqtt/kafka/amqp inputs use tracking metrics so the
// broker delivery isn't acknowledged until telegraf confirms the metric
// reached (or was intentionally dropped by) every output. A leaked
// reference means that acknowledgment never completes. For a
// low-throughput source this is invisible for a long time (mqtt's default
// QoS 0 doesn't require broker acks at all; kafka's
// max_undelivered_messages defaults to 1000, taking a while to exhaust)
// but amqp's default prefetch_count of 50 hits the wall almost immediately
// -- confirmed live: without this call, an Automater watching an
// amqp-sourced table stops receiving any new messages within seconds of
// hitting 50 unacknowledged, while its Collector sibling (a different
// Telegraf process, no rule processor in its pipeline) keeps consuming
// normally. See iotops-workspace/ROADMAP.md's data-sources entry.
func (r *Rule) Apply(in ...telegraf.Metric) []telegraf.Metric {
	out := make([]telegraf.Metric, 0, len(in))
	for _, m := range in {
		for i := range r.Rules {
			rc := &r.Rules[i]
			if !rc.Enabled || rc.Table != m.Name() {
				continue
			}
			flag, ok := r.evaluate(rc, m)
			if !ok {
				continue
			}
			event := m.Copy()
			r.annotate(event, rc, flag)
			out = append(out, event)
		}
		m.Drop()
	}
	return out
}

// evaluate reports whether rc has something to report for m right now:
// flagValueMatch (true) if it currently matches and trySetFiring confirms
// this is a *new* firing rather than a still-suppressed repeat;
// flagValueClear (true) if it was previously firing and no longer
// matches; ("", false) otherwise.
func (r *Rule) evaluate(rc *RuleConfig, m telegraf.Metric) (string, bool) {
	if evaluateConditions(rc, m) {
		if r.trySetFiring(rc, m) {
			return flagValueMatch, true
		}
		return "", false // still firing, already reported -- suppress the repeat
	}
	if rc.ResolveMode == resolveModeManual {
		// Never auto-clear: leave the firing key exactly as it is (no
		// delete, no clear event) until an external manual resolve
		// deletes it. See resolveModeManual's own comment.
		return "", false
	}
	if r.clearFiring(rc, m) {
		return flagValueClear, true
	}
	return "", false
}

func (r *Rule) annotate(m telegraf.Metric, rc *RuleConfig, flag string) {
	m.AddTag(matchedRuleTag, rc.Name)
	// matched_rule (Name) stays for humans reading raw metric output --
	// matched_rule_id (ID) is what the Celery event consumer actually
	// attributes an Event by, since Name isn't required unique (see
	// firingKey's own comment). automater_id/project_id let it do that
	// without a reverse DB lookup back into Mongo.
	m.AddTag(matchedRuleIDTag, rc.ID)
	m.AddTag(automaterIDTag, rc.AutomaterID)
	m.AddTag(projectIDTag, rc.ProjectID)
	m.AddTag(flagTag, flag)
	if rc.Category != "" {
		m.AddTag(ruleCategoryTag, rc.Category)
	}
	if rc.Severity != "" {
		m.AddTag(ruleSeverityTag, rc.Severity)
	}
	if rc.EventType != "" {
		m.AddTag(ruleEventTypeTag, rc.EventType)
	}
	// identifier_keys is the names (not values -- those are already in the
	// regular tags/fields under their own keys) of rc.Identifiers, so a
	// downstream consumer can tell which of a matched metric's flat tags
	// are the rule's dedup identifiers vs. incidental tags like `host`.
	// Comma-joined since TOML/Celery's tag map is string-valued.
	if len(rc.Identifiers) > 0 {
		m.AddTag(identifierKeysTag, strings.Join(rc.Identifiers, ","))
	}
	// Always the *effective* value ("auto" if unset), never empty, so
	// IoTOps's consumer never has to special-case a blank tag.
	resolveMode := rc.ResolveMode
	if resolveMode == "" {
		resolveMode = resolveModeAuto
	}
	m.AddTag(resolveModeTag, resolveMode)
	if rc.Message != "" {
		m.AddField(ruleMessageField, interpolateMessage(rc.Message, m))
	}
}

// evaluateConditions folds rc.Conditions left-to-right: the first
// condition seeds the result, then each subsequent condition's own Join
// (AND/OR) combines it with the running result so far. No precedence, no
// parentheses -- "a==1 AND b>3 OR c<5" is always (a==1 AND b>3) OR c<5.
func evaluateConditions(rc *RuleConfig, m telegraf.Metric) bool {
	result := evaluateCondition(rc.Conditions[0], m)
	for _, c := range rc.Conditions[1:] {
		ok := evaluateCondition(c, m)
		if strings.EqualFold(c.Join, "OR") {
			result = result || ok
		} else {
			result = result && ok
		}
	}
	return result
}

func evaluateCondition(c Condition, m telegraf.Metric) bool {
	fv, ok := columnValue(m, c.Column)
	if !ok {
		return false
	}
	switch c.Operator {
	case ">", ">=", "<", "<=":
		fn, ok1 := numericValue(fv)
		cn, ok2 := numericValue(c.Value)
		if !ok1 || !ok2 {
			return false
		}
		switch c.Operator {
		case ">":
			return fn > cn
		case ">=":
			return fn >= cn
		case "<":
			return fn < cn
		default:
			return fn <= cn
		}
	case "==":
		return equalValues(fv, c.Value)
	case "!=":
		return !equalValues(fv, c.Value)
	default:
		return false
	}
}

func numericValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func equalValues(a, b any) bool {
	if af, aok := numericValue(a); aok {
		if bf, bok := numericValue(b); bok {
			return af == bf
		}
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// trySetFiring reports whether rc's match on m is a *new* firing for this
// occurrence: true if the firing key didn't exist (this is the first
// matching metric since the last clear, or ever) and has now been set;
// false if it already existed (still firing, so this match is a repeat to
// suppress) -- in which case its TTL is refreshed, acting as a heartbeat so
// the key doesn't expire out from under a condition that's still actively
// being reported. On a Redis error, it fails open (returns true, treats it
// as a new firing) -- for an alerting pipeline, an occasional duplicate
// alert is a smaller problem than silently swallowing a real one because
// Redis hiccuped.
func (r *Rule) trySetFiring(rc *RuleConfig, m telegraf.Metric) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	key := firingKey(rc, m)
	ok, err := r.client.SetNX(ctx, key, 1, rc.ttl).Result()
	if err != nil {
		r.Log.Errorf("rule %q: redis firing-state check failed, treating as a new match: %v", rc.Name, err)
		return true
	}
	if !ok {
		if err := r.client.Expire(ctx, key, rc.ttl).Err(); err != nil {
			r.Log.Errorf("rule %q: failed to refresh firing-state TTL: %v", rc.Name, err)
		}
	}
	return ok
}

// clearFiring reports whether rc had a firing key for m's occurrence
// (i.e. it was previously matching), deleting it if so -- that deletion is
// what makes the *next* match fresh (flagValueMatch) rather than a
// suppressed repeat. On a Redis error, it fails closed (returns false, no
// clear emitted) -- unlike the fail-open match path, emitting a clear we
// can't confirm was actually firing risks a spurious "resolved" event for
// something that was never reported as firing in the first place.
func (r *Rule) clearFiring(rc *RuleConfig, m telegraf.Metric) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	n, err := r.client.Del(ctx, firingKey(rc, m)).Result()
	if err != nil {
		r.Log.Errorf("rule %q: redis clear-firing-state failed: %v", rc.Name, err)
		return false
	}
	return n > 0
}

// firingKey hashes rc.Identifiers' values (tag or field, looked up in the
// listed order) into automater:firing:{rule_name}:{rule_id}:{sha256_hex}.
// rc.ID (not just Name) is what actually guarantees this key can't collide
// with a different rule's -- two rules can share a Name (no uniqueness
// enforced upstream, and there's no Automater-scoping in this key either),
// but never an ID. Name stays in the key purely for humans reading
// `redis-cli keys` output; drop it and correctness is unaffected. An empty
// Identifiers list collapses the key to automater:firing:{name}:{id} --
// firing state then applies across every device/series a rule matches,
// which is a deliberate per-rule choice, not a bug.
func firingKey(rc *RuleConfig, m telegraf.Metric) string {
	if len(rc.Identifiers) == 0 {
		return fmt.Sprintf("automater:firing:%s:%s", rc.Name, rc.ID)
	}
	values := make([]string, len(rc.Identifiers))
	for i, id := range rc.Identifiers {
		values[i] = identifierValue(m, id)
	}
	sum := sha256.Sum256([]byte(strings.Join(values, "|")))
	return fmt.Sprintf("automater:firing:%s:%s:%s", rc.Name, rc.ID, hex.EncodeToString(sum[:]))
}

func identifierValue(m telegraf.Metric, name string) string {
	if v, ok := m.GetTag(name); ok {
		return v
	}
	if v, ok := m.GetField(name); ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

// columnValue looks up name as a tag first, then a field -- a Condition's
// Column is authored against the DB schema (see SchemaConditionBuilder),
// where tag-promoted columns (apiary_id, hive_id, ...) and ordinary fields
// (humidity, temperature, ...) are presented identically, so evaluation
// must check both, not just fields. Same lookup order as identifierValue,
// but returns the raw value (for numeric comparison) instead of a string.
func columnValue(m telegraf.Metric, name string) (any, bool) {
	if v, ok := m.GetTag(name); ok {
		return v, true
	}
	if v, ok := m.GetField(name); ok {
		return v, true
	}
	return nil, false
}

// interpolateMessage substitutes {name} placeholders in template with the
// named tag/field's value off m, using the same tag-then-field lookup as
// dedup identifiers. An unresolvable placeholder becomes "".
func interpolateMessage(template string, m telegraf.Metric) string {
	return messagePlaceholder.ReplaceAllStringFunc(template, func(placeholder string) string {
		name := placeholder[1 : len(placeholder)-1]
		return identifierValue(m, name)
	})
}

func init() {
	processors.Add("rule", func() telegraf.Processor {
		return &Rule{}
	})
}
