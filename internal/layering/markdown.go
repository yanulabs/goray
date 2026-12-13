package layering

import (
	"fmt"
	"sort"
	"strings"
)

// Markdown renders a report section suitable for appending to a document.
func Markdown(report Report) string {
	return markdown(report, "## Architecture Rules")
}

// MarkdownDocument renders a standalone Markdown document.
func MarkdownDocument(report Report) string {
	return markdown(report, "# Architecture Rules")
}

func markdown(report Report, heading string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", heading)
	if !report.Configured {
		fmt.Fprintf(&b, "No `%s` architecture rules config found.\n", DefaultConfigFile)
		return b.String()
	}
	fmt.Fprintf(&b, "- Config: `%s`\n", report.ConfigPath)
	layers := make([]string, 0, len(report.Rules.Layers))
	for name := range report.Rules.Layers {
		layers = append(layers, name)
	}
	sort.Strings(layers)
	fmt.Fprintf(&b, "- Layers: %d", len(layers))
	if len(layers) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(layers, ", "))
	}
	fmt.Fprintf(&b, "\n- Deny rules: %d\n- Allow rules: %d\n- Violations: %d\n",
		len(report.Rules.Deny), len(report.Rules.Allow), report.Total)

	if rules := RuleSummary(report.Rules); len(rules) > 0 {
		b.WriteString("\n### Rules\n\n")
		for _, rule := range rules {
			fmt.Fprintf(&b, "- %s\n", rule)
		}
	}

	b.WriteString("\n### Violations\n\n")
	if len(report.Violations) == 0 {
		b.WriteString("- None\n")
	}
	for _, violation := range report.Violations {
		suffix := ""
		if violation.Test {
			suffix = " [test]"
		}
		fmt.Fprintf(&b, "- `%s`: `%s` -> `%s` at `%s:%d`%s\n",
			violation.Rule, violation.From, violation.To, violation.File, violation.Line, suffix)
		if violation.Message != "" {
			fmt.Fprintf(&b, "  - %s\n", violation.Message)
		}
	}
	if report.Truncated {
		fmt.Fprintf(&b, "\n> Showing the first %d violations; total %d.\n", len(report.Violations), report.Total)
	}
	return b.String()
}
