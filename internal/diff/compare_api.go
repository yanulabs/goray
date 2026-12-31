package diff

import (
	"sort"

	"github.com/yanulabs/goray/internal/index"
)

func compareAPI(base, head *index.Index) API {
	var out API
	baseAPI := exportedAPIDetails(base)
	headAPI := exportedAPIDetails(head)
	for id, after := range headAPI {
		before, ok := baseAPI[id]
		if !ok {
			out.Added = append(out.Added, after.change)
			continue
		}
		if before.change.Before != after.change.Before {
			changed := after.change
			changed.After = after.change.Before
			changed.Before = before.change.Before
			out.Modified = append(out.Modified, changed)
		}
	}
	for id, before := range baseAPI {
		if _, ok := headAPI[id]; !ok {
			out.Removed = append(out.Removed, before.change)
		}
	}
	sortAPIChanges(out.Added)
	sortAPIChanges(out.Modified)
	sortAPIChanges(out.Removed)
	return out
}

// compareUndocumentedAPI reports only exported symbols that are new in head and
// have no leading doc comment. Pre-existing undocumented exports and generated
// or test symbols are never reported, so the gate cannot fail a branch for
// documentation debt it did not introduce.
func compareUndocumentedAPI(base, head *index.Index) []APIChange {
	baseAPI := exportedAPIDetails(base)
	headAPI := exportedAPIDetails(head)
	var out []APIChange
	for id, after := range headAPI {
		if after.documented || after.generated {
			continue
		}
		if _, existed := baseAPI[id]; existed {
			continue
		}
		out = append(out, after.change)
	}
	sortAPIChanges(out)
	return out
}

type exportedAPIDetail struct {
	change     APIChange
	documented bool
	generated  bool
}

func exportedAPIDetails(idx *index.Index) map[string]exportedAPIDetail {
	out := map[string]exportedAPIDetail{}
	for id, sym := range idx.Symbols {
		if sym.IsTest || !sym.Exported || index.IsClosedWorld(sym.PkgRel) {
			continue
		}
		switch sym.Kind {
		case "func", "method", "type", "interface", "struct", "var", "const", "field":
		default:
			continue
		}
		if sym.Kind == "field" {
			// An exported field of an unexported type is not externally
			// reachable, so it is not part of the breaking API.
			owner, ok := idx.Symbols[sym.PkgPath+"."+sym.RecvType]
			if !ok || !owner.Exported {
				continue
			}
		}
		canonical := sym.CanonicalID()
		if canonical == "" {
			canonical = id
		}
		name := sym.Name
		if sym.Kind == "field" && sym.RecvType != "" {
			name = sym.RecvType + "." + sym.Name
		}
		out[canonical] = exportedAPIDetail{
			change: APIChange{
				ID: canonical, Name: name, Kind: sym.Kind, File: sym.File, Line: sym.Line,
				Before: sym.Signature,
			},
			documented: sym.Documented(),
			generated:  sym.Generated,
		}
	}
	return out
}

func exportedAPI(idx *index.Index) map[string]APIChange {
	details := exportedAPIDetails(idx)
	out := make(map[string]APIChange, len(details))
	for id, detail := range details {
		out[id] = detail.change
	}
	return out
}

func sortAPIChanges(items []APIChange) {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
}
