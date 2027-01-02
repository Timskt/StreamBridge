package config

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAppearanceConditionGroupSnapshotAndEncoding(t *testing.T) {
	const authored = `id: cooler
mode: variable
variable:
  all:
    - {key: "camera:online", operator: eq, value: "true"}
    - any:
        - {key: "business:温度", operator: ge, value: "40"}
        - {key: "business:湿度", operator: gt, value: "80"}
    - not: {key: "business:温度", operator: gt, value: "100"}`
	var rule AppearanceRule
	if err := yaml.Unmarshal([]byte(authored), &rule); err != nil {
		t.Fatal(err)
	}
	plan := appearanceTestPlan(t, rule)
	wantKeys := []string{"business:温度", "business:湿度", "camera:online"}
	if !slices.Equal(plan.VariableKeys(), wantKeys) || !reflect.DeepEqual(plan.Rule, rule) {
		t.Fatalf("unexpected references or snapshot: %q, %+v", plan.VariableKeys(), plan.Rule)
	}
	off := &AppearanceRule{ID: "off", Mode: "variable", Variable: &AppearanceCondition{Not: &AppearanceCondition{Key: "web:off", Operator: "exists"}}}
	cfg := Config{Filters: []Filter{{ID: "cooler", Appearance: &rule, Layers: []FilterLayer{{Type: "text", Disabled: true, Appearance: off}}}}}
	keys := cfg.AppearanceVariableKeys()
	if len(keys) != len(wantKeys) {
		t.Fatalf("wrong number of dependencies: %v", keys)
	}
	for _, key := range wantKeys {
		if _, ok := keys[key]; !ok {
			t.Fatalf("missing key: %q", key)
		}
	}
	for _, codec := range []struct {
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{{yaml.Marshal, yaml.Unmarshal}, {json.Marshal, json.Unmarshal}} {
		data, err := codec.marshal(plan.Rule)
		if err != nil {
			t.Fatal(err)
		}
		var decoded AppearanceRule
		if err := codec.unmarshal(data, &decoded); err != nil || !reflect.DeepEqual(decoded, rule) {
			t.Fatalf("round-trip failed: %v", err)
		}
	}
	rule.Variable.All[0].Key = "web:offline"
	rule.Variable.All[1].Any[0].Value = "99"
	rule.Variable.All[2].Not.Value = "30"
	if plan.Rule.Variable.All[0].Key != "camera:online" || plan.Rule.Variable.All[1].Any[0].Value != "40" || plan.Rule.Variable.All[2].Not.Value != "100" {
		t.Fatal("compiled plan retained caller-owned children")
	}
	values := map[string][]byte{"camera:online": []byte("true"), "business:温度": []byte("40")}
	if !plan.MatchesVariables(func(key string) []byte { return values[key] }) {
		t.Fatal("compiled plan changed when draft was edited")
	}
}

func TestAppearanceConditionGroupThreeValuedLogic(t *testing.T) {
	first := AppearanceCondition{Key: "business:load", Operator: "gt", Value: "9007199254740992"}
	second := AppearanceCondition{Key: "web:alert", Operator: "eq", Value: "true"}
	for _, tc := range []struct {
		load, alert              string
		all, any, notAll, notAny bool
	}{
		{"9007199254740993", "true", true, true, false, false},
		{"9007199254740993", "false", false, true, true, false},
		{"9007199254740992", "true", false, true, true, false},
		{"9007199254740992", "false", false, false, true, true},
		{"", "true", false, true, false, false},
		{"0", "", false, false, true, false},
		{"", "false", false, false, true, false},
		{"", "", false, false, false, false},
	} {
		conditions := []AppearanceCondition{first, second}
		all := AppearanceCondition{All: conditions}
		anyOf := AppearanceCondition{Any: conditions}
		for i, condition := range []AppearanceCondition{all, anyOf, {Not: &all}, {Not: &anyOf}} {
			plan := appearanceTestPlan(t, AppearanceRule{ID: "alert", Mode: "variable", Variable: &condition})
			got := plan.MatchesVariables(func(key string) []byte {
				if key == first.Key {
					return []byte(tc.load)
				}
				return []byte(tc.alert)
			})
			if got != []bool{tc.all, tc.any, tc.notAll, tc.notAny}[i] {
				t.Fatalf("group %d on %q / %q = %v", i, tc.load, tc.alert, got)
			}
		}
	}
	for _, leaf := range []AppearanceCondition{first, second, {Key: first.Key, Operator: "exists"}} {
		negated := AppearanceCondition{Not: &leaf}
		plan := appearanceTestPlan(t, AppearanceRule{ID: "unknown", Mode: "variable", Variable: &negated})
		invalid := []string{"", "{", strings.Repeat(" ", 4096) + "1", string([]byte{34, 255, 34}), "null", "{}", "[]"}
		if leaf.Operator == "gt" {
			invalid = append(invalid, `"3"`, "false", "1e900")
		}
		for _, value := range invalid {
			if plan.MatchesVariables(func(string) []byte { return []byte(value) }) {
				t.Fatalf("negating %q admitted an unknown or present value %.24q", leaf.Operator, value)
			}
		}
		if plan.MatchesVariable([]byte("false")) || plan.MatchesVariables(nil) {
			t.Fatal("group accepted unbound scalar input")
		}
	}
}

func TestAppearanceConditionGroupLimits(t *testing.T) {
	leaf := AppearanceCondition{Key: "business:ready", Operator: "exists"}
	children := slices.Repeat([]AppearanceCondition{leaf}, 15)
	valid := AppearanceCondition{All: children}
	nested := leaf
	for range 3 {
		copy := nested
		nested = AppearanceCondition{Not: &copy}
	}
	for _, condition := range []AppearanceCondition{valid, nested} {
		appearanceTestPlan(t, AppearanceRule{ID: "x", Mode: "variable", Variable: &condition})
	}
	cyclic := new(AppearanceCondition)
	cyclic.Not = cyclic
	for _, condition := range []AppearanceCondition{
		{Any: []AppearanceCondition{}}, {All: []AppearanceCondition{}}, {All: append(children, leaf)},
		{Not: &nested}, *cyclic, {All: children, Any: children}, {Any: children, Not: &leaf},
		{All: children, Key: leaf.Key}, {Any: children, Operator: leaf.Operator}, {Not: &leaf, Value: "x"},
		{Any: []AppearanceCondition{leaf, {Key: "foreign:x", Operator: "exists"}}}, {Not: &AppearanceCondition{}},
	} {
		if _, err := CompileAppearance(AppearanceRule{ID: "x", Mode: "variable", Variable: &condition}); err == nil {
			t.Error("accepted an oversized, mixed or malformed group")
		}
	}
}

func BenchmarkAppearanceGroup(b *testing.B) {
	leaf := AppearanceCondition{Key: "business:online", Operator: "exists"}
	plan, err := CompileAppearance(AppearanceRule{ID: "condition", Mode: "variable", Variable: &AppearanceCondition{All: slices.Repeat([]AppearanceCondition{leaf}, 15)}})
	if err != nil {
		b.Fatal(err)
	}
	value := []byte("true")
	lookup := func(string) []byte { return value }
	b.ReportAllocs()
	for b.Loop() {
		if !plan.MatchesVariables(lookup) {
			b.Fatal("condition did not match")
		}
	}
}
