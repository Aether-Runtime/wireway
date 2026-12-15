package match

import (
	"encoding/json"
	"testing"

	"github.com/Aether-Runtime/wireway/event"
)

func TestFilterOperators(t *testing.T) {
	e := event.Event{Data: event.Data{"labels": []any{"feature/1", "bug"}, "n": float64(2)}}
	for expression, want := range map[string]bool{`{glob="feature/*"}`: true, `{not={glob="feature/*"}}`: false, `["no","bug"]`: true, `"feature"`: false} {
		v := Parse(expression)
		if err := Validate(v); err != nil {
			t.Fatal(err)
		}
		if Filters(e, map[string]any{"labels": v}, "") != want {
			t.Error(expression)
		}
	}
	if !Filters(e, map[string]any{"n": Parse("2")}, "") || Filters(e, map[string]any{"n": "2"}, "") {
		t.Fatal("scalar mismatch")
	}
	if Type("github.*.closed", "github.closed") || !Type("github.*.closed", "github.issue.closed") {
		t.Fatal("wildcard")
	}
}

func TestNumericFilters(t *testing.T) {
	tests := []struct {
		field     json.Number
		condition any
		want      bool
	}{
		{"2.00", int64(2), true},
		{"2e0", 2, true},
		{"0.25", 0.25, true},
		{"2", "2", false},
		{"9007199254740993", int64(9007199254740992), false},
		{"9007199254740993", json.Number("9007199254740993"), true},
		{"9007199254740993.125", json.Number("9007199254740993.25"), false},
	}
	for _, test := range tests {
		if matchesScalar(test.field, test.condition) != test.want {
			t.Errorf("field %s, condition %#v, expected %v", test.field, test.condition, test.want)
		}
	}
}
