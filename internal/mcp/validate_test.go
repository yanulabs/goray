package mcp

import (
	"strings"
	"testing"
)

func TestValidateArgumentsAcceptsValidValues(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":   map[string]any{"type": "string"},
			"count":  map[string]any{"type": "integer", "minimum": 1, "maximum": 10},
			"ratio":  map[string]any{"type": "number"},
			"flag":   map[string]any{"type": "boolean"},
			"tags":   map[string]any{"type": "array", "maxItems": 2, "items": map[string]any{"type": "string"}},
			"mode":   map[string]any{"type": "string", "enum": []string{"fast", "slow"}},
			"opaque": map[string]any{"type": "object"},
		},
		"required": []string{"name"},
	}
	cases := []map[string]any{
		{"name": "x"},
		{"name": "x", "count": float64(2), "ratio": 1.5, "flag": true, "tags": []any{"a", "b"}, "mode": "fast", "opaque": map[string]any{"anything": 1}},
		{"name": "x", "count": 3},
	}
	for i, args := range cases {
		if err := ValidateArguments(schema, args); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}

func TestValidateArgumentsRejectsInvalidValues(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":  map[string]any{"type": "string"},
			"count": map[string]any{"type": "integer", "minimum": 1, "maximum": 10},
			"ratio": map[string]any{"type": "number"},
			"flag":  map[string]any{"type": "boolean"},
			"tags":  map[string]any{"type": "array", "maxItems": 2, "items": map[string]any{"type": "string"}},
			"mode":  map[string]any{"type": "string", "enum": []string{"fast", "slow"}},
			"nested": map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		"required": []string{"name"},
	}
	cases := []struct {
		name string
		args map[string]any
		want []string
	}{
		{name: "missing required", args: map[string]any{}, want: []string{`"name"`, "required"}},
		{name: "wrong string type", args: map[string]any{"name": 1.0}, want: []string{`"name"`, "string", "number"}},
		{name: "wrong integer string", args: map[string]any{"name": "x", "count": "2"}, want: []string{`"count"`, "integer"}},
		{name: "fractional integer", args: map[string]any{"name": "x", "count": 2.5}, want: []string{`"count"`, "integer"}},
		{name: "below minimum", args: map[string]any{"name": "x", "count": float64(0)}, want: []string{`"count"`, ">=", "1"}},
		{name: "above maximum", args: map[string]any{"name": "x", "count": float64(11)}, want: []string{`"count"`, "<=", "10"}},
		{name: "wrong number", args: map[string]any{"name": "x", "ratio": "1.5"}, want: []string{`"ratio"`, "number"}},
		{name: "wrong bool", args: map[string]any{"name": "x", "flag": "yes"}, want: []string{`"flag"`, "boolean"}},
		{name: "wrong array", args: map[string]any{"name": "x", "tags": "a"}, want: []string{`"tags"`, "array"}},
		{name: "wrong array item", args: map[string]any{"name": "x", "tags": []any{"a", 2}}, want: []string{`"tags[1]"`, "string"}},
		{name: "too many items", args: map[string]any{"name": "x", "tags": []any{"a", "b", "c"}}, want: []string{`"tags"`, "at most 2"}},
		{name: "bad enum", args: map[string]any{"name": "x", "mode": "sideways"}, want: []string{`"mode"`, "one of", "fast", "slow"}},
		{name: "unknown key", args: map[string]any{"name": "x", "limt": 2}, want: []string{`"limt"`, "unknown parameter"}},
		{name: "nested missing required", args: map[string]any{"name": "x", "nested": map[string]any{}}, want: []string{`"id"`, "required"}},
		{name: "nested unknown key", args: map[string]any{"name": "x", "nested": map[string]any{"id": "1", "extra": true}}, want: []string{`"extra"`, "unknown parameter"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateArguments(schema, tc.args)
			if err == nil {
				t.Fatalf("expected error for %v", tc.args)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestValidateArgumentsSupportsLegacyAliases(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"symbol_id":      map[string]any{"type": "string"},
			"symbol_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"package":        map[string]any{"type": "string"},
			"package_prefix": map[string]any{"type": "string"},
			"module":         map[string]any{"type": "string"},
		},
		"required": []string{"symbol_id"},
	}
	valid := []map[string]any{
		{"symbol_id": "x"},
		{"symbol": "x"},
		{"query": "x"},
		{"id": "x"},
		{"symbol": "x", "ids": []any{"y"}},
		{"symbol": "x", "pkg": "p"},
		{"symbol": "x", "pkg_path": "p", "package_prefix": "q"},
		{"symbol": "x", "mod": "m"},
		{"symbol": "x", "module_name": "m"},
	}
	for i, args := range valid {
		if err := ValidateArguments(schema, args); err != nil {
			t.Fatalf("valid alias case %d (%v): %v", i, args, err)
		}
	}

	err := ValidateArguments(schema, map[string]any{"query": 2})
	if err == nil || !strings.Contains(err.Error(), `"query"`) || !strings.Contains(err.Error(), "string") {
		t.Fatalf("wrong-typed alias error = %v", err)
	}
}

func TestValidateArgumentsSupportsQueryAliases(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string"},
		},
		"required": []string{"query"},
	}
	for _, alias := range []string{"query", "symbol_id", "symbol", "id"} {
		t.Run("accept "+alias, func(t *testing.T) {
			if err := ValidateArguments(schema, map[string]any{alias: "x"}); err != nil {
				t.Fatalf("alias %q rejected: %v", alias, err)
			}
		})
	}
	for _, alias := range []string{"query", "symbol_id", "symbol", "id"} {
		t.Run("reject wrong type "+alias, func(t *testing.T) {
			err := ValidateArguments(schema, map[string]any{alias: 2})
			if err == nil || !strings.Contains(err.Error(), `"`+alias+`"`) || !strings.Contains(err.Error(), "string") {
				t.Fatalf("wrong-typed alias %q error = %v", alias, err)
			}
		})
	}
}

func TestValidateArgumentsAdditionalProperties(t *testing.T) {
	closed := map[string]any{
		"type":       "object",
		"properties": map[string]any{"name": map[string]any{"type": "string"}},
	}
	if err := ValidateArguments(closed, map[string]any{"name": "x", "extra": true}); err == nil {
		t.Fatal("closed object accepted an unknown key")
	}

	open := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"name": map[string]any{"type": "string"}},
		"additionalProperties": true,
	}
	if err := ValidateArguments(open, map[string]any{"name": "x", "extra": true}); err != nil {
		t.Fatalf("open object rejected an extra key: %v", err)
	}

	typed := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"name": map[string]any{"type": "string"}},
		"additionalProperties": map[string]any{"type": "integer"},
	}
	if err := ValidateArguments(typed, map[string]any{"name": "x", "extra": 2}); err != nil {
		t.Fatalf("typed additional properties rejected a valid value: %v", err)
	}
	if err := ValidateArguments(typed, map[string]any{"name": "x", "extra": "two"}); err == nil || !strings.Contains(err.Error(), `"extra"`) {
		t.Fatalf("typed additional properties error = %v", err)
	}

	opaque := map[string]any{"type": "object"}
	if err := ValidateArguments(opaque, map[string]any{"anything": 1}); err != nil {
		t.Fatalf("opaque object rejected a member: %v", err)
	}
}

func TestValidateArgumentsStringOrArray(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"packages": map[string]any{
				"type":  []string{"string", "array"},
				"items": map[string]any{"type": "string"},
			},
		},
	}
	for _, args := range []map[string]any{
		{"packages": "./..."},
		{"packages": []any{"./a", "./b"}},
	} {
		if err := ValidateArguments(schema, args); err != nil {
			t.Fatalf("valid value %v: %v", args, err)
		}
	}
	if err := ValidateArguments(schema, map[string]any{"packages": []any{1}}); err == nil {
		t.Fatal("array of numbers accepted")
	}
	if err := ValidateArguments(schema, map[string]any{"packages": 1}); err == nil {
		t.Fatal("number accepted")
	}
}
