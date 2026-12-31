package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// MCP resource-not-found error code (resources/read for an unknown URI).
const resourceNotFoundCode = -32002

type resourceSpec struct {
	toolName    string
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type resourceTemplateSpec struct {
	toolName    string
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

var resourceListSpecs = []resourceSpec{
	{
		toolName:    "get_codebase_map",
		URI:         "goray://map",
		Name:        "Codebase map",
		Description: "High-level architecture map (modules, dependencies, hotspots) from get_codebase_map. Query params: format (markdown|json|dot|mermaid), detail (compact|full), root_dir, workspace.",
		MimeType:    "text/markdown",
	},
}

var resourceTemplateSpecs = []resourceTemplateSpec{
	{
		toolName:    "get_module_overview",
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
	resources := make([]resourceSpec, 0, len(resourceListSpecs))
	for _, spec := range resourceListSpecs {
		if s.toolEnabled(spec.toolName) {
			resources = append(resources, spec)
		}
	}
	s.reply(sink, notification, id, map[string]any{"resources": resources})
}

func (s *Server) handleResourceTemplatesList(notification bool, id json.RawMessage, sink responseSink) {
	templates := make([]resourceTemplateSpec, 0, len(resourceTemplateSpecs))
	for _, spec := range resourceTemplateSpecs {
		if s.toolEnabled(spec.toolName) {
			templates = append(templates, spec)
		}
	}
	s.reply(sink, notification, id, map[string]any{"resourceTemplates": templates})
}

func (s *Server) toolEnabled(name string) bool {
	if s.disabled[name] {
		return false
	}
	_, ok := s.byName[name]
	return ok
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
	toolName, args, mimeType, rpcErr := resolveResourceURI(params.URI)
	if rpcErr != nil {
		if !notification {
			s.send(sink, Response{ID: req.ID, Error: rpcErr})
		}
		return
	}
	tool, exists := s.byName[toolName]
	if !exists || s.disabled[toolName] {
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

// resourceQueryParams lists the query parameters accepted by goray:// resource
// URIs in stable order for validation errors.
var resourceQueryParams = []string{"format", "detail", "root_dir", "workspace"}

// parseResourceURI reports whether raw maps to a supported goray:// resource.
func parseResourceURI(raw string) (toolName string, args map[string]any, mimeType string, ok bool) {
	toolName, args, mimeType, rpcErr := resolveResourceURI(raw)
	return toolName, args, mimeType, rpcErr == nil
}

// resolveResourceURI maps a goray:// URI to its backing tool call. Supported:
//
//	goray://map[?format&detail&root_dir&workspace]
//	goray://module/<module>[?format&detail&root_dir&workspace]
//
// Unknown query parameters and malformed query strings return a -32602
// invalid-params error; unsupported URIs, invalid resource targets, and
// invalid query values return -32002 resource-not-found.
func resolveResourceURI(raw string) (toolName string, args map[string]any, mimeType string, rpcErr *Error) {
	notFound := &Error{Code: resourceNotFoundCode, Message: "resource not found: " + raw}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "goray" {
		return "", nil, "", notFound
	}

	// Validate the resource target before query parameters so unknown or
	// malformed targets always report resource-not-found rather than leaking
	// query validation errors.
	module := ""
	switch u.Host {
	case "map":
		if strings.Trim(u.Path, "/") != "" {
			return "", nil, "", notFound
		}
		toolName = "get_codebase_map"
	case "module":
		module = strings.TrimPrefix(u.Path, "/")
		if module == "" {
			return "", nil, "", notFound
		}
		toolName = "get_module_overview"
	default:
		return "", nil, "", notFound
	}

	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", nil, "", &Error{
			Code:    -32602,
			Message: fmt.Sprintf("malformed query string %q: %v", u.RawQuery, err),
		}
	}
	keys := make([]string, 0, len(query))
	for key := range query {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		switch key {
		case "format", "detail", "root_dir", "workspace":
		default:
			return "", nil, "", &Error{
				Code: -32602,
				Message: fmt.Sprintf("unknown query parameter %q; allowed query parameters: %s",
					key, strings.Join(resourceQueryParams, ", ")),
			}
		}
	}
	args = map[string]any{}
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
			return "", nil, "", notFound
		}
	}
	if module != "" {
		args["module"] = module
	}
	mimeType = "text/markdown"
	if args["format"] == "json" {
		mimeType = "application/json"
	}
	return toolName, args, mimeType, nil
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
