package tools

import (
	"fmt"
	"sort"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

// availableModuleNames returns every module name the index can resolve,
// including lightweight fixtures that populate symbols or packages without a
// module summary map.
func availableModuleNames(idx *index.Index) []string {
	if idx == nil {
		return nil
	}
	names := map[string]struct{}{}
	for name := range idx.Modules {
		if name != "" {
			names[name] = struct{}{}
		}
	}
	for _, sym := range idx.Symbols {
		if sym != nil && sym.ModuleArea != "" {
			names[sym.ModuleArea] = struct{}{}
		}
	}
	for _, pkg := range idx.Packages {
		if pkg != nil && pkg.ModuleArea != "" {
			names[pkg.ModuleArea] = struct{}{}
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// availablePackageNames returns sorted repository-relative package paths for
// unknown-package error messages.
func availablePackageNames(idx *index.Index) []string {
	if idx == nil {
		return nil
	}
	names := map[string]struct{}{}
	for pkg := range idx.Packages {
		name := idx.RelPath(pkg)
		if name == "" {
			name = pkg
		}
		names[name] = struct{}{}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// resolveModuleFilter resolves an optional module filter to a canonical module
// name and reports available names when it cannot. Empty input means no filter.
func resolveModuleFilter(idx *index.Index, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	name := strings.TrimPrefix(raw, "mod:")
	if resolved, ok := idx.ResolveModule(name); ok {
		return resolved, nil
	}
	for _, available := range availableModuleNames(idx) {
		if available == name {
			return available, nil
		}
	}
	return "", fmt.Errorf("module %q not found; available: %s", raw, strings.Join(availableModuleNames(idx), ", "))
}

// resolvePackageFilter resolves an optional package filter to a canonical
// package path and reports available names when it cannot. Empty input is
// resolved like index.ResolvePackage so required-package tools can default to
// the module root.
func resolvePackageFilter(idx *index.Index, raw string) (string, error) {
	normalized := strings.TrimPrefix(strings.TrimSpace(raw), "./")
	if resolved, ok := idx.ResolvePackage(normalized); ok {
		return resolved, nil
	}
	return "", fmt.Errorf("package not found: %s; available: %s", raw, strings.Join(availablePackageNames(idx), ", "))
}
