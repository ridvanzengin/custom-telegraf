package rule

import (
	"testing"
	"time"

	"github.com/influxdata/telegraf/metric"
)

// evaluateConditions/evaluateCondition take a telegraf.Metric interface
// directly, so tests just build one with metric.New and pass it straight
// through -- no fake/mock needed, this is the real type Apply() sees.
var fixedTime = time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)

func TestEvaluateConditions_SingleCondition(t *testing.T) {
	rc := &RuleConfig{
		Conditions: []Condition{
			{Column: "temperature", Operator: ">", Value: 30.0},
		},
	}

	cases := []struct {
		temperature float64
		want        bool
	}{
		{temperature: 35.0, want: true},
		{temperature: 30.0, want: false},
		{temperature: 25.0, want: false},
	}
	for _, tc := range cases {
		m := metric.New("hive_metrics", nil, map[string]interface{}{"temperature": tc.temperature}, fixedTime)
		got := evaluateConditions(rc, m)
		if got != tc.want {
			t.Errorf("temperature=%v: got %v, want %v", tc.temperature, got, tc.want)
		}
	}
}

// TestEvaluateConditions_LeftToRightFold pins down the exact semantics the
// UI and docs promise: "a==1 AND b>3 OR c<5" always means
// "(a==1 AND b>3) OR c<5" -- no operator precedence, no parentheses. This
// is the behavior the per-condition Join redesign exists for.
func TestEvaluateConditions_LeftToRightFold(t *testing.T) {
	rc := &RuleConfig{
		Conditions: []Condition{
			{Column: "a", Operator: "==", Value: 1.0},                    // Join ignored (first condition)
			{Column: "b", Operator: ">", Value: 3.0, Join: "AND"},        // (a==1 AND b>3)
			{Column: "c", Operator: "<", Value: 5.0, Join: "OR"},         // ... OR c<5
		},
	}

	cases := []struct {
		name    string
		a, b, c float64
		want    bool
	}{
		// (a==1 AND b>3) OR c<5
		{"all three true", 1, 4, 4, true},
		{"a and b true, c false -> true via AND branch", 1, 4, 10, true},
		{"a false, b true, c true -> true via OR branch", 0, 4, 4, true},
		{"a true, b false, c true -> true via OR branch", 1, 2, 4, true},
		{"a true, b false, c false -> false", 1, 2, 10, false},
		{"a false, b false, c false -> false", 0, 2, 10, false},
		{"a false, b true, c false -> false (AND branch fails, OR branch fails)", 0, 4, 10, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := metric.New("t", nil, map[string]interface{}{"a": tc.a, "b": tc.b, "c": tc.c}, fixedTime)
			got := evaluateConditions(rc, m)
			if got != tc.want {
				t.Errorf("a=%v b=%v c=%v: got %v, want %v", tc.a, tc.b, tc.c, got, tc.want)
			}
		})
	}
}

func TestEvaluateCondition_ChecksTagsThenFields(t *testing.T) {
	// Regression test: evaluateCondition used to call m.GetField() only,
	// so a condition on a tag-classified column (e.g. apiary_id) always
	// evaluated false regardless of the real value.
	m := metric.New(
		"hive_metrics",
		map[string]string{"apiary_id": "apiary-1"},
		map[string]interface{}{"temperature": 32.0},
		fixedTime,
	)

	tagCondition := Condition{Column: "apiary_id", Operator: "==", Value: "apiary-1"}
	if !evaluateCondition(tagCondition, m) {
		t.Error("condition on a tag column should match, got false")
	}

	fieldCondition := Condition{Column: "temperature", Operator: ">", Value: 30.0}
	if !evaluateCondition(fieldCondition, m) {
		t.Error("condition on a field column should match, got false")
	}

	missingCondition := Condition{Column: "does_not_exist", Operator: "==", Value: "x"}
	if evaluateCondition(missingCondition, m) {
		t.Error("condition on a nonexistent column should not match, got true")
	}
}

func TestEvaluateCondition_StringEquality(t *testing.T) {
	// A plain string *field* (not a tag, not numeric) -- e.g.
	// device_status.connection with values "online"/"offline"/"degraded".
	m := metric.New("device_status", nil, map[string]interface{}{"connection": "offline"}, fixedTime)

	if !evaluateCondition(Condition{Column: "connection", Operator: "==", Value: "offline"}, m) {
		t.Error("expected connection==\"offline\" to match")
	}
	if evaluateCondition(Condition{Column: "connection", Operator: "==", Value: "online"}, m) {
		t.Error("expected connection==\"online\" not to match")
	}
	if !evaluateCondition(Condition{Column: "connection", Operator: "!=", Value: "online"}, m) {
		t.Error("expected connection!=\"online\" to match")
	}
}

func TestFiringKey_ScopedByRuleIDNotJustName(t *testing.T) {
	// Two rules sharing a Name (never enforced unique upstream) must never
	// collide on firing state -- only ID guarantees that.
	m := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, nil, fixedTime)

	ruleA := &RuleConfig{Name: "dup", ID: "aaaa", Identifiers: []string{"hive_id"}}
	ruleB := &RuleConfig{Name: "dup", ID: "bbbb", Identifiers: []string{"hive_id"}}

	keyA := firingKey(ruleA, m)
	keyB := firingKey(ruleB, m)
	if keyA == keyB {
		t.Errorf("two rules with different IDs produced the same firing key: %s", keyA)
	}
}

func TestFiringKey_SameRuleSameIdentifiersProducesSameKey(t *testing.T) {
	rc := &RuleConfig{Name: "swarm-alert", ID: "aaaa", Identifiers: []string{"hive_id"}}
	m1 := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, nil, fixedTime)
	m2 := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, map[string]interface{}{"temperature": 99.0}, fixedTime)

	if firingKey(rc, m1) != firingKey(rc, m2) {
		t.Error("same rule + same identifier value should produce the same firing key regardless of other fields")
	}
}

func TestFiringKey_DifferentIdentifierValuesProduceDifferentKeys(t *testing.T) {
	rc := &RuleConfig{Name: "swarm-alert", ID: "aaaa", Identifiers: []string{"hive_id"}}
	m1 := metric.New("hive_metrics", map[string]string{"hive_id": "hive-1"}, nil, fixedTime)
	m2 := metric.New("hive_metrics", map[string]string{"hive_id": "hive-2"}, nil, fixedTime)

	if firingKey(rc, m1) == firingKey(rc, m2) {
		t.Error("different identifier values should produce different firing keys")
	}
}

func TestInterpolateMessage(t *testing.T) {
	m := metric.New(
		"hive_metrics",
		map[string]string{"hive_id": "hive-1"},
		map[string]interface{}{"temperature": 36.5},
		fixedTime,
	)

	got := interpolateMessage("Hive {hive_id} temperature is {temperature}, unknown: {missing}", m)
	want := "Hive hive-1 temperature is 36.5, unknown: "
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
