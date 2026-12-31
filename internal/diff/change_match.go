package diff

import (
	"sort"

	"github.com/yanulabs/goray/internal/index"
)

func symbolsByRepoFile(idx *index.Index, rel string) map[string][]*index.Symbol {
	out := map[string][]*index.Symbol{}
	for _, sym := range idx.Symbols {
		repoPath := joinRepoPath(rel, sym.File)
		out[repoPath] = append(out[repoPath], sym)
	}
	for _, symbols := range out {
		sort.Slice(symbols, func(i, j int) bool {
			if symbols[i].Line != symbols[j].Line {
				return symbols[i].Line < symbols[j].Line
			}
			return symbols[i].ID < symbols[j].ID
		})
	}
	return out
}

func symbolEndLine(sym *index.Symbol) int {
	if sym.EndLine < sym.Line {
		return sym.Line
	}
	return sym.EndLine
}

func overlapsRange(sym *index.Symbol, start, count int) bool {
	if count <= 0 {
		return false
	}
	return sym.Line <= start+count-1 && symbolEndLine(sym) >= start
}

func overlappingSymbols(symbols []*index.Symbol, start, count int) []*index.Symbol {
	if count <= 0 {
		return nil
	}
	out := make([]*index.Symbol, 0, 4)
	for _, sym := range symbols {
		if overlapsRange(sym, start, count) {
			out = append(out, sym)
		}
	}
	return out
}

type renamePair struct {
	before *index.Symbol
	after  *index.Symbol
}

func collectFileChanges(base, head *index.Index, rel string, files []changedFileDiff, filter impactPathFilter) ([]ChangedFile, map[string]*index.Symbol, map[string]*index.Symbol, map[string]*index.Symbol, map[string]renamePair) {
	baseByFile := symbolsByRepoFile(base, rel)
	headByFile := symbolsByRepoFile(head, rel)
	modified := map[string]*index.Symbol{}
	removed := map[string]*index.Symbol{}
	added := map[string]*index.Symbol{}
	renamed := map[string]renamePair{}
	changedFiles := make([]ChangedFile, 0, len(files))

	for _, file := range files {
		if !inIndexedTree(rel, file.Path) && (file.OldPath == "" || !inIndexedTree(rel, file.OldPath)) {
			continue
		}
		if !filter.matches(file) {
			continue
		}
		basePath := file.OldPath
		if basePath == "" {
			basePath = file.Path
		}
		localModified, localRemoved, localAdded, pairs := collectFileSymbols(
			base, head, baseByFile[basePath], headByFile[file.Path], file,
		)
		mergeFileSymbols(modified, removed, added, renamed, localModified, localRemoved, localAdded, pairs)

		changedPath := indexedDisplayPath(rel, file.Path)
		oldPath := indexedDisplayPath(rel, file.OldPath)
		if oldPath == changedPath {
			oldPath = ""
		}
		changedFiles = append(changedFiles, ChangedFile{
			Path: changedPath, OldPath: oldPath, Status: file.Status,
			AddedLines: file.AddedLines, RemovedLines: file.RemovedLines, Symbols: []string{},
		})
	}
	sort.Slice(changedFiles, func(i, j int) bool { return changedFiles[i].Path < changedFiles[j].Path })
	return changedFiles, modified, removed, added, renamed
}

func collectFileSymbols(base, head *index.Index, baseSymbols, headSymbols []*index.Symbol, file changedFileDiff) (map[string]*index.Symbol, map[string]*index.Symbol, map[string]*index.Symbol, []renamePair) {
	localModified := map[string]*index.Symbol{}
	localRemoved := map[string]*index.Symbol{}
	localAdded := map[string]*index.Symbol{}
	if file.Status != ChangeRenamed || len(file.Hunks) > 0 {
		for _, hunk := range file.Hunks {
			collectHunkSymbols(head, baseSymbols, hunk.OldStart, hunk.OldLines, localModified, localRemoved, true)
			collectHunkSymbols(base, headSymbols, hunk.NewStart, hunk.NewLines, localModified, localAdded, false)
		}
	}
	return localModified, localRemoved, localAdded, pairRenames(file, localRemoved, localAdded)
}

// collectHunkSymbols records symbols overlapping one side of a hunk. IDs that
// exist on both sides are modifications; one-sided IDs become removal or
// addition candidates. preferOther stores the counterpart symbol (the head
// side when scanning base ranges) so modified entries always reference head
// metadata.
func collectHunkSymbols(other *index.Index, symbols []*index.Symbol, start, count int, modified, oneSided map[string]*index.Symbol, preferOther bool) {
	for _, sym := range overlappingSymbols(symbols, start, count) {
		if counterpart, ok := other.Symbols[sym.ID]; ok {
			if preferOther {
				modified[sym.ID] = counterpart
			} else {
				modified[sym.ID] = sym
			}
			continue
		}
		if _, ok := oneSided[sym.ID]; !ok {
			oneSided[sym.ID] = sym
		}
	}
}

func mergeFileSymbols(modified, removed, added map[string]*index.Symbol, renamed map[string]renamePair, localModified, localRemoved, localAdded map[string]*index.Symbol, pairs []renamePair) {
	for id, sym := range localModified {
		modified[id] = sym
		delete(removed, id)
		delete(added, id)
	}
	pairedBefore := map[string]bool{}
	pairedAfter := map[string]bool{}
	for _, pair := range pairs {
		pairedBefore[pair.before.ID] = true
		pairedAfter[pair.after.ID] = true
		renamed[pair.before.ID+"\x00"+pair.after.ID] = pair
	}
	for id, sym := range localRemoved {
		if !pairedBefore[id] {
			removed[id] = sym
		}
	}
	for id, sym := range localAdded {
		if !pairedAfter[id] {
			added[id] = sym
		}
	}
}

// pairRenames pairs removed and added symbols from the same hunk, preferring
// identical signatures. A one-to-one hunk with differing signatures is still a
// rename when the old name disappeared and the new name appeared together.
func pairRenames(file changedFileDiff, removed, added map[string]*index.Symbol) []renamePair {
	if len(removed) == 0 || len(added) == 0 {
		return nil
	}
	paired := map[string]bool{}
	pairs := make([]renamePair, 0)
	for _, hunk := range file.Hunks {
		if hunk.OldLines == 0 || hunk.NewLines == 0 {
			continue
		}
		oldCandidates := unpairedOverlaps(removed, hunk.OldStart, hunk.OldLines, paired)
		newCandidates := unpairedOverlaps(added, hunk.NewStart, hunk.NewLines, paired)
		if len(oldCandidates) == 0 || len(newCandidates) == 0 {
			continue
		}
		for _, before := range oldCandidates {
			for _, after := range newCandidates {
				if paired[before.ID] || paired[after.ID] {
					continue
				}
				if before.Kind == after.Kind && before.Signature == after.Signature {
					paired[before.ID] = true
					paired[after.ID] = true
					pairs = append(pairs, renamePair{before: before, after: after})
					break
				}
			}
		}
		oldCandidates = unpairedOverlaps(removed, hunk.OldStart, hunk.OldLines, paired)
		newCandidates = unpairedOverlaps(added, hunk.NewStart, hunk.NewLines, paired)
		if len(oldCandidates) == 1 && len(newCandidates) == 1 && oldCandidates[0].Kind == newCandidates[0].Kind {
			before, after := oldCandidates[0], newCandidates[0]
			paired[before.ID] = true
			paired[after.ID] = true
			pairs = append(pairs, renamePair{before: before, after: after})
		}
	}
	return pairs
}

func unpairedOverlaps(symbols map[string]*index.Symbol, start, count int, paired map[string]bool) []*index.Symbol {
	out := make([]*index.Symbol, 0, len(symbols))
	for id, sym := range symbols {
		if paired[id] {
			continue
		}
		if overlapsRange(sym, start, count) {
			out = append(out, sym)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].ID < out[j].ID
	})
	return out
}
