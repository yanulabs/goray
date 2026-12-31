package tools

import (
	"context"
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) searchSymbols() mcp.Tool {
	return mcp.Tool{
		Name:        "search_symbols",
		Annotations: readOnlyAnnotations(),
		Description: "Discover symbols by partial name or fuzzy typo across the whole index, ranked by match quality (exact ID/name, shorthand, substring, fuzzy) then fan-in. Filters compose; test symbols are excluded unless include_tests is set. Returns canonical IDs, kind, signature, file:line, and sync state, paginated deterministically.",
		InputSchema: object(map[string]any{
			"query":         propString("Substring or fuzzy query (aliases: symbol_id, symbol, id)"),
			"kind":          propEnum("Optional symbol kind filter", "func", "method", "interface", "struct", "type", "var", "const", "field"),
			"module":        propString("Optional module area filter (e.g. internal/index)"),
			"package":       propString("Optional package filter (import path, relative path, or module name)"),
			"exported_only": propBool("Only exported symbols (default false)"),
			"include_tests": propBool("Include *_test.go symbols (default false)"),
			"limit":         propIntRange("Max results per page (default: 25, max: 100)", 100),
			"offset":        propIntMin("Pagination offset (default: 0)", 0),
		}, "query"),
		Run: t.indexedCtx(func(t *toolset, ctx context.Context, idx *index.Index, args map[string]any) (string, bool) {
			query := strArg(args, "query", "")
			if query == "" {
				query = symbolArg(args)
			}
			if strings.TrimSpace(query) == "" {
				return "provide a non-empty 'query' (aliases: symbol_id, symbol, id)", true
			}
			moduleFilter, err := resolveModuleFilter(idx, moduleArg(args))
			if err != nil {
				return err.Error(), true
			}
			packageFilter := ""
			if raw := packageArg(args); raw != "" {
				resolved, err := resolvePackageFilter(idx, raw)
				if err != nil {
					return err.Error(), true
				}
				packageFilter = resolved
			}
			limit := intArg(args, "limit", 25)
			if limit > 100 {
				limit = 100
			}
			offset := intArg(args, "offset", 0)
			ranked := idx.SearchSymbols(index.SymbolSearchOptions{
				Query:        query,
				Kind:         strArg(args, "kind", ""),
				Module:       moduleFilter,
				Package:      packageFilter,
				ExportedOnly: boolArg(args, "exported_only", false),
				IncludeTests: boolArg(args, "include_tests", false),
			})
			total := len(ranked)
			page := ranked
			if offset > 0 {
				if offset >= total {
					page = nil
				} else {
					page = ranked[offset:]
				}
			}
			if len(page) > limit {
				page = page[:limit]
			}

			type hit struct {
				ID          string `json:"id"`
				CanonicalID string `json:"canonical_id,omitempty"`
				Name        string `json:"name"`
				Kind        string `json:"kind"`
				Signature   string `json:"signature,omitempty"`
				File        string `json:"file"`
				Line        int    `json:"line"`
				Exported    bool   `json:"exported"`
				XRefCount   int    `json:"xref_count"`
				SyncState   string `json:"sync_state,omitempty"`
			}
			hits := make([]hit, 0, len(page))
			for _, sym := range page {
				_, state, _ := t.enrich(ctx, sym)
				item := hit{
					ID: sym.ID, CanonicalID: sym.CanonicalID(), Name: sym.Name, Kind: sym.Kind,
					File: sym.File, Line: sym.Line, Exported: sym.Exported,
					XRefCount: len(idx.XRefs[sym.ID]), SyncState: string(state),
				}
				if idx.Summary != nil {
					if meta := idx.Summary.Get(sym.ID); meta != nil {
						item.Signature = meta.Signature
					} else if canonical := sym.CanonicalID(); canonical != "" {
						if meta := idx.Summary.Get(canonical); meta != nil {
							item.Signature = meta.Signature
						}
					}
				}
				hits = append(hits, item)
			}

			payload := map[string]any{
				"query":       query,
				"total":       total,
				"returned":    len(hits),
				"truncated":   offset+len(hits) < total,
				"results":     hits,
				"index_state": t.src.Status().IndexState,
			}
			if payload["truncated"].(bool) {
				payload["next_offset"] = offset + len(hits)
			}
			return render.JSON(payload), false
		}),
	}
}
