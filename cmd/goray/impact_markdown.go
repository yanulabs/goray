package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/yanulabs/goray/internal/diff"
)

func printImpactMarkdown(w io.Writer, report diff.ChangeImpactReport) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# goray impact: `%s` vs working tree\n\n", report.BaseRef)
	if report.Partial {
		fmt.Fprintf(&b, "> **Partial index:** %d package(s) excluded: %s\n\n", len(report.ExcludedPackages), strings.Join(report.ExcludedPackages, ", "))
	}
	if report.BaseCommit != "" || report.Head != "" {
		fmt.Fprintf(&b, "Base `%s` -> head `%s`.\n\n", shortCommit(report.BaseCommit), shortCommit(report.Head))
	}

	fmt.Fprintf(&b, "| Metric | Count |\n|---|---:|\n")
	metric := func(name string, value int) {
		fmt.Fprintf(&b, "| %s | %d |\n", name, value)
	}
	metric("Changed files", report.Summary.ChangedFiles)
	metric("Changed symbols", report.Summary.ChangedSymbols)
	metric("Added", report.Summary.Added)
	metric("Modified", report.Summary.Modified)
	metric("Removed", report.Summary.Removed)
	metric("Renamed", report.Summary.Renamed)
	metric("Exported API", report.Summary.ExportedAPI)
	metric("Breaking API", report.Summary.BreakingAPI)
	metric("Tests", report.Summary.Tests)
	metric("Untested changes", report.Summary.UntestedChanges)

	writeImpactFilesMarkdown(&b, report.ChangedFiles)
	writeImpactSymbolsMarkdown(&b, report.Changes)
	if report.Truncated {
		fmt.Fprintf(&b, "\nShowing %d of %d changed symbols; pass `--offset %d` for the next page.\n",
			report.Returned, report.TotalChanges, report.NextOffset)
	}
	writeImpactTestsMarkdown(&b, report)
	writeImpactAPIMarkdown(&b, report.BreakingAPI)
	_, err := io.WriteString(w, b.String())
	return err
}

func writeImpactFilesMarkdown(b *strings.Builder, files []diff.ChangedFile) {
	fmt.Fprintf(b, "\n## Changed files\n\n")
	if len(files) == 0 {
		b.WriteString("No changed files.\n")
		return
	}
	b.WriteString("| File | Status | + | - | Symbols |\n|---|---|---:|---:|---:|\n")
	for _, file := range files {
		label := file.Path
		if file.OldPath != "" && file.OldPath != file.Path {
			label = file.OldPath + " -> " + file.Path
		}
		fmt.Fprintf(b, "| `%s` | %s | %d | %d | %d |\n", label, file.Status, file.AddedLines, file.RemovedLines, len(file.Symbols))
	}
}

func writeImpactSymbolsMarkdown(b *strings.Builder, changes []diff.ChangedSymbol) {
	fmt.Fprintf(b, "\n## Changed symbols\n\n")
	if len(changes) == 0 {
		b.WriteString("No changed symbols.\n")
		return
	}
	for _, change := range changes {
		fmt.Fprintf(b, "### `%s` (%s) `%s:%d`\n\n", change.Name, change.Change, change.File, change.Line)
		switch {
		case change.Before != nil && change.After != nil && change.Before.Signature != change.After.Signature:
			fmt.Fprintf(b, "- Signature: `%s` -> `%s`\n", change.Before.Signature, change.After.Signature)
		case change.After != nil:
			fmt.Fprintf(b, "- Signature: `%s`\n", change.After.Signature)
		case change.Before != nil:
			fmt.Fprintf(b, "- Signature: `%s`\n", change.Before.Signature)
		}
		if change.Before != nil && change.After != nil && change.Before.Name != change.After.Name {
			fmt.Fprintf(b, "- Renamed: `%s` -> `%s`\n", change.Before.Name, change.After.Name)
		}
		api := "no"
		if change.ExportedAPI {
			api = "yes"
		}
		if change.BreakingAPI {
			b.WriteString("- Exported API: yes (breaking)\n")
		} else {
			fmt.Fprintf(b, "- Exported API: %s\n", api)
		}
		fmt.Fprintf(b, "- Direct references: %d\n", len(change.Impact.DirectReferences))
		callers := len(change.Impact.TransitiveCallers)
		if change.Truncated {
			fmt.Fprintf(b, "- Transitive callers: %d (truncated)\n", callers)
		} else {
			fmt.Fprintf(b, "- Transitive callers: %d\n", callers)
		}
		if len(change.Impact.Implementations) > 0 {
			names := make([]string, 0, len(change.Impact.Implementations))
			for _, impl := range change.Impact.Implementations {
				names = append(names, impl.Name)
			}
			fmt.Fprintf(b, "- Implementations: %s\n", strings.Join(names, ", "))
		}
		if len(change.Tests) == 0 {
			b.WriteString("- Tests: none (untested)\n")
		} else {
			names := make([]string, 0, len(change.Tests))
			for _, test := range change.Tests {
				names = append(names, test.Name)
			}
			fmt.Fprintf(b, "- Tests: %s\n", strings.Join(names, ", "))
		}
		b.WriteString("\n")
	}
}

func writeImpactTestsMarkdown(b *strings.Builder, report diff.ChangeImpactReport) {
	fmt.Fprintf(b, "\n## Tests to run\n\n")
	if len(report.Tests) == 0 {
		b.WriteString("No test entry points statically reach the changed symbols.\n")
	} else {
		b.WriteString("| Test | Package | File | Changed symbols |\n|---|---|---|---|\n")
		for _, test := range report.Tests {
			fmt.Fprintf(b, "| `%s` | `%s` | `%s:%d` | %d |\n",
				test.Name, test.Package, test.File, test.Line, len(test.Symbols))
		}
		if report.Suggested != "" {
			fmt.Fprintf(b, "\n```sh\n%s\n```\n", report.Suggested)
		}
	}
	if len(report.UntestedChanges) > 0 {
		fmt.Fprintf(b, "\nUntested changed symbols (%d):\n", len(report.UntestedChanges))
		for _, id := range report.UntestedChanges {
			fmt.Fprintf(b, "- `%s`\n", id)
		}
	}
}

func writeImpactAPIMarkdown(b *strings.Builder, api diff.API) {
	fmt.Fprintf(b, "\n## Breaking API\n\n- Removed: %d\n- Modified: %d\n- Added: %d\n",
		len(api.Removed), len(api.Modified), len(api.Added))
	for _, change := range api.Removed {
		fmt.Fprintf(b, "- removed `%s` (%s:%d)\n", change.Name, change.File, change.Line)
	}
	for _, change := range api.Modified {
		fmt.Fprintf(b, "- modified `%s` (%s:%d): `%s` -> `%s`\n", change.Name, change.File, change.Line, change.Before, change.After)
	}
	for _, change := range api.Added {
		fmt.Fprintf(b, "- added `%s` (%s:%d)\n", change.Name, change.File, change.Line)
	}
}
