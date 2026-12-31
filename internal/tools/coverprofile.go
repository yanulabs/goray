package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resolveRequestCoverProfiles validates per-call cover profile paths against
// the server's allowed roots. When no allowed roots are configured paths are
// returned unchanged so the profile loader keeps its historical resolution.
// With allowed roots, relative paths resolve against the project root and only
// fall back to the process working directory when that candidate is itself
// within an allowed root; the returned paths are absolute and symlink-resolved
// so the loader cannot later fall back to an unvalidated cwd path.
func (t *toolset) resolveRequestCoverProfiles(paths []string, root string) ([]string, error) {
	if len(paths) == 0 || len(t.allowedRoots) == 0 {
		return paths, nil
	}
	allowed := make([]string, 0, len(t.allowedRoots))
	for _, base := range t.allowedRoots {
		if resolved, ok := canonicalPath(base); ok {
			allowed = append(allowed, resolved)
		}
	}
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		resolved, err := resolveCoverProfileForPolicy(raw, root, allowed)
		if err != nil {
			return nil, err
		}
		out = append(out, resolved)
	}
	return out, nil
}

func resolveCoverProfileForPolicy(raw, root string, allowed []string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" {
		return "", nil
	}
	if filepath.IsAbs(path) {
		candidate := filepath.Clean(path)
		resolved, _ := canonicalPath(candidate)
		if !pathWithinAllowedRoots(resolved, allowed) {
			return "", coverProfileAllowedRootsError(raw, allowed)
		}
		return resolved, nil
	}
	local := filepath.FromSlash(path)
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("invalid cover profile path %q: relative paths must stay within the project root", raw)
	}

	bases := make([]string, 0, 2)
	if strings.TrimSpace(root) != "" {
		bases = append(bases, root)
	}
	if cwd, err := os.Getwd(); err == nil {
		bases = append(bases, cwd)
	}
	seen := map[string]bool{}
	fallback := ""
	for _, base := range bases {
		absBase, err := filepath.Abs(base)
		if err != nil {
			continue
		}
		absBase = filepath.Clean(absBase)
		if seen[absBase] {
			continue
		}
		seen[absBase] = true
		candidate := filepath.Join(absBase, local)
		if _, statErr := os.Stat(candidate); statErr == nil {
			resolved, _ := canonicalPath(candidate)
			if !pathWithinAllowedRoots(resolved, allowed) {
				return "", coverProfileAllowedRootsError(raw, allowed)
			}
			return resolved, nil
		}
		resolved, _ := canonicalPath(candidate)
		if fallback == "" {
			if !pathWithinAllowedRoots(resolved, allowed) {
				return "", coverProfileAllowedRootsError(raw, allowed)
			}
			fallback = resolved
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", coverProfileAllowedRootsError(raw, allowed)
}

// canonicalPath returns an absolute symlink-resolved path. Missing trailing
// components are allowed: the deepest existing ancestor is resolved and the
// remaining components are reattached, which keeps nonexistent profiles inside
// an allowed root while still rejecting symlinked parents that escape it.
func canonicalPath(path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, true
	}
	missing := make([]string, 0, 4)
	current := abs
	for {
		parent := filepath.Dir(current)
		if parent == current {
			return abs, true
		}
		missing = append(missing, filepath.Base(current))
		current = parent
		resolved, err := filepath.EvalSymlinks(current)
		if err != nil {
			continue
		}
		for i := len(missing) - 1; i >= 0; i-- {
			resolved = filepath.Join(resolved, missing[i])
		}
		return resolved, true
	}
}

func pathWithinAllowedRoots(path string, allowed []string) bool {
	for _, base := range allowed {
		rel, err := filepath.Rel(base, path)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

func coverProfileAllowedRootsError(raw string, allowed []string) error {
	return fmt.Errorf("coverprofile %s is outside --allowed-roots (%s)", raw, strings.Join(allowed, ", "))
}
