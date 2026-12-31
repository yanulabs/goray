package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func stringSliceArg(args map[string]any, key string) ([]string, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok || text == "" {
			return nil, fmt.Errorf("%s[%d] must be a non-empty string", key, i)
		}
		out = append(out, text)
	}
	return out, nil
}

// summariesUnavailable explains why summary tools cannot run while keeping the
// analysis-only tools unaffected. project_info carries the underlying error.
func (t *toolset) summariesUnavailable() string {
	message := "summary cache is unavailable"
	if status := t.src.Status(); status.CacheError != "" {
		message += ": " + status.CacheError
	}
	return message + "; analysis tools are unaffected. Run 'goray db rm --all' and restart to recreate the cache"
}

func (t *toolset) enrich(ctx context.Context, sym *index.Symbol) (json.RawMessage, cache.SyncState, bool) {
	if t.summaries == nil || sym == nil {
		return nil, "", false
	}
	canonical := sym.CanonicalID()
	if canonical == "" {
		return nil, "", false
	}
	summary, state, depsChanged, err := t.summaries.Enrich(ctx, canonical)
	if err != nil {
		return nil, "", false
	}
	return summary, state, depsChanged
}

func (t *toolset) listStaleSummaries() mcp.Tool {
	return mcp.Tool{
		Name:        "list_stale_summaries",
		Annotations: readOnlyAnnotations(),
		Description: "List eligible symbols that need summaries, ordered bottom-up and excluding synced/not-eligible symbols.",
		InputSchema: object(map[string]any{
			"kind":         propEnum("Optional symbol kind", "func", "method", "type", "file", "package", "module"),
			"module":       propString("Optional module name"),
			"package":      propString("Optional exact package path"),
			"state":        propEnum("Optional sync state", "missing", "hard_stale", "soft_stale"),
			"limit":        propIntRange("Max results (default 50, max 200)", 200),
			"include_dead": propBool("Include dead functions/methods (default false)"),
		}),
		Run: func(ctx context.Context, args map[string]any) (string, bool) {
			t := t.forCall(ctx)
			if t.summaries == nil {
				return t.summariesUnavailable(), true
			}
			pkgPath := packageArg(args)
			module := strings.TrimPrefix(moduleArg(args), "mod:")
			if pkgPath != "" || module != "" {
				if idx, err := t.src.Wait(ctx); err == nil {
					if raw := moduleArg(args); raw != "" {
						resolved, err := resolveModuleFilter(idx, raw)
						if err != nil {
							return err.Error(), true
						}
						module = resolved
					}
					if pkgPath != "" {
						resolved, err := resolvePackageFilter(idx, pkgPath)
						if err != nil {
							return err.Error(), true
						}
						pkgPath = resolved
					}
				}
			}
			filter := cache.StaleFilter{
				Kind:        strArg(args, "kind", ""),
				Module:      module,
				PkgPath:     pkgPath,
				State:       cache.SyncState(strArg(args, "state", "")),
				Limit:       intArg(args, "limit", 50),
				IncludeDead: boolArg(args, "include_dead", false),
			}
			items, err := t.summaries.ListStale(ctx, filter)
			if err != nil {
				return err.Error(), true
			}
			return render.JSON(map[string]any{
				"index_state":    t.src.Status().IndexState,
				"prompt_version": cache.PromptVersion,
				"items":          nonNil(items),
			}), false
		},
	}
}

func (t *toolset) getSummaryContext() mcp.Tool {
	return mcp.Tool{
		Name:        "get_summary_context",
		Annotations: readOnlyAnnotations(),
		Description: "Prepares raw source context for WRITING or updating summaries (schema, hashes, staleness, machine-readable stale_reasons with signature/behavior/implementation_set causes, dependencies; max 25, budgeted). Batch mode returns partial results and reports unresolved IDs in errors. Provide either symbol_id or symbol_ids, not both. Not a reader for cached summaries: use lookup_symbol or the parent package/module summary for reading.",
		InputSchema: object(map[string]any{
			"symbol_id":  propString("Canonical symbol ID (including mod:/pkg:/file: summary targets), full Go identifier, or repository-relative shorthand (single-symbol mode)"),
			"symbol_ids": map[string]any{"type": "array", "maxItems": 25, "items": map[string]any{"type": "string"}, "description": "Batch symbol or canonical mod:/pkg:/file: IDs in any accepted identifier form (max 25)"},
			"max_chars":  propIntMin("Batch output budget in characters (default 40000)", 1),
		}),
		Run: t.indexedCtx(func(t *toolset, ctx context.Context, idx *index.Index, args map[string]any) (string, bool) {
			if t.summaries == nil {
				return t.summariesUnavailable(), true
			}
			id := symbolArg(args)
			ids, err := stringSliceAliasArg(args, "symbol_ids", "ids")
			if err != nil {
				return err.Error(), true
			}
			if id != "" && hasArg(args, "symbol_ids", "ids") {
				return "provide either 'symbol_id' or 'symbol_ids', not both", true
			}
			if id == "" && len(ids) == 0 {
				return "provide 'symbol_id' or 'symbol_ids'", true
			}
			if id != "" {
				summaryContext, err := t.summaryContextFor(ctx, idx, id)
				if err != nil {
					return summaryErrorPayload(id, err), true
				}
				out := struct {
					cache.SummaryContext
					IndexState index.State `json:"index_state"`
				}{SummaryContext: summaryContext, IndexState: t.src.Status().IndexState}
				return render.JSON(out), false
			}
			if len(ids) > 25 {
				return "symbol_ids exceeds the maximum of 25", true
			}
			maxChars := intArg(args, "max_chars", 40000)
			contexts := make([]json.RawMessage, 0, len(ids))
			failures := make([]summaryContextFailure, 0)
			truncated := make([]string, 0)
			used := 0
			for i, symbolID := range ids {
				summaryContext, err := t.summaryContextFor(ctx, idx, symbolID)
				if err != nil {
					failures = append(failures, summaryContextFailureFor(symbolID, err))
					continue
				}
				raw := json.RawMessage(render.JSON(summaryContext))
				if len(contexts) > 0 && used+len(raw) > maxChars {
					truncated = append(truncated, ids[i:]...)
					break
				}
				contexts = append(contexts, raw)
				used += len(raw)
			}
			out := struct {
				PromptVersion string                  `json:"prompt_version"`
				IndexState    index.State             `json:"index_state"`
				Contexts      []json.RawMessage       `json:"contexts"`
				Errors        []summaryContextFailure `json:"errors,omitempty"`
				TruncatedIDs  []string                `json:"truncated_ids"`
			}{
				PromptVersion: cache.PromptVersion,
				IndexState:    t.src.Status().IndexState,
				Contexts:      contexts,
				Errors:        failures,
				TruncatedIDs:  truncated,
			}
			text := render.JSON(out)
			if len(contexts) == 0 && len(failures) > 0 {
				return text, true
			}
			return text, false
		}),
	}
}

func (t *toolset) summaryContextFor(ctx context.Context, idx *index.Index, raw string) (cache.SummaryContext, error) {
	// Empty indexes are used by protocol-level tests and by cold starts where
	// the cache may still contain valid IDs; forward the raw ID unchanged.
	if len(idx.Symbols) == 0 {
		return t.summaries.SummaryContext(ctx, raw, idx)
	}
	raw = strings.TrimSpace(raw)
	// Summary targets are not regular Go declarations. Resolve canonical
	// mod:/pkg:/file: IDs directly against the summary working state before
	// SingleSymbol, which intentionally classifies package-like inputs as
	// package_target errors.
	if id, ok := canonicalSummaryTarget(idx, raw); ok {
		return t.summaries.SummaryContext(ctx, id, idx)
	}
	sym, err := idx.SingleSymbol(raw)
	if err != nil {
		return cache.SummaryContext{}, err
	}
	canonical := sym.CanonicalID()
	if canonical == "" {
		return t.notEligibleContext(ctx, sym), nil
	}
	summaryContext, err := t.summaries.SummaryContext(ctx, canonical, idx)
	if err != nil {
		if strings.HasPrefix(err.Error(), "symbol not found:") {
			return t.notEligibleContext(ctx, sym), nil
		}
		return cache.SummaryContext{}, err
	}
	return summaryContext, nil
}

// canonicalSummaryTarget maps canonical summary-cache IDs to their normalized
// working-symbol form. mod: IDs are accepted for both multi-package and
// single-package modules; pkg: and file: canonical IDs are handled uniformly
// instead of being misreported as package targets.
func canonicalSummaryTarget(idx *index.Index, raw string) (string, bool) {
	switch {
	case strings.HasPrefix(raw, "mod:"):
		name, ok := idx.ResolveModule(raw)
		if !ok {
			return "", false
		}
		return "mod:" + name, true
	case strings.HasPrefix(raw, "pkg:"):
		pkg, ok := idx.ResolvePackage(raw)
		if !ok {
			return "", false
		}
		return "pkg:" + pkg, true
	case strings.HasPrefix(raw, "file:"):
		if idx.Summary.Get(raw) != nil {
			return raw, true
		}
	}
	return "", false
}

func (t *toolset) notEligibleContext(ctx context.Context, sym *index.Symbol) cache.SummaryContext {
	display := displaySymbolID(sym)
	parentPackage := ""
	if sym.PkgPath != "" {
		parentPackage = "pkg:" + sym.PkgPath
	}
	parentModule := ""
	if sym.ModuleArea != "" {
		parentModule = "mod:" + sym.ModuleArea
	}
	out := cache.SummaryContext{
		Symbol: cache.WorkingSymbol{
			ID: display, Kind: sym.Kind, ModuleName: sym.ModuleArea, PkgPath: sym.PkgPath,
			FilePath: sym.File, StartLine: sym.Line, EndLine: sym.EndLine, LOC: sym.LOC,
			Complexity: sym.Cyclomatic, Exported: sym.Exported, Eligible: false,
		},
		SyncState:       cache.StateNotEligible,
		PromptVersion:   cache.PromptVersion,
		Schema:          cache.SummarySchema(sym.Kind),
		ParentPackageID: parentPackage,
		ParentModuleID:  parentModule,
		Note:            "symbol is not eligible for summarization; use the parent package/module summary or raw source",
	}
	if t.summaries != nil {
		if rawSummary, state, _, err := t.summaries.Enrich(ctx, parentPackage); err == nil && parentPackage != "" {
			cached := len(rawSummary) > 0
			out.ParentPackageSummaryCached = &cached
			out.ParentPackageSyncState = state
		}
		if rawSummary, state, _, err := t.summaries.Enrich(ctx, parentModule); err == nil && parentModule != "" {
			cached := len(rawSummary) > 0
			out.ParentModuleSummaryCached = &cached
			out.ParentModuleSyncState = state
		}
	}
	return out
}

// summaryContextFailure reports one batch item that could not be resolved while
// the rest of the batch still succeeds.
type summaryContextFailure struct {
	SymbolID        string   `json:"symbol_id,omitempty"`
	Error           string   `json:"error"`
	Input           string   `json:"input,omitempty"`
	Package         string   `json:"package,omitempty"`
	Candidates      []string `json:"candidates,omitempty"`
	ExpectedFormats []string `json:"expected_formats,omitempty"`
	NearestMatches  []string `json:"nearest_matches,omitempty"`
	Hint            string   `json:"hint,omitempty"`
	Message         string   `json:"message,omitempty"`
}

func summaryContextFailureFor(id string, err error) summaryContextFailure {
	failure := summaryContextFailure{SymbolID: id, Error: "summary_error", Message: err.Error()}
	var ambiguous *index.AmbiguousSymbolError
	if errors.As(err, &ambiguous) {
		failure.Error = "ambiguous_symbol"
		failure.Input = ambiguous.Query
		failure.Candidates = ambiguous.IDs
		failure.Hint = "retry with one of the canonical candidate IDs"
		return failure
	}
	var notFound *index.SymbolNotFoundError
	if errors.As(err, &notFound) {
		failure.Error = "symbol_not_found"
		failure.Input = notFound.Query
		failure.ExpectedFormats = index.SymbolIDFormats()
		failure.NearestMatches = notFound.Suggestions
		failure.Hint = "call lookup_symbol with the same input to discover valid IDs"
		return failure
	}
	var packageTarget *index.PackageTargetError
	if errors.As(err, &packageTarget) {
		failure.Error = "package_target"
		failure.Input = packageTarget.Query
		failure.Package = packageTarget.Package
		failure.Hint = "use a symbol ID or canonical mod:/pkg:/file: summary ID; get_api_surface returns exported symbol IDs for this package"
	}
	return failure
}

func summaryErrorPayload(query string, err error) string {
	var ambiguous *index.AmbiguousSymbolError
	if errors.As(err, &ambiguous) {
		return render.JSON(map[string]any{
			"error":      "ambiguous_symbol",
			"input":      query,
			"candidates": ambiguous.IDs,
			"hint":       "retry with one of the canonical candidate IDs",
		})
	}
	var notFound *index.SymbolNotFoundError
	if errors.As(err, &notFound) {
		payload := map[string]any{
			"error":            "symbol_not_found",
			"input":            query,
			"expected_formats": index.SymbolIDFormats(),
			"hint":             "call lookup_symbol with the same input to discover valid IDs",
		}
		if len(notFound.Suggestions) > 0 {
			payload["nearest_matches"] = notFound.Suggestions
		}
		return render.JSON(payload)
	}
	var packageTarget *index.PackageTargetError
	if errors.As(err, &packageTarget) {
		return render.JSON(map[string]any{
			"error":   "package_target",
			"input":   query,
			"package": packageTarget.Package,
			"hint":    "use a symbol ID or canonical mod:/pkg:/file: summary ID; get_api_surface returns exported symbol IDs for this package",
		})
	}
	return err.Error()
}

func (t *toolset) upsertSummaries() mcp.Tool {
	return mcp.Tool{
		Name:        "upsert_summaries",
		Annotations: mutatingAnnotations(),
		Description: "Validate and store client-generated structured summaries with optimistic hash checks.",
		Exclusive:   true,
		InputSchema: object(map[string]any{
			"items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":     "object",
					"required": []string{"symbol_id", "summary", "expected_self_hash", "expected_dep_hash"},
					"properties": map[string]any{
						"symbol_id":          propString("Canonical symbol ID"),
						"summary":            map[string]any{"type": "object", "description": "Kind-specific structured summary"},
						"expected_self_hash": propString("self_hash returned by get_summary_context"),
						"expected_dep_hash":  propString("dep_hash returned by get_summary_context"),
						"model_id":           propString("Optional model identifier"),
					},
				},
			},
			"model_id": propString("Default model identifier for items"),
			"strict":   propBool("Treat inferred side_effect contradictions as validation errors instead of warnings (default: false)"),
		}, "items"),
		Run: t.indexedCtx(func(t *toolset, ctx context.Context, idx *index.Index, args map[string]any) (string, bool) {
			if t.summaries == nil {
				return t.summariesUnavailable(), true
			}
			var payload struct {
				Items   []cache.SummaryInput `json:"items"`
				ModelID string               `json:"model_id"`
				Strict  bool                 `json:"strict"`
			}
			data, err := json.Marshal(args)
			if err != nil {
				return err.Error(), true
			}
			if err := json.Unmarshal(data, &payload); err != nil {
				return "invalid items: " + err.Error(), true
			}
			if len(payload.Items) == 0 {
				return "'items' must not be empty", true
			}
			for i := range payload.Items {
				if payload.Items[i].ModelID == "" {
					payload.Items[i].ModelID = payload.ModelID
				}
			}
			results, err := t.upsertChecked(ctx, idx, payload.Items, payload.Strict)
			if err != nil {
				return err.Error(), true
			}
			return render.JSON(map[string]any{
				"index_state":    t.src.Status().IndexState,
				"prompt_version": cache.PromptVersion,
				"results":        nonNil(results),
			}), false
		}),
	}
}

// upsertChecked validates inferred effects before writing, preserves input
// order, and attaches warnings to successful items. Strict contradictions are
// reported as per-item validation_error results and are never stored.
func (t *toolset) upsertChecked(ctx context.Context, idx *index.Index, items []cache.SummaryInput, strict bool) ([]cache.UpsertResult, error) {
	results := make([]cache.UpsertResult, len(items))
	accepted := make([]cache.SummaryInput, 0, len(items))
	acceptedAt := make([]int, 0, len(items))
	warnings := make([][]string, len(items))
	inferred := make([][]string, len(items))
	for i, item := range items {
		itemWarnings, itemInferred, err := validateItemEffects(idx, item, strict)
		inferred[i] = itemInferred
		if err != nil {
			results[i] = cache.UpsertResult{
				SymbolID: item.SymbolID, Status: "validation_error",
				Error: err.Error(), InferredEffects: itemInferred,
			}
			continue
		}
		warnings[i] = itemWarnings
		accepted = append(accepted, item)
		acceptedAt = append(acceptedAt, i)
	}
	if len(accepted) == 0 {
		return results, nil
	}
	written, err := t.summaries.UpsertSummaries(ctx, accepted)
	if err != nil {
		return nil, err
	}
	for i, result := range written {
		if i >= len(acceptedAt) {
			break
		}
		pos := acceptedAt[i]
		result.Warnings = warnings[pos]
		result.InferredEffects = inferred[pos]
		results[pos] = result
	}
	return results, nil
}

func (t *toolset) getSummaryCoverage() mcp.Tool {
	return mcp.Tool{
		Name:        "get_summary_coverage",
		Annotations: readOnlyAnnotations(),
		Description: "Summary coverage counts grouped by kind and module.",
		InputSchema: object(map[string]any{
			"module": propString("Optional module name"),
		}),
		Run: func(ctx context.Context, args map[string]any) (string, bool) {
			t := t.forCall(ctx)
			if t.summaries == nil {
				return t.summariesUnavailable(), true
			}
			module := strings.TrimPrefix(moduleArg(args), "mod:")
			if raw := moduleArg(args); raw != "" {
				if idx, err := t.src.Wait(ctx); err == nil {
					resolved, err := resolveModuleFilter(idx, raw)
					if err != nil {
						return err.Error(), true
					}
					module = resolved
				}
			}
			coverage, err := t.summaries.Coverage(ctx, module)
			if err != nil {
				return err.Error(), true
			}
			out := struct {
				cache.Coverage
				IndexState index.State `json:"index_state"`
			}{Coverage: coverage, IndexState: t.src.Status().IndexState}
			return render.JSON(out), false
		},
	}
}
