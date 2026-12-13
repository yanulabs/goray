package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
)

// MCP resource-not-found error code (resources/read for an unknown URI).
const resourceNotFoundCode = -32002

type resourceSpec struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type resourceTemplateSpec struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

var resourceListSpecs = []resourceSpec{
	{
		URI:         "goray://map",
		Name:        "Codebase map",
		Description: "High-level architecture map (modules, dependencies, hotspots) from get_codebase_map. Query params: format (markdown|json|dot|mermaid), detail (compact|full), root_dir, workspace.",
		MimeType:    "text/markdown",
	},
}

var resourceTemplateSpecs = []resourceTemplateSpec{
	{
		URITemplate: "goray://module/{module}",
		Name:        "Module overview",
		Description: "Deep dive on one module from get_module_overview. Query params: format (markdown|json), detail (compact|full), root_dir, workspace.",
		MimeType:    "text/markdown",
	},
}

type promptSpec struct {
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Arguments   []promptArgumentSpec `json:"arguments,omitempty"`
}
type promptArgumentSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

var promptListSpecs = []promptSpec{
	{
		Name:        "architecture-audit",
		Description: "Audit this repository's architecture with goray: map, diagnostics, hotspots, dead code, layering rules, and a diff against HEAD.",
	},
	{
		Name:        "review-change-impact",
		Description: "Review the impact of working-tree changes against a base ref with goray's change-impact analysis.",
		Arguments: []promptArgumentSpec{
			{Name: "base_ref", Description: "Git base ref to compare against (default: HEAD)", Required: false},
		},
	},
}

const architectureAuditPrompt = `Run a goray architecture audit of this repository, in order:

1. Call project_info and get_codebase_map (compact) to orient: modules, dependency edges, largest files.
2. Call get_diagnostics and report any load/type errors.
3. Call get_hotspots (target=func, sort_by=risk) and get_dead_code; list the top risks and any dead code.
4. Call get_architecture_rules and report any layering violations.
5. Call get_architecture_diff against HEAD with fail_on gates cycles, dead_code, breaking_api, undocumented_api, untested_hotspots, layering; report triggered gates.

Summarize findings grouped by severity with file:line evidence. Do not edit code unless I ask.`

func reviewChangeImpactPrompt(baseRef string) string {
	if strings.TrimSpace(baseRef) == "" {
		baseRef = "HEAD"
	}
	return fmt.Sprintf(`Review the impact of the current working-tree changes against base ref %s:

1. Call get_change_impact with base_ref=%s (working tree included).
2. For each changed symbol with exported_api or breaking_api flags, inspect direct references with get_references and implementations with find_implementations where relevant.
3. Run the concrete tests reported in tests_to_run / test_packages_to_run via run_tests, plus any symbol the report lists as untested_changes.
4. Call get_architecture_diff with the same base ref and report any triggered gates.

Summarize: what changed, blast radius, breaking changes, test evidence, and remaining risks. Do not edit code unless I ask.`, baseRef, baseRef)
}

func (s *Server) handleResourcesList(notification bool, id json.RawMessage, sink responseSink) {
	s.reply(sink, notification, id, map[string]any{"resources": resourceListSpecs})
}

func (s *Server) handleResourceTemplatesList(notification bool, id json.RawMessage, sink responseSink) {
	s.reply(sink, notification, id, map[string]any{"resourceTemplates": resourceTemplateSpecs})
}

func (s *Server) handlePromptsList(notification bool, id json.RawMessage, sink responseSink) {
	s.reply(sink, notification, id, map[string]any{"prompts": promptListSpecs})
}

func (s *Server) handleResourceRead(ctx context.Context, req Request, sessionID string, notification bool, sink responseSink, wg *sync.WaitGroup) {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
		if !notification {
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: -32602, Message: "resources/read requires a uri"}})
		}
		return
	}
	toolName, args, mimeType, ok := parseResourceURI(params.URI)
	if !ok {
		if !notification {
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: resourceNotFoundCode, Message: "resource not found: " + params.URI}})
		}
		return
	}
	tool, exists := s.byName[toolName]
	if !exists {
		if !notification {
			code := resourceNotFoundCode
			message := "resource not found: " + params.URI
			if s.disabled[toolName] {
				code = -32602
				message = "resource unavailable: backing tool is disabled by server policy"
			}
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: code, Message: message}})
		}
		return
	}
	if err := ValidateArguments(tool.InputSchema, args); err != nil {
		if !notification {
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: -32602, Message: "invalid resource arguments: " + err.Error()}})
		}
		return
	}
	uri := params.URI
	s.executeTool(ctx, sessionID, req.ID, notification, sink, wg, tool, args, nil, func(text string, failed bool) {
		if failed {
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: -32602, Message: text}})
			return
		}
		s.reply(sink, false, req.ID, map[string]any{
			"contents": []map[string]any{{
				"uri": uri, "mimeType": mimeType, "text": text,
			}},
		})
	})
}

// parseResourceURI maps a goray:// URI to its backing tool call. Supported:
//
//	goray://map[?format&detail&root_dir&workspace]
//	goray://module/<module>[?format&detail&root_dir&workspace]
func parseResourceURI(raw string) (toolName string, args map[string]any, mimeType string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "goray" {
		return "", nil, "", false
	}
	args = map[string]any{}
	query := u.Query()
	forwardString := func(key string) {
		if v := query.Get(key); v != "" {
			args[key] = v
		}
	}
	forwardString("format")
	forwardString("detail")
	forwardString("root_dir")
	if ws := query.Get("workspace"); ws != "" {
		switch strings.ToLower(ws) {
		case "true", "1":
			args["workspace"] = true
		case "false", "0":
			args["workspace"] = false
		default:
			return "", nil, "", false
		}
	}
	mimeType = "text/markdown"
	if args["format"] == "json" {
		mimeType = "application/json"
	}
	switch u.Host {
	case "map":
		if strings.Trim(u.Path, "/") != "" {
			return "", nil, "", false
		}
		return "get_codebase_map", args, mimeType, true
	case "module":
		module := strings.TrimPrefix(u.Path, "/")
		if module == "" {
			return "", nil, "", false
		}
		args["module"] = module
		return "get_module_overview", args, mimeType, true
	}
	return "", nil, "", false
}

func (s *Server) handlePromptGet(notification bool, id json.RawMessage, params json.RawMessage, sink responseSink) {
	var request struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &request); err != nil || strings.TrimSpace(request.Name) == "" {
		if !notification {
			s.send(sink, Response{ID: id, Error: &Error{Code: -32602, Message: "prompts/get requires a prompt name"}})
		}
		return
	}
	var text string
	switch request.Name {
	case "architecture-audit":
		text = architectureAuditPrompt
	case "review-change-impact":
		baseRef, _ := request.Arguments["base_ref"].(string)
		text = reviewChangeImpactPrompt(baseRef)
	default:
		if !notification {
			s.send(sink, Response{ID: id, Error: &Error{Code: -32602, Message: "prompt not found: " + request.Name}})
		}
		return
	}
	// Echo the matched spec's description when available.
	description := ""
	for _, spec := range promptListSpecs {
		if spec.Name == request.Name {
			description = spec.Description
			break
		}
	}
	s.reply(sink, notification, id, map[string]any{
		"description": description,
		"messages": []map[string]any{
			{"role": "user", "content": map[string]any{"type": "text", "text": text}},
		},
	})
}
