// Package match interprets event patterns and TOML conditions.
package match

import (
	"encoding/json"
	"fmt"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/Aether-Runtime/wireway/event"
)

func Type(pattern, kind string) bool {
	a, b := strings.Split(pattern, "."), strings.Split(kind, ".")
	for i, p := range a {
		if i >= len(b) {
			return false
		}
		if p == "*" {
			if i == len(a)-1 {
				return true
			}
			continue
		}
		if b[i] != p {
			return false
		}
	}
	return len(a) == len(b)
}

var hook = regexp.MustCompile(`^webhook\.[a-z0-9][a-z0-9-]{0,62}$`)

func Types(on string) []string {
	if on == "schedule" {
		return []string{"schedule.fired"}
	}
	if hook.MatchString(on) {
		return []string{"webhook.*"}
	}
	var out []string
	for k := range event.Catalog {
		if Type(on, k) {
			out = append(out, k)
		}
	}
	return out
}

func Parse(s string) any {
	var parsed map[string]any
	if !strings.ContainsAny(s, "\n\r") && toml.Unmarshal([]byte("v="+s), &parsed) == nil {
		return parsed["v"]
	}
	return s
}

func Validate(condition any) error {
	switch value := condition.(type) {
	case []any:
		if len(value) == 0 {
			return fmt.Errorf("empty condition list")
		}
		for _, item := range value {
			if err := Validate(item); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		return validateOperator(value)
	case string, int, int64, float64, json.Number, bool:
		return nil
	}
	return fmt.Errorf("invalid condition %v", condition)
}

func validateOperator(operator map[string]any) error {
	if len(operator) == 0 {
		return fmt.Errorf("empty matching operator")
	}
	for key, val := range operator {
		switch key {
		case "is":
			if val != "me" {
				return fmt.Errorf("invalid condition %v", operator)
			}
		case "not":
			if err := Validate(val); err != nil {
				return err
			}
		case "glob":
			glob, ok := val.(string)
			if !ok {
				return fmt.Errorf("invalid condition %v", operator)
			}
			if _, err := path.Match(glob, ""); err != nil {
				return err
			}
		case "contains", "prefix":
			s, ok := val.(string)
			if !ok || s == "" {
				return fmt.Errorf("%s requires a non-empty string", key)
			}
		case "regex":
			pattern, ok := val.(string)
			if !ok || pattern == "" {
				return fmt.Errorf("regex requires a non-empty string")
			}
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("invalid regex: %w", err)
			}
		default:
			return fmt.Errorf("invalid condition %v", operator)
		}
	}
	return nil
}

func holds(field, condition any, identity string) bool {
	switch value := condition.(type) {
	case []any:
		return slices.ContainsFunc(value, func(option any) bool {
			return holds(field, option, identity)
		})
	case map[string]any:
		if len(value) > 1 {
			for k, v := range value {
				if !holds(field, map[string]any{k: v}, identity) {
					return false
				}
			}
			return true
		}
		if inner, ok := value["not"]; ok {
			return !holds(field, inner, identity)
		}
		if value["is"] == "me" {
			return identity != "" && field == identity
		}
	}
	if values, ok := field.([]any); ok {
		return slices.ContainsFunc(values, func(item any) bool {
			return holds(item, condition, identity)
		})
	}
	return matchesScalar(field, condition)
}

func matchesScalar(field, condition any) bool {
	if field == nil {
		return false
	}
	if operator, ok := condition.(map[string]any); ok {
		text, isString := field.(string)
		if !isString {
			return false
		}
		if pattern, ok := operator["glob"].(string); ok {
			matched, _ := path.Match(pattern, text)
			return matched
		}
		if sub, ok := operator["contains"].(string); ok {
			return strings.Contains(text, sub)
		}
		if pref, ok := operator["prefix"].(string); ok {
			return strings.HasPrefix(text, pref)
		}
		if pattern, ok := operator["regex"].(string); ok {
			matched, _ := regexp.MatchString(pattern, text)
			return matched
		}
		return false
	}
	switch condition.(type) {
	case int, int64, float64, json.Number:
		left, leftOK := number(field)
		right, rightOK := number(condition)
		return leftOK && rightOK && left.Cmp(right) == 0
	case string, bool:
		return field == condition
	}
	return false
}

func number(value any) (*big.Rat, bool) {
	switch value.(type) {
	case int, int64, float64, json.Number:
		return new(big.Rat).SetString(fmt.Sprint(value))
	}
	return nil, false
}

func Filters(e event.Event, conditions map[string]any, identity string) bool {
	if e.Actor.Self {
		return false
	}
	for k, c := range conditions {
		field, _ := e.Get(k)
		if !holds(field, c, identity) {
			return false
		}
	}
	return true
}

func Trigger(e event.Event, name string, on []string, conditions map[string]any, identity string) bool {
	for _, p := range on {
		ownSchedule := p == "schedule" && e.Type == "schedule.fired" && e.Data["trigger"] == name
		if ownSchedule || Type(p, e.Type) {
			return Filters(e, conditions, identity)
		}
	}
	return false
}
