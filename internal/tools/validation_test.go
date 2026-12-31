package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

// schemaArguments returns the smallest argument map that satisfies every
// required top-level property in the supplied schema.
func schemaArguments(schema map[string]any) map[string]any {
	args := map[string]any{}
	properties, _ := schema["properties"].(map[string]any)
	for _, required := range schemaRequired(schema) {
		property, _ := properties[required].(map[string]any)
		args[required] = schemaValidValue(property)
	}
	return args
}

func schemaRequired(schema map[string]any) []string {
	switch required := schema["required"].(type) {
	case []string:
		return required
	case []any:
		out := make([]string, 0, len(required))
		for _, item := range required {
			if name, ok := item.(string); ok {
				out = append(out, name)
			}
		}
		return out
	default:
		return nil
	}
}

func schemaValidValue(property map[string]any) any {
	if values, ok := property["enum"].([]string); ok && len(values) > 0 {
		return values[0]
	}
	switch kind := property["type"].(type) {
	case string:
		switch kind {
		case "string":
			return "x"
		case "integer", "number":
			minimum, hasMinimum := schemaInt(property["minimum"])
			if hasMinimum && minimum > 1 {
				return float64(minimum)
			}
			return float64(1)
		case "boolean":
			return true
		case "array":
			return []any{}
		case "object":
			return map[string]any{}
		default:
			return "x"
		}
	case []string:
		for _, name := range kind {
			if name == "string" {
				return "x"
			}
		}
		for _, name := range kind {
			if name == "array" {
				return []any{}
			}
		}
		return "x"
	default:
		return "x"
	}
}

func schemaInt(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case float64:
		return int(number), true
	default:
		return 0, false
	}
}

// schemaWrongValue returns a value that cannot satisfy any advertised type.
func schemaWrongValue(property map[string]any) any {
	types := map[string]bool{}
	switch kind := property["type"].(type) {
	case string:
		types[kind] = true
	case []string:
		for _, name := range kind {
			types[name] = true
		}
	}
	switch {
	case types["string"] && (types["array"] || types["object"]):
		return float64(1)
	case types["object"]:
		return "not-an-object"
	case types["array"]:
		return "not-an-array"
	case types["string"]:
		return float64(1)
	case types["integer"], types["number"]:
		return "not-a-number"
	case types["boolean"]:
		return "not-a-bool"
	default:
		return map[string]any{"wrong": true}
	}
}

func schemaPropertyNames(properties map[string]any) []string {
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestRegisteredToolsRejectWrongArgumentTypesAndEnums(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, &fakeSwitcher{project: Project{Indexer: fakeIndexer{}}}, Policy{})
	enumTools := 0
	for _, tool := range list {
		t.Run(tool.Name, func(t *testing.T) {
			properties, _ := tool.InputSchema["properties"].(map[string]any)
			names := schemaPropertyNames(properties)
			if len(names) == 0 {
				t.Fatalf("%s advertises no properties to validate", tool.Name)
			}

			parameter := names[0]
			property, _ := properties[parameter].(map[string]any)
			args := schemaArguments(tool.InputSchema)
			if err := mcp.ValidateArguments(tool.InputSchema, args); err != nil {
				t.Fatalf("%s rejected its minimal required arguments: %v", tool.Name, err)
			}
			args[parameter] = schemaWrongValue(property)
			err := mcp.ValidateArguments(tool.InputSchema, args)
			if err == nil {
				t.Fatalf("%s accepted wrong type for %q: %v", tool.Name, parameter, args)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("%q", parameter)) {
				t.Fatalf("%s type error %q does not name %q", tool.Name, err, parameter)
			}

			for _, name := range names {
				candidate, _ := properties[name].(map[string]any)
				values, ok := candidate["enum"].([]string)
				if !ok || len(values) == 0 {
					continue
				}
				args = schemaArguments(tool.InputSchema)
				args[name] = "__invalid_enum__"
				err = mcp.ValidateArguments(tool.InputSchema, args)
				if err == nil {
					t.Fatalf("%s accepted bad enum for %q: %v", tool.Name, name, args)
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) || !strings.Contains(err.Error(), "one of") {
					t.Fatalf("%s enum error %q does not name %q and allowed values", tool.Name, err, name)
				}
				enumTools++
			}
		})
	}
	if enumTools == 0 {
		t.Fatal("no registered tool enum was exercised")
	}
}

func TestRegisteredToolsAcceptLegacyAliases(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, &fakeSwitcher{project: Project{Indexer: fakeIndexer{}}}, Policy{})
	cases := []struct {
		property string
		alias    string
		value    any
	}{
		{property: "symbol_id", alias: "symbol", value: "x"},
		{property: "symbol_id", alias: "query", value: "x"},
		{property: "symbol_id", alias: "id", value: "x"},
		{property: "symbol_ids", alias: "ids", value: []any{"x"}},
		{property: "package", alias: "pkg", value: "x"},
		{property: "package", alias: "pkg_path", value: "x"},
		{property: "package_prefix", alias: "package", value: "x"},
		{property: "package_prefix", alias: "pkg", value: "x"},
		{property: "package_prefix", alias: "root", value: "x"},
		{property: "module", alias: "mod", value: "x"},
		{property: "module", alias: "module_name", value: "x"},
	}
	tested := map[string]bool{}
	for _, tool := range list {
		properties, _ := tool.InputSchema["properties"].(map[string]any)
		for _, tc := range cases {
			if _, ok := properties[tc.property]; !ok {
				continue
			}
			args := schemaArguments(tool.InputSchema)
			delete(args, tc.property)
			args[tc.alias] = tc.value
			if err := mcp.ValidateArguments(tool.InputSchema, args); err != nil {
				t.Fatalf("%s rejected legacy alias %q for %q: %v", tool.Name, tc.alias, tc.property, err)
			}
			tested[tc.property] = true
		}
	}
	for _, tc := range cases {
		if !tested[tc.property] {
			t.Fatalf("no registered tool advertises %q, alias check for %q did not run", tc.property, tc.alias)
		}
	}
}

func TestRegisteredToolsEnforceDocumentedIntegerBounds(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, &fakeSwitcher{project: Project{Indexer: fakeIndexer{}}}, Policy{})
	tools := make(map[string]mcp.Tool, len(list))
	for _, tool := range list {
		tools[tool.Name] = tool
	}
	valid := []struct {
		name string
		tool string
		args map[string]any
	}{
		{
			name: "change impact lower bounds", tool: "get_change_impact",
			args: map[string]any{"depth": float64(1), "caller_limit": float64(1), "limit": float64(1), "offset": float64(0)},
		},
		{name: "search symbols max limit", tool: "search_symbols", args: map[string]any{"query": "x", "limit": float64(100)}},
		{name: "effects max depth", tool: "get_effects", args: map[string]any{"symbol_id": "x", "depth": float64(20)}},
		{name: "symbol cycles max limit", tool: "get_symbol_cycles", args: map[string]any{"limit": float64(200)}},
	}
	for _, tc := range valid {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			tool, ok := tools[tc.tool]
			if !ok {
				t.Fatalf("%s not registered", tc.tool)
			}
			if err := mcp.ValidateArguments(tool.InputSchema, tc.args); err != nil {
				t.Fatalf("%s rejected %v: %v", tc.tool, tc.args, err)
			}
		})
	}

	invalid := []struct {
		name      string
		tool      string
		args      map[string]any
		wantParam string
		wantBound string
	}{
		{
			name: "change impact negative depth", tool: "get_change_impact",
			args: map[string]any{"depth": float64(-1)}, wantParam: `"depth"`, wantBound: ">= 1",
		},
		{
			name: "change impact negative caller_limit", tool: "get_change_impact",
			args: map[string]any{"caller_limit": float64(-1)}, wantParam: `"caller_limit"`, wantBound: ">= 1",
		},
		{
			name: "change impact negative limit", tool: "get_change_impact",
			args: map[string]any{"limit": float64(-1)}, wantParam: `"limit"`, wantBound: ">= 1",
		},
		{
			name: "change impact negative offset", tool: "get_change_impact",
			args: map[string]any{"offset": float64(-1)}, wantParam: `"offset"`, wantBound: ">= 0",
		},
		{
			name: "search symbols limit above max", tool: "search_symbols",
			args: map[string]any{"query": "x", "limit": float64(101)}, wantParam: `"limit"`, wantBound: "<= 100",
		},
		{
			name: "effects depth above max", tool: "get_effects",
			args: map[string]any{"symbol_id": "x", "depth": float64(21)}, wantParam: `"depth"`, wantBound: "<= 20",
		},
		{
			name: "symbol cycles limit above max", tool: "get_symbol_cycles",
			args: map[string]any{"limit": float64(201)}, wantParam: `"limit"`, wantBound: "<= 200",
		},
	}
	for _, tc := range invalid {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			tool, ok := tools[tc.tool]
			if !ok {
				t.Fatalf("%s not registered", tc.tool)
			}
			err := mcp.ValidateArguments(tool.InputSchema, tc.args)
			if err == nil {
				t.Fatalf("%s accepted out-of-range arguments %v", tc.tool, tc.args)
			}
			for _, want := range []string{tc.wantParam, tc.wantBound} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("%s error %q does not contain %q", tc.tool, err, want)
				}
			}
		})
	}
}

func runValidatedTool(tool mcp.Tool, args map[string]any) (string, bool) {
	if err := mcp.ValidateArguments(tool.InputSchema, args); err != nil {
		return err.Error(), true
	}
	return tool.Run(context.Background(), args)
}

func TestHotspotsCombinedInvalidArgumentsReportEveryParameter(t *testing.T) {
	tool := toolMap(t, handlerIndex(t))["get_hotspots"]
	text, failed := runValidatedTool(tool, map[string]any{
		"limit": "abc", "limt": 2, "target": 5, "untested_only": "yes",
	})
	if !failed {
		t.Fatalf("combined invalid call succeeded: %s", text)
	}
	for _, parameter := range []string{`"limit"`, `"limt"`, `"target"`, `"untested_only"`} {
		if !strings.Contains(text, parameter) {
			t.Fatalf("combined error %q does not name %s", text, parameter)
		}
	}
}

func TestArgumentValidationRegressionRows(t *testing.T) {
	idx := handlerIndex(t)
	tools := toolMap(t, idx)
	cases := []struct {
		name      string
		tool      string
		args      map[string]any
		wantParam string
		wantText  string
	}{
		{
			name: "hotspots wrong limit type", tool: "get_hotspots",
			args: map[string]any{"limit": "abc"}, wantParam: `"limit"`, wantText: "integer",
		},
		{
			name: "hotspots unknown key", tool: "get_hotspots",
			args: map[string]any{"limt": 2}, wantParam: `"limt"`, wantText: "unknown parameter",
		},
		{
			name: "hotspots wrong target type", tool: "get_hotspots",
			args: map[string]any{"target": 5}, wantParam: `"target"`, wantText: "string",
		},
		{
			name: "hotspots wrong bool type", tool: "get_hotspots",
			args: map[string]any{"untested_only": "yes"}, wantParam: `"untested_only"`, wantText: "boolean",
		},
		{
			name: "call graph bad enum", tool: "get_call_graph",
			args: map[string]any{"symbol_id": "Normal", "direction": "sideways"}, wantParam: `"direction"`, wantText: "one of",
		},
		{
			name: "call graph bad enum case", tool: "get_call_graph",
			args: map[string]any{"symbol_id": "Normal", "direction": "UP"}, wantParam: `"direction"`, wantText: "one of",
		},
		{
			name: "call graph wrong depth type", tool: "get_call_graph",
			args: map[string]any{"symbol_id": "Normal", "depth": "deep"}, wantParam: `"depth"`, wantText: "integer",
		},
		{
			name: "dependency graph bad enum", tool: "get_dependency_graph",
			args: map[string]any{"direction": "sideways"}, wantParam: `"direction"`, wantText: "one of",
		},
		{
			name: "dependency graph negative depth", tool: "get_dependency_graph",
			args: map[string]any{"direction": "out", "depth": float64(-1)}, wantParam: `"depth"`, wantText: ">=",
		},
		{
			name: "summary coverage unknown module", tool: "get_summary_coverage",
			args: map[string]any{"module": "does-not-exist"}, wantParam: "module", wantText: "available:",
		},
		{
			name: "list stale unknown status key", tool: "list_stale_summaries",
			args: map[string]any{"status": "bogus"}, wantParam: `"status"`, wantText: "unknown parameter",
		},
		{
			name: "list stale bad state enum", tool: "list_stale_summaries",
			args: map[string]any{"state": "bogus"}, wantParam: `"state"`, wantText: "one of",
		},
		{
			name: "lookup empty query", tool: "lookup_symbol",
			args: map[string]any{"query": "", "symbol_id": ""}, wantParam: "symbol_id", wantText: "non-empty",
		},
		{
			name: "lookup missing query", tool: "lookup_symbol",
			args: map[string]any{}, wantParam: `"symbol_id"`, wantText: "required",
		},
		{
			name: "hotspots unknown module", tool: "get_hotspots",
			args: map[string]any{"module": "does-not-exist"}, wantParam: "module", wantText: "available:",
		},
		{
			name: "dead code unknown module", tool: "get_dead_code",
			args: map[string]any{"module": "does-not-exist"}, wantParam: "module", wantText: "available:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool, ok := tools[tc.tool]
			if !ok {
				t.Fatalf("%s not registered", tc.tool)
			}
			text, failed := runValidatedTool(tool, tc.args)
			if !failed {
				t.Fatalf("%s accepted %v: %s", tc.tool, tc.args, text)
			}
			if !strings.Contains(text, tc.wantParam) || !strings.Contains(text, tc.wantText) {
				t.Fatalf("%s error = %q, want %s and %q", tc.tool, text, tc.wantParam, tc.wantText)
			}
		})
	}
}
