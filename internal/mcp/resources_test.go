package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func stubResourceTool(name string) Tool {
	return Tool{
		Name:        name,
		Description: "stub " + name,
		InputSchema: map[string]any{"type": "object"},
		Annotations: &ToolAnnotations{ReadOnlyHint: true},
		Run: func(_ context.Context, args map[string]any) (string, bool) {
			rendered, _ := json.Marshal(args)
			return name + ":" + string(rendered), false
		},
	}
}

func serveResourceRequests(t *testing.T, tools []Tool, lines []string) map[string]map[string]json.RawMessage {
	t.Helper()
	return serveResourceRequestsWithDisabled(t, tools, nil, lines)
}

func serveResourceRequestsWithDisabled(t *testing.T, tools []Tool, disabled []string, lines []string) map[string]map[string]json.RawMessage {
	t.Helper()
	input := strings.Join(append([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	}, lines...), "\n")
	var out strings.Builder
	srv := NewServer(strings.NewReader(input), &out, tools)
	srv.SetDisabledTools(disabled)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	return decodeResponses(t, out.String())
}

func TestResourcesAndPromptsProtocol(t *testing.T) {
	responses := serveResourceRequests(t,
		[]Tool{stubResourceTool("get_codebase_map"), stubResourceTool("get_module_overview")},
		[]string{
			`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"resources/templates/list"}`,
			`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"goray://map?format=json&root_dir=/tmp/x"}}`,
			`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"goray://module/internal/index?detail=full"}}`,
			`{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"uri":"goray://nope"}}`,
			`{"jsonrpc":"2.0","id":7,"method":"prompts/list"}`,
			`{"jsonrpc":"2.0","id":8,"method":"prompts/get","params":{"name":"architecture-audit"}}`,
			`{"jsonrpc":"2.0","id":9,"method":"prompts/get","params":{"name":"review-change-impact","arguments":{"base_ref":"main"}}}`,
			`{"jsonrpc":"2.0","id":10,"method":"prompts/get","params":{"name":"nope"}}`,
			`{"jsonrpc":"2.0","id":11,"method":"shutdown"}`,
		})

	init := resultOf(t, responses["1"])
	caps := init["capabilities"].(map[string]any)
	if _, ok := caps["resources"]; !ok {
		t.Fatalf("capabilities missing resources: %v", caps)
	}
	if _, ok := caps["prompts"]; !ok {
		t.Fatalf("capabilities missing prompts: %v", caps)
	}

	resources := resultOf(t, responses["2"])["resources"].([]any)
	if len(resources) != 1 || resources[0].(map[string]any)["uri"] != "goray://map" {
		t.Fatalf("resources/list = %v", resources)
	}
	templates := resultOf(t, responses["3"])["resourceTemplates"].([]any)
	if len(templates) != 1 || templates[0].(map[string]any)["uriTemplate"] != "goray://module/{module}" {
		t.Fatalf("resources/templates/list = %v", templates)
	}

	mapRead := resultOf(t, responses["4"])["contents"].([]any)[0].(map[string]any)
	if mapRead["uri"] != "goray://map?format=json&root_dir=/tmp/x" || mapRead["mimeType"] != "application/json" {
		t.Fatalf("map contents = %v", mapRead)
	}
	if text, _ := mapRead["text"].(string); !strings.Contains(text, `"root_dir":"/tmp/x"`) || !strings.Contains(text, `"format":"json"`) {
		t.Fatalf("map text = %q, want forwarded query args", text)
	}

	moduleRead := resultOf(t, responses["5"])["contents"].([]any)[0].(map[string]any)
	if text, _ := moduleRead["text"].(string); !strings.Contains(text, `"module":"internal/index"`) || !strings.Contains(text, `"detail":"full"`) {
		t.Fatalf("module text = %q, want module from path + detail", text)
	}
	if moduleRead["mimeType"] != "text/markdown" {
		t.Fatalf("module mime = %v, want text/markdown", moduleRead["mimeType"])
	}

	var notFound map[string]any
	if err := json.Unmarshal(responses["6"]["error"], &notFound); err != nil {
		t.Fatalf("unmarshal error response: %v (%s)", err, responses["6"]["error"])
	}
	if int(notFound["code"].(float64)) != resourceNotFoundCode {
		t.Fatalf("unknown resource error = %v, want code %d", notFound, resourceNotFoundCode)
	}

	prompts := resultOf(t, responses["7"])["prompts"].([]any)
	names := make([]string, 0, len(prompts))
	for _, p := range prompts {
		names = append(names, p.(map[string]any)["name"].(string))
	}
	if !strings.Contains(strings.Join(names, ","), "architecture-audit") || !strings.Contains(strings.Join(names, ","), "review-change-impact") {
		t.Fatalf("prompts/list = %v", names)
	}

	auditText := promptText(t, responses["8"])
	if !strings.Contains(auditText, "get_codebase_map") || !strings.Contains(auditText, "get_architecture_diff") {
		t.Fatalf("architecture-audit prompt = %q", auditText)
	}
	reviewText := promptText(t, responses["9"])
	if !strings.Contains(reviewText, "base_ref=main") {
		t.Fatalf("review-change-impact prompt = %q, want interpolated base_ref", reviewText)
	}

	var unknownPrompt map[string]any
	if err := json.Unmarshal(responses["10"]["error"], &unknownPrompt); err != nil {
		t.Fatalf("unmarshal error response: %v (%s)", err, responses["10"]["error"])
	}
	if int(unknownPrompt["code"].(float64)) != -32602 {
		t.Fatalf("unknown prompt error = %v, want -32602", unknownPrompt)
	}
}

func promptText(t *testing.T, response map[string]json.RawMessage) string {
	t.Helper()
	messages := resultOf(t, response)["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("messages = %v", messages)
	}
	content := messages[0].(map[string]any)["content"].(map[string]any)
	text, _ := content["text"].(string)
	if text == "" {
		t.Fatalf("prompt text empty: %v", content)
	}
	return text
}

func TestResourceReadMissingBackingTool(t *testing.T) {
	responses := serveResourceRequests(t, []Tool{stubResourceTool("get_module_overview")}, []string{
		`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"goray://map"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"shutdown"}`,
	})
	var errResp map[string]any
	if err := json.Unmarshal(responses["2"]["error"], &errResp); err != nil {
		t.Fatalf("response 2 = %v, want error for missing backing tool", responses["2"])
	}
	if int(errResp["code"].(float64)) != resourceNotFoundCode {
		t.Fatalf("missing backing tool error = %v", errResp)
	}
}

func TestResourcesListFiltersDisabledBackingTools(t *testing.T) {
	responses := serveResourceRequestsWithDisabled(t,
		[]Tool{stubResourceTool("get_codebase_map"), stubResourceTool("get_module_overview")},
		[]string{"get_codebase_map"},
		[]string{
			`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"resources/templates/list"}`,
			`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"goray://map"}}`,
			`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`,
		})
	if resources := resultOf(t, responses["2"])["resources"].([]any); len(resources) != 0 {
		t.Fatalf("resources/list advertised disabled backing tool: %v", resources)
	}
	templates := resultOf(t, responses["3"])["resourceTemplates"].([]any)
	if len(templates) != 1 || templates[0].(map[string]any)["uriTemplate"] != "goray://module/{module}" {
		t.Fatalf("resources/templates/list = %v", templates)
	}
	var errResp map[string]any
	if err := json.Unmarshal(responses["4"]["error"], &errResp); err != nil {
		t.Fatalf("disabled resource read = %v, want error", responses["4"])
	}
	if int(errResp["code"].(float64)) != -32602 {
		t.Fatalf("disabled resource read error = %v, want -32602", errResp)
	}

	tools := []Tool{stubResourceTool("get_codebase_map"), stubResourceTool("get_module_overview")}
	responses = serveResourceRequestsWithDisabled(t, tools, []string{"get_module_overview"}, []string{
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/templates/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"shutdown"}`,
	})
	resources := resultOf(t, responses["2"])["resources"].([]any)
	if len(resources) != 1 || resources[0].(map[string]any)["uri"] != "goray://map" {
		t.Fatalf("resources/list = %v", resources)
	}
	if templates := resultOf(t, responses["3"])["resourceTemplates"].([]any); len(templates) != 0 {
		t.Fatalf("resources/templates/list advertised disabled backing tool: %v", templates)
	}
}

func TestResourceReadRejectsUnknownQueryParams(t *testing.T) {
	responses := serveResourceRequests(t,
		[]Tool{stubResourceTool("get_codebase_map"), stubResourceTool("get_module_overview")},
		[]string{
			`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"goray://map?top_modules=5"}}`,
			`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"goray://module/internal/index?typo=1"}}`,
			`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"goray://map?format=json&detail=full&root_dir=/tmp&workspace=true"}}`,
			`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`,
		})
	for _, id := range []string{"2", "3"} {
		var errResp map[string]any
		if err := json.Unmarshal(responses[id]["error"], &errResp); err != nil {
			t.Fatalf("response %s = %v, want error", id, responses[id])
		}
		if int(errResp["code"].(float64)) != -32602 {
			t.Fatalf("response %s error = %v, want -32602", id, errResp)
		}
		message, _ := errResp["message"].(string)
		for _, want := range []string{"unknown query parameter", "format", "detail", "root_dir", "workspace"} {
			if !strings.Contains(message, want) {
				t.Fatalf("response %s message %q missing %q", id, message, want)
			}
		}
	}
	if _, ok := responses["4"]["error"]; ok {
		t.Fatalf("known query parameters failed: %v", responses["4"])
	}
}

func TestParseResourceURI(t *testing.T) {
	for _, test := range []struct {
		uri    string
		tool   string
		module string
		ok     bool
	}{
		{"goray://map", "get_codebase_map", "", true},
		{"goray://map?workspace=true", "get_codebase_map", "", true},
		{"goray://map/extra", "", "", false},
		{"goray://map?top_modules=5", "", "", false},
		{"goray://module/internal/index", "get_module_overview", "internal/index", true},
		{"goray://module/", "", "", false},
		{"goray://module/internal/index?typo=1", "", "", false},
		{"goray://unknown", "", "", false},
		{"https://example.com/map", "", "", false},
		{"goray://map?workspace=bogus", "", "", false},
	} {
		tool, args, _, ok := parseResourceURI(test.uri)
		if ok != test.ok {
			t.Fatalf("%s: ok=%v want %v (tool=%q args=%v)", test.uri, ok, test.ok, tool, args)
		}
		if ok && (tool != test.tool || args["module"] != test.module && test.module != "") {
			t.Fatalf("%s: tool=%q module=%v", test.uri, tool, args["module"])
		}
	}
}

func TestResolveResourceURIValidationOrderAndMalformedQuery(t *testing.T) {
	for _, test := range []struct {
		name     string
		uri      string
		code     int
		contains string
	}{
		{
			name:     "multiple unknown params sorted",
			uri:      "goray://map?z=1&a=2",
			code:     -32602,
			contains: `unknown query parameter "a"`,
		},
		{
			name:     "unknown resource before query params",
			uri:      "goray://unknown?foo=1",
			code:     -32002,
			contains: "resource not found",
		},
		{
			name:     "invalid map path before query params",
			uri:      "goray://map/extra?foo=1",
			code:     -32002,
			contains: "resource not found",
		},
		{
			name:     "malformed percent escape",
			uri:      "goray://map?%zz=1",
			code:     -32602,
			contains: "malformed query string",
		},
		{
			name:     "malformed semicolon separator",
			uri:      "goray://map?format=json;typo=1",
			code:     -32602,
			contains: "malformed query string",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, _, rpcErr := resolveResourceURI(test.uri)
			if rpcErr == nil {
				t.Fatalf("resolveResourceURI(%q) succeeded, want error code %d", test.uri, test.code)
			}
			if rpcErr.Code != test.code {
				t.Fatalf("resolveResourceURI(%q) code = %d, want %d (message: %s)", test.uri, rpcErr.Code, test.code, rpcErr.Message)
			}
			if !strings.Contains(rpcErr.Message, test.contains) {
				t.Fatalf("resolveResourceURI(%q) message = %q, want %q", test.uri, rpcErr.Message, test.contains)
			}
		})
	}

	// Map iteration order is randomized; repeat to ensure the error is stable.
	for i := 0; i < 50; i++ {
		_, _, _, rpcErr := resolveResourceURI("goray://map?z=1&m=2&a=3")
		if rpcErr == nil || rpcErr.Code != -32602 || !strings.Contains(rpcErr.Message, `unknown query parameter "a"`) {
			t.Fatalf("iteration %d: rpcErr = %+v, want deterministic unknown parameter \"a\"", i, rpcErr)
		}
	}
}
