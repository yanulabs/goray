package diff

import (
	"sort"

	"github.com/yanulabs/goray/internal/index"
)

func buildChangedSymbols(base, head *index.Index, modified, removed, added map[string]*index.Symbol, renamed map[string]renamePair, apiChanges API, opts ChangeImpactOptions) []ChangedSymbol {
	baseAPI := exportedAPI(base)
	headAPI := exportedAPI(head)
	apiKind := apiChangeKinds(apiChanges)
	changes := make([]ChangedSymbol, 0, len(modified)+len(removed)+len(added)+len(renamed))
	appendChange := func(change ChangedSymbol) {
		change.ExportedAPI = symbolInAPI(baseAPI, headAPI, change.Before, change.After)
		change.APIChange, change.BreakingAPI = changeAPIKind(change.Change, change.Before, change.After, apiKind)
		enrichChangeImpact(&change, base, head, opts)
		changes = append(changes, change)
	}
	for _, sym := range removed {
		appendChange(newChangedSymbol(ChangeRemoved, sym, nil))
	}
	for _, sym := range added {
		appendChange(newChangedSymbol(ChangeAdded, nil, sym))
	}
	for id, sym := range modified {
		appendChange(newChangedSymbol(ChangeModified, base.Symbols[id], sym))
	}
	for _, pair := range renamed {
		appendChange(newChangedSymbol(ChangeRenamed, pair.before, pair.after))
	}
	return changes
}

func enrichChangeImpact(change *ChangedSymbol, base, head *index.Index, opts ChangeImpactOptions) {
	side := head
	sym := head.Symbols[change.ID]
	if change.Change == ChangeRemoved {
		side = base
		sym = base.Symbols[change.ID]
	}
	if sym == nil {
		change.Tests = []index.TestReach{}
		change.Untested = true
		return
	}
	impact, impactTruncated := boundedImpact(side, sym, opts)
	change.Impact = impact
	change.Tests = nonNilTests(impact.TestsToRun)
	change.Truncated = impactTruncated || impact.TestsToRunTruncated
	change.Untested = len(change.Tests) == 0
}

func boundedImpact(side *index.Index, sym *index.Symbol, opts ChangeImpactOptions) (index.Impact, bool) {
	impact := side.ImpactBySymbol(sym, opts.Depth)
	if opts.CallerLimit <= 0 || len(impact.TransitiveCallers) <= opts.CallerLimit {
		return impact, false
	}
	impact.TransitiveCallers = append([]string(nil), impact.TransitiveCallers[:opts.CallerLimit]...)
	if len(impact.Callers) > opts.CallerLimit {
		impact.Callers = append([]string(nil), impact.Callers[:opts.CallerLimit]...)
	}
	return impact, true
}

func apiChangeKinds(apiChanges API) map[string]string {
	kind := map[string]string{}
	for _, change := range apiChanges.Added {
		kind[change.ID] = ChangeAdded
	}
	for _, change := range apiChanges.Modified {
		kind[change.ID] = ChangeModified
	}
	for _, change := range apiChanges.Removed {
		kind[change.ID] = ChangeRemoved
	}
	return kind
}

func sortChangedSymbols(changes []ChangedSymbol) {
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].File != changes[j].File {
			return changes[i].File < changes[j].File
		}
		if changes[i].Line != changes[j].Line {
			return changes[i].Line < changes[j].Line
		}
		if changes[i].Change != changes[j].Change {
			return changes[i].Change < changes[j].Change
		}
		return changes[i].ID < changes[j].ID
	})
}

func annotateChangedFiles(changedFiles []ChangedFile, changes []ChangedSymbol) {
	symbolsByPath := map[string][]string{}
	for _, change := range changes {
		symbolsByPath[change.File] = append(symbolsByPath[change.File], change.ID)
	}
	for i := range changedFiles {
		ids := symbolsByPath[changedFiles[i].Path]
		sort.Strings(ids)
		changedFiles[i].Symbols = nonNilStrings(ids)
	}
}

func relevantAPIKeys(changes []ChangedSymbol) map[string]bool {
	relevant := map[string]bool{}
	for _, change := range changes {
		if change.Before != nil {
			relevant[apiKey(change.Before)] = true
		}
		if change.After != nil {
			relevant[apiKey(change.After)] = true
		}
	}
	return relevant
}

func untestedChangeIDs(changes []ChangedSymbol) []string {
	untested := make([]string, 0)
	for _, change := range changes {
		if change.Untested {
			untested = append(untested, change.ID)
		}
	}
	sort.Strings(untested)
	return untested
}

func summarizeChanges(changedFiles []ChangedFile, changes []ChangedSymbol, tests []TestToRun, testPackages, untested []string, breaking API) ChangeImpactSummary {
	summary := ChangeImpactSummary{
		ChangedFiles: len(changedFiles), ChangedSymbols: len(changes),
		Tests: len(tests), TestPackages: len(testPackages),
		BreakingAPI:     len(breaking.Removed) + len(breaking.Modified),
		UntestedChanges: len(untested),
	}
	callers := map[string]struct{}{}
	for _, change := range changes {
		switch change.Change {
		case ChangeAdded:
			summary.Added++
		case ChangeModified:
			summary.Modified++
		case ChangeRemoved:
			summary.Removed++
		case ChangeRenamed:
			summary.Renamed++
		}
		if change.ExportedAPI {
			summary.ExportedAPI++
		}
		if change.Truncated {
			summary.Truncated = true
		}
		for _, caller := range change.Impact.TransitiveCallers {
			callers[caller] = struct{}{}
		}
	}
	summary.Callers = len(callers)
	return summary
}

func paginateChanges(report *ChangeImpactReport, changes []ChangedSymbol, opts ChangeImpactOptions) {
	start := opts.Offset
	if start > len(changes) {
		start = len(changes)
	}
	end := start + opts.Limit
	if end > len(changes) {
		end = len(changes)
	}
	report.Changes = nonNilChanges(changes[start:end])
	report.Returned = len(report.Changes)
	report.Truncated = end < len(changes)
	if report.Truncated {
		report.NextOffset = end
	}
}

func newChangedSymbol(kind string, before, after *index.Symbol) ChangedSymbol {
	sym := before
	if after != nil {
		sym = after
	}
	change := ChangedSymbol{
		ID: sym.ID, Name: sym.Name, Kind: sym.Kind, File: sym.File, Line: sym.Line,
		EndLine: sym.EndLine, Change: kind, Tests: []index.TestReach{},
	}
	if before != nil {
		change.Before = newChangeSymbolRef(before)
	}
	if after != nil {
		change.After = newChangeSymbolRef(after)
	}
	return change
}

func newChangeSymbolRef(sym *index.Symbol) *ChangeSymbolRef {
	return &ChangeSymbolRef{
		ID: sym.ID, CanonicalID: canonicalAPIKey(sym), Name: sym.Name, Kind: sym.Kind,
		File: sym.File, Line: sym.Line, EndLine: sym.EndLine, Signature: sym.Signature,
		Exported: sym.Exported,
	}
}

// canonicalAPIKey matches the key used by compareAPI/exportedAPI.
func canonicalAPIKey(sym *index.Symbol) string {
	if canonical := sym.CanonicalID(); canonical != "" {
		return canonical
	}
	return sym.ID
}

func apiKey(ref *ChangeSymbolRef) string {
	if ref.CanonicalID != "" {
		return ref.CanonicalID
	}
	return ref.ID
}

func symbolInAPI(base, head map[string]APIChange, before, after *ChangeSymbolRef) bool {
	if before != nil {
		if _, ok := base[apiKey(before)]; ok {
			return true
		}
	}
	if after != nil {
		if _, ok := head[apiKey(after)]; ok {
			return true
		}
	}
	return false
}

func changeAPIKind(kind string, before, after *ChangeSymbolRef, apiKind map[string]string) (string, bool) {
	switch kind {
	case ChangeRenamed:
		if after != nil && apiKind[apiKey(after)] == ChangeAdded {
			return ChangeRenamed, before != nil && apiKind[apiKey(before)] == ChangeRemoved
		}
		if before != nil {
			api := apiKind[apiKey(before)]
			return api, api == ChangeRemoved || api == ChangeModified
		}
	case ChangeRemoved:
		if before != nil {
			api := apiKind[apiKey(before)]
			return api, api == ChangeRemoved
		}
	case ChangeAdded:
		if after != nil {
			api := apiKind[apiKey(after)]
			return api, false
		}
	case ChangeModified:
		api := ""
		if after != nil {
			api = apiKind[apiKey(after)]
		}
		if api == "" && before != nil {
			api = apiKind[apiKey(before)]
		}
		if after != nil {
			return api, api == ChangeModified || api == ChangeRemoved
		}
	}
	return "", false
}

func filterAPI(changes API, relevant map[string]bool) API {
	out := API{Removed: []APIChange{}, Modified: []APIChange{}, Added: []APIChange{}}
	for _, change := range changes.Removed {
		if relevant[change.ID] {
			out.Removed = append(out.Removed, change)
		}
	}
	for _, change := range changes.Modified {
		if relevant[change.ID] {
			out.Modified = append(out.Modified, change)
		}
	}
	for _, change := range changes.Added {
		if relevant[change.ID] {
			out.Added = append(out.Added, change)
		}
	}
	return out
}
