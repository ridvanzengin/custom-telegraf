package rule

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

// newTestRule wires a Rule processor up against a real (in-memory) Redis
// instance -- trySetFiring/clearFiring/Apply all go through the real
// client, same code path production uses, just without a network hop.
func newTestRule(t *testing.T, rules []RuleConfig) (*Rule, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)

	r := &Rule{
		RedisHost: mr.Host(),
		RedisPort: mustAtoi(t, mr.Port()),
		Rules:     rules,
		Log:       testutil.Logger{Name: "processors.rule"},
	}
	if err := r.Init(); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	return r, mr
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			t.Fatalf("not a port number: %q", s)
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func swarmRule() RuleConfig {
	return RuleConfig{
		ID:          "rule-1",
		Name:        "swarm-alert",
		AutomaterID: "automater-1",
		ProjectID:   "project-1",
		Table:       "hive_metrics",
		Enabled:     true,
		TTL:         "5m",
		Identifiers: []string{"hive_id"},
		Conditions: []Condition{
			{Column: "temperature", Operator: ">", Value: 35.0},
		},
	}
}

func TestApply_FirstMatchEmitsMatchFlag(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})

	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	out := r.Apply(m)

	if len(out) != 1 {
		t.Fatalf("expected 1 output metric, got %d", len(out))
	}
	flag, _ := out[0].GetTag(flagTag)
	if flag != flagValueMatch {
		t.Errorf("expected flag=%q, got %q", flagValueMatch, flag)
	}
}

func TestApply_StampsRuleAndAttributionTags(t *testing.T) {
	// The Celery event consumer attributes a persisted Event back to a
	// project from these tags alone, with no reverse DB lookup -- so
	// annotate() stamping the right values here is what the whole events
	// feature depends on.
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	out := r.Apply(m)

	if len(out) != 1 {
		t.Fatalf("expected 1 output metric, got %d", len(out))
	}
	wantTags := map[string]string{
		matchedRuleTag:   "swarm-alert",
		matchedRuleIDTag: "rule-1",
		automaterIDTag:   "automater-1",
		projectIDTag:     "project-1",
	}
	for key, want := range wantTags {
		got, ok := out[0].GetTag(key)
		if !ok || got != want {
			t.Errorf("tag %q: got %q (present=%v), want %q", key, got, ok, want)
		}
	}
}

func TestApply_StampsIdentifierKeysTag(t *testing.T) {
	rc := swarmRule()
	rc.Identifiers = []string{"hive_id", "apiary_id"}
	r, _ := newTestRule(t, []RuleConfig{rc})
	m := metric.New(
		"hive_metrics",
		map[string]string{"hive_id": "hive-1", "apiary_id": "apiary-2"},
		map[string]interface{}{"temperature": 40.0},
		fixedTime,
	)

	out := r.Apply(m)

	if len(out) != 1 {
		t.Fatalf("expected 1 output metric, got %d", len(out))
	}
	got, ok := out[0].GetTag(identifierKeysTag)
	if !ok || got != "hive_id,apiary_id" {
		t.Errorf("identifier_keys: got %q (present=%v), want %q", got, ok, "hive_id,apiary_id")
	}
}

func TestApply_NoIdentifierKeysTagWhenRuleHasNoIdentifiers(t *testing.T) {
	rc := RuleConfig{
		ID:          "rule-2",
		Name:        "humidity-alert",
		AutomaterID: "automater-1",
		ProjectID:   "project-1",
		Table:       "hive_metrics",
		Enabled:     true,
		TTL:         "5m",
		Conditions: []Condition{
			{Column: "humidity", Operator: ">", Value: 70.0},
		},
	}
	r, _ := newTestRule(t, []RuleConfig{rc})
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"humidity": 80.0}, fixedTime)

	out := r.Apply(m)

	if len(out) != 1 {
		t.Fatalf("expected 1 output metric, got %d", len(out))
	}
	if _, ok := out[0].GetTag(identifierKeysTag); ok {
		t.Error("expected no identifier_keys tag for a rule with no configured identifiers")
	}
}

func TestApply_RepeatMatchIsSuppressed(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	first := r.Apply(m)
	second := r.Apply(m)

	if len(first) != 1 {
		t.Fatalf("expected first match to emit 1 event, got %d", len(first))
	}
	if len(second) != 0 {
		t.Fatalf("expected repeat match to emit 0 events (suppressed), got %d", len(second))
	}
}

func TestApply_ClearEmittedAfterConditionStopsMatching(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	matching := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	notMatching := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 20.0}, fixedTime)

	r.Apply(matching)
	out := r.Apply(notMatching)

	if len(out) != 1 {
		t.Fatalf("expected 1 clear event, got %d", len(out))
	}
	flag, _ := out[0].GetTag(flagTag)
	if flag != flagValueClear {
		t.Errorf("expected flag=%q, got %q", flagValueClear, flag)
	}
}

func TestApply_ClearNotEmittedWhenNeverFired(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	notMatching := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 20.0}, fixedTime)

	out := r.Apply(notMatching)

	if len(out) != 0 {
		t.Fatalf("expected 0 events for a condition that was never firing, got %d", len(out))
	}
}

func TestApply_MatchClearMatchCycle(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	hot := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	cool := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 20.0}, fixedTime)

	out1 := r.Apply(hot)  // match
	out2 := r.Apply(hot)  // suppressed repeat
	out3 := r.Apply(cool) // clear
	out4 := r.Apply(hot)  // match again -- fresh, not suppressed

	if len(out1) != 1 || mustFlag(t, out1[0]) != flagValueMatch {
		t.Errorf("1st apply: expected a match event")
	}
	if len(out2) != 0 {
		t.Errorf("2nd apply (repeat): expected no event, got %d", len(out2))
	}
	if len(out3) != 1 || mustFlag(t, out3[0]) != flagValueClear {
		t.Errorf("3rd apply: expected a clear event")
	}
	if len(out4) != 1 || mustFlag(t, out4[0]) != flagValueMatch {
		t.Errorf("4th apply: expected a fresh match event (not suppressed)")
	}
}

// Regression test for the tracking-metric leak: Apply() must Drop() every
// input metric, since only Copy()s of it are ever returned in out. A
// tracking-wrapped metric (as mqtt/kafka/amqp inputs use, see
// docs/METRICS.md) that's never explicitly resolved leaks its delivery
// tracking forever, eventually stalling the input once its broker-side
// flow-control limit is exhausted -- amqp's default prefetch_count of 50
// hits that wall almost immediately. See Apply()'s own comment and
// iotops-workspace/ROADMAP.md's data-sources entry.
func TestApply_CompletesTrackingForNonMatchingMetric(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	base := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 20.0}, fixedTime) // doesn't match

	notified := make(chan telegraf.DeliveryInfo, 1)
	tracked, _ := metric.WithTracking(base, func(info telegraf.DeliveryInfo) { notified <- info })

	out := r.Apply(tracked)
	if len(out) != 0 {
		t.Fatalf("expected no rule output for a non-matching metric, got %d", len(out))
	}

	select {
	case info := <-notified:
		if !info.Delivered() {
			t.Error("expected the dropped metric to report Delivered() == true")
		}
	case <-time.After(time.Second):
		t.Fatal("tracking was never completed -- Apply() didn't resolve the input metric's tracking reference")
	}
}

// Same reasoning as above, but for the "at least one rule matched" case --
// the *original* tracked metric's own reference must still resolve even
// though a Copy() of it was separately returned in out, since m itself
// (as opposed to its copy) is still never part of out.
func TestApply_CompletesTrackingForMatchingMetric(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	base := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime) // matches

	notified := make(chan telegraf.DeliveryInfo, 1)
	tracked, _ := metric.WithTracking(base, func(info telegraf.DeliveryInfo) { notified <- info })

	out := r.Apply(tracked)
	if len(out) != 1 {
		t.Fatalf("expected 1 rule output for a matching metric, got %d", len(out))
	}
	// The copy returned in `out` still holds its own live tracking
	// reference (trackingMetric.Copy() increments the shared refcount) --
	// resolve it the same way the real telegraf agent would (Accept, once
	// written to an output), isolating this assertion to m's own
	// reference specifically.
	out[0].Accept()

	select {
	case <-notified:
		// Tracking completed -- both m's own reference and the copy's
		// were resolved. Before the Drop() fix, this never fired: m's
		// own reference stayed live forever even after its copy was
		// accepted.
	case <-time.After(time.Second):
		t.Fatal("tracking was never completed -- Apply() didn't resolve the original metric's own reference even though its copy was returned and accepted")
	}
}

func mustFlag(t *testing.T, m interface{ GetTag(string) (string, bool) }) string {
	t.Helper()
	flag, ok := m.GetTag(flagTag)
	if !ok {
		t.Fatal("output metric missing flag tag")
	}
	return flag
}

func TestApply_UnrelatedIdentifiersDoNotShareFiringState(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()})
	hive1 := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	hive2 := metric.New("hive_metrics", map[string]string{"hive_id": "hive-2"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	out1 := r.Apply(hive1)
	out2 := r.Apply(hive2)

	if len(out1) != 1 || mustFlag(t, out1[0]) != flagValueMatch {
		t.Error("hive-1's first match should fire")
	}
	if len(out2) != 1 || mustFlag(t, out2[0]) != flagValueMatch {
		t.Error("hive-2's first match should fire independently of hive-1's firing state")
	}
}

func TestApply_TwoRulesOnSameTableEvaluatedIndependently(t *testing.T) {
	// Two unrelated rules on the same table/metric (temperature, humidity)
	// -- both should get their own chance to report, not first-match-wins.
	tempRule := swarmRule()
	humidityRule := RuleConfig{
		ID:          "rule-2",
		Name:        "humidity-alert",
		AutomaterID: "automater-1",
		ProjectID:   "project-1",
		Table:       "hive_metrics",
		Enabled:     true,
		TTL:         "5m",
		Conditions: []Condition{
			{Column: "humidity", Operator: ">", Value: 70.0},
		},
	}
	r, _ := newTestRule(t, []RuleConfig{tempRule, humidityRule})

	m := metric.New(
		"hive_metrics",
		map[string]string{"hive_id": "hive-1"},
		map[string]interface{}{"temperature": 40.0, "humidity": 80.0},
		fixedTime,
	)

	out := r.Apply(m)

	if len(out) != 2 {
		t.Fatalf("expected both rules to independently match, got %d output metrics", len(out))
	}
	matched := map[string]bool{}
	for _, o := range out {
		name, _ := o.GetTag(matchedRuleTag)
		matched[name] = true
	}
	if !matched["swarm-alert"] || !matched["humidity-alert"] {
		t.Errorf("expected both swarm-alert and humidity-alert to match, got %v", matched)
	}
}

func TestApply_DisabledRuleNeverMatches(t *testing.T) {
	rc := swarmRule()
	rc.Enabled = false
	r, _ := newTestRule(t, []RuleConfig{rc})

	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	out := r.Apply(m)

	if len(out) != 0 {
		t.Errorf("expected a disabled rule to never match, got %d events", len(out))
	}
}

func TestApply_WrongTableNeverMatches(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()}) // Table: "hive_metrics"

	m := metric.New("device_status", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	out := r.Apply(m)

	if len(out) != 0 {
		t.Errorf("expected a rule to never match a metric on a different table, got %d events", len(out))
	}
}

func TestTrySetFiring_RefreshesTTLOnRepeatMatch(t *testing.T) {
	r, mr := newTestRule(t, []RuleConfig{swarmRule()})
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	r.Apply(m)
	key := firingKey(&r.Rules[0], m)
	mr.FastForward(4 * time.Minute) // 4 of the rule's 5-minute TTL
	if !mr.Exists(key) {
		t.Fatal("firing key should still exist before original TTL would have expired")
	}

	r.Apply(m) // repeat match -- should refresh (not reset) the TTL
	mr.FastForward(2 * time.Minute)
	if !mr.Exists(key) {
		t.Error("firing key should have survived past the original TTL thanks to the heartbeat refresh")
	}
}

func TestTrySetFiring_TTLExpiryAllowsFreshMatchWithNoClear(t *testing.T) {
	// If the TTL lapses with no repeat match and no clear (condition just
	// stopped being observed at all), the firing key silently expires --
	// the next match is then treated as fresh, not a repeat.
	rc := swarmRule()
	rc.TTL = "1s"
	r, mr := newTestRule(t, []RuleConfig{rc})
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	first := r.Apply(m)
	mr.FastForward(2 * time.Second)
	second := r.Apply(m)

	if len(first) != 1 || mustFlag(t, first[0]) != flagValueMatch {
		t.Fatal("expected first match to fire")
	}
	if len(second) != 1 || mustFlag(t, second[0]) != flagValueMatch {
		t.Error("expected a fresh match after TTL expiry, not a suppressed repeat")
	}
}

func TestApply_ManualResolveNeverAutoClears(t *testing.T) {
	rc := swarmRule()
	rc.ResolveMode = resolveModeManual
	r, mr := newTestRule(t, []RuleConfig{rc})
	matching := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)
	notMatching := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 20.0}, fixedTime)

	out1 := r.Apply(matching)    // match
	out2 := r.Apply(notMatching) // condition clears -- must NOT emit a clear event

	if len(out1) != 1 || mustFlag(t, out1[0]) != flagValueMatch {
		t.Fatal("expected the first match to fire")
	}
	if len(out2) != 0 {
		t.Fatalf("expected a manual-resolve rule to never auto-emit a clear, got %d events", len(out2))
	}

	key := firingKey(&r.Rules[0], matching)
	if !mr.Exists(key) {
		t.Error("expected the firing key to still exist -- manual-resolve must hold it, not delete it")
	}

	// A repeat match while still "held" stays suppressed, same as ordinary
	// still-firing dedup -- manual-resolve doesn't change that half.
	out3 := r.Apply(matching)
	if len(out3) != 0 {
		t.Errorf("expected a repeat match to stay suppressed while the firing key is held, got %d events", len(out3))
	}
}

func TestApply_ManualResolveStampsResolveModeTag(t *testing.T) {
	rc := swarmRule()
	rc.ResolveMode = resolveModeManual
	r, _ := newTestRule(t, []RuleConfig{rc})
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	out := r.Apply(m)

	if len(out) != 1 {
		t.Fatalf("expected 1 output metric, got %d", len(out))
	}
	got, ok := out[0].GetTag(resolveModeTag)
	if !ok || got != resolveModeManual {
		t.Errorf("resolve_mode: got %q (present=%v), want %q", got, ok, resolveModeManual)
	}
}

func TestApply_UnsetResolveModeStampsAutoTag(t *testing.T) {
	r, _ := newTestRule(t, []RuleConfig{swarmRule()}) // ResolveMode left unset
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 40.0}, fixedTime)

	out := r.Apply(m)

	if len(out) != 1 {
		t.Fatalf("expected 1 output metric, got %d", len(out))
	}
	got, ok := out[0].GetTag(resolveModeTag)
	if !ok || got != resolveModeAuto {
		t.Errorf("resolve_mode: got %q (present=%v), want %q (empty must default to auto)", got, ok, resolveModeAuto)
	}
}

func TestInit_RejectsInvalidResolveMode(t *testing.T) {
	rc := swarmRule()
	rc.ResolveMode = "sometimes"
	mr := miniredis.RunT(t)
	r := &Rule{RedisHost: mr.Host(), RedisPort: mustAtoi(t, mr.Port()), Rules: []RuleConfig{rc}, Log: testutil.Logger{}}

	if err := r.Init(); err == nil {
		t.Error("expected Init() to reject an invalid resolve_mode value, got nil error")
	}
}

func TestInit_RejectsInvalidJoin(t *testing.T) {
	rc := RuleConfig{
		ID:          "rule-1",
		Name:        "bad-join",
		AutomaterID: "automater-1",
		ProjectID:   "project-1",
		Table:       "hive_metrics",
		Enabled:     true,
		Conditions: []Condition{
			{Column: "a", Operator: "==", Value: 1.0},
			{Column: "b", Operator: "==", Value: 2.0, Join: "XOR"},
		},
	}
	mr := miniredis.RunT(t)
	r := &Rule{RedisHost: mr.Host(), RedisPort: mustAtoi(t, mr.Port()), Rules: []RuleConfig{rc}, Log: testutil.Logger{}}

	if err := r.Init(); err == nil {
		t.Error("expected Init() to reject an invalid Join value, got nil error")
	}
}

func TestInit_RejectsMissingID(t *testing.T) {
	rc := RuleConfig{
		Name:    "no-id",
		Table:   "hive_metrics",
		Enabled: true,
		Conditions: []Condition{
			{Column: "a", Operator: "==", Value: 1.0},
		},
	}
	mr := miniredis.RunT(t)
	r := &Rule{RedisHost: mr.Host(), RedisPort: mustAtoi(t, mr.Port()), Rules: []RuleConfig{rc}, Log: testutil.Logger{}}

	if err := r.Init(); err == nil {
		t.Error("expected Init() to reject a rule with no ID, got nil error")
	}
}

func TestInit_RejectsMissingAttribution(t *testing.T) {
	base := swarmRule()

	noAutomater := base
	noAutomater.AutomaterID = ""
	noProject := base
	noProject.ProjectID = ""

	for name, rc := range map[string]RuleConfig{"automater_id": noAutomater, "project_id": noProject} {
		t.Run(name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			r := &Rule{RedisHost: mr.Host(), RedisPort: mustAtoi(t, mr.Port()), Rules: []RuleConfig{rc}, Log: testutil.Logger{}}

			if err := r.Init(); err == nil {
				t.Errorf("expected Init() to reject a rule with no %s, got nil error", name)
			}
		})
	}
}
