package tools

import (
	"fmt"
	"strings"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

const (
	effectPathDefaultLimit = 50
	effectPathMaxLimit     = 200
)

func (t *toolset) effects() mcp.Tool {
	return mcp.Tool{
		Name:        "get_effects",
		Annotations: readOnlyAnnotations(),
		Description: "Deterministic side effects for a function or method: direct evidence, transitive effects over direct/interface_dispatch/func_value call edges, the first call path reaching each effect, and concurrency signals. Effect names match the v2 summary side_effects enum; pure functions report ['none'].",
		InputSchema: object(map[string]any{
			"symbol_id": propString("Function or method symbol ID in any accepted form"),
			"depth":     propIntRange("Maximum transitive call depth (default 8, max 20)", 20),
			"limit":     propIntRange("Maximum evidence and path entries returned (default 50, max 200)", effectPathMaxLimit),
		}, "symbol_id"),
		Run: t.indexed(func(t *toolset, idx *index.Index, args map[string]any) (string, bool) {
			id := symbolArg(args)
			if id == "" {
				return "provide 'symbol_id'", true
			}
			sym, err := idx.SingleSymbol(id)
			if err != nil {
				return symbolErrorPayload(err), true
			}
			if sym.Kind != "func" && sym.Kind != "method" {
				return fmt.Sprintf("symbol %s has kind %q; expected func or method", sym.ID, sym.Kind), true
			}
			report, ok := idx.Effects(sym.ID, intArg(args, "depth", index.EffectDefaultDepth))
			if !ok {
				return "symbol not found: " + id, true
			}
			limit := intArg(args, "limit", effectPathDefaultLimit)
			if limit > effectPathMaxLimit {
				limit = effectPathMaxLimit
			}
			if limit > 0 {
				report.Direct.Evidence = limitEffects(report.Direct.Evidence, limit, &report.Truncated)
				report.Transitive.Evidence = limitEffects(report.Transitive.Evidence, limit, &report.Truncated)
				if len(report.Paths) > limit {
					report.Paths = report.Paths[:limit]
					report.Truncated = true
				}
			}
			out := struct {
				index.EffectReport
				DirectEffects     []string    `json:"direct_effects"`
				TransitiveEffects []string    `json:"transitive_effects"`
				Limit             int         `json:"limit"`
				IndexState        index.State `json:"index_state"`
			}{
				EffectReport:      report,
				DirectEffects:     report.Direct.Effects,
				TransitiveEffects: report.Transitive.Effects,
				Limit:             limit,
				IndexState:        t.src.Status().IndexState,
			}
			return render.JSON(out), false
		}),
	}
}

func limitEffects(evidence []index.EffectEvidence, limit int, truncated *bool) []index.EffectEvidence {
	if limit <= 0 || len(evidence) <= limit {
		return evidence
	}
	*truncated = true
	return evidence[:limit]
}

// validateItemEffects warns or errors when a client summary omits effects the
// indexed call graph proves. Extra client effects are never rejected.
func validateItemEffects(idx *index.Index, item cache.SummaryInput, strict bool) (warnings, inferred []string, err error) {
	if idx == nil {
		return nil, nil, nil
	}
	sym := idx.CanonicalSymbols[item.SymbolID]
	if sym == nil {
		sym = idx.Symbols[item.SymbolID]
	}
	if sym == nil || (sym.Kind != "func" && sym.Kind != "method") {
		return nil, nil, nil
	}
	report, ok := idx.Effects(sym.ID, index.EffectDefaultDepth)
	if !ok || len(report.Transitive.Effects) == 0 {
		return nil, nil, nil
	}
	inferred = report.Transitive.Effects
	if len(inferred) == 1 && inferred[0] == index.EffectNone {
		return nil, nil, nil
	}
	warnings, missing := cache.ValidateSummaryEffects(item.Summary, inferred)
	if len(warnings) == 0 {
		return nil, inferred, nil
	}
	if !strict {
		return warnings, inferred, nil
	}
	message := warnings[0]
	if missing != nil {
		if hint := effectPathHint(report, missing[0]); hint != "" {
			message += " (" + hint + ")"
		}
	}
	return nil, inferred, fmt.Errorf("side_effects contradiction: %s", message)
}

// effectPathHint renders the first inferred call path for an effect.
func effectPathHint(report index.EffectReport, effect string) string {
	for _, path := range report.Paths {
		if path.Effect != effect {
			continue
		}
		ids := make([]string, 0, len(path.Nodes))
		for _, node := range path.Nodes {
			ids = append(ids, node.SymbolID)
		}
		hint := strings.Join(ids, " -> ")
		if path.Evidence.Detail != "" {
			hint += " (" + path.Evidence.Detail + ")"
		}
		return hint
	}
	return ""
}
