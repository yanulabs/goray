package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/yanulabs/goray/internal/tools"
)

// splitPolicyList accepts the comma- or whitespace-separated list syntax used
// by the serve policy flags. Empty entries are ignored.
func splitPolicyList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
}

// uniqueStrings removes duplicates while preserving argument order.
func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// validateServePolicy resolves tool allow/deny lists and canonicalizes allowed
// roots. Unknown tool names are usage errors so a typo cannot silently widen a
// restriction, and read-only mode refuses to enable a tool it removes.
func validateServePolicy(opts *serveOptions) error {
	known := make(map[string]bool)
	for _, name := range tools.KnownToolNames() {
		known[name] = true
	}
	if len(opts.enableTools) > 0 && len(opts.disableTools) > 0 {
		return usagef("--enable-tools and --disable-tools are mutually exclusive")
	}
	for _, name := range opts.enableTools {
		if !known[name] {
			return usagef("unknown tool %q in --enable-tools; available tools: %s", name, strings.Join(tools.KnownToolNames(), ", "))
		}
	}
	for _, name := range opts.disableTools {
		if !known[name] {
			return usagef("unknown tool %q in --disable-tools; available tools: %s", name, strings.Join(tools.KnownToolNames(), ", "))
		}
	}
	if opts.readOnly {
		removed := make(map[string]bool)
		for _, name := range tools.ReadOnlyTools() {
			removed[name] = true
		}
		for _, name := range opts.enableTools {
			if removed[name] {
				return usagef("--read-only cannot enable tool %q; remove it from --enable-tools", name)
			}
		}
	}
	roots, err := canonicalAllowedRoots(opts.allowedRoots)
	if err != nil {
		return usagef("%s", err)
	}
	opts.allowedRoots = roots
	return nil
}

// canonicalAllowedRoots resolves every path to an absolute, symlink-free
// directory. Relative paths are resolved against the current working directory.
func canonicalAllowedRoots(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	roots := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("--allowed-roots: resolve %q: %w", path, err)
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, fmt.Errorf("--allowed-roots: resolve %q: %w", path, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("--allowed-roots: stat %q: %w", path, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("--allowed-roots: %q is not a directory", path)
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		roots = append(roots, resolved)
	}
	return roots, nil
}

// rootWithinAllowed reports whether root equals an allowed directory or lives
// beneath one. Both values are expected to be canonical paths. An empty list is
// unrestricted.
func rootWithinAllowed(root string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, base := range allowed {
		rel, err := filepath.Rel(base, root)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

// checkAllowedRoot rejects a resolved project root outside the configured
// trees. The message names the restriction so MCP and report clients can show
// an actionable error.
func checkAllowedRoot(root string, allowed []string) error {
	if rootWithinAllowed(root, allowed) {
		return nil
	}
	return fmt.Errorf("project root %s is outside --allowed-roots (%s)", root, strings.Join(allowed, ", "))
}
