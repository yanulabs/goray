package index

import (
	"runtime"
	"sort"
	"strings"
)

// BuildOptions controls package loading.
type BuildOptions struct {
	// Tags is the normalized set of Go build tags passed to the loader.
	Tags []string
	// Workspace enables multi-module go.work indexing. When false, a root
	// directory that contains go.work but no go.mod is auto-detected.
	Workspace bool
	// ReleaseArtifacts drops type-checked package artifacts after the index is
	// built. Long-running servers should enable this to avoid retaining every
	// AST and go/types graph; subsequent watched changes use a full rebuild.
	ReleaseArtifacts bool
	// Partial builds an index from production packages that type-checked when
	// other packages fail, excluding failed packages and their reverse
	// importers. Strict builds (false) return a *LoadError instead.
	Partial bool
	// GOOS and GOARCH select the target platform passed to the package
	// loader (via the go list environment). Empty values mean the host
	// platform; builds normalize them to the effective target so equivalent
	// requests share cache keys. Platform-suffixed files (for example
	// x_windows.go) are only indexed for their matching target (#113).
	GOOS   string
	GOARCH string
	// CoverProfile optionally selects a Go cover profile (go test
	// -coverprofile output) used to compute executed statement coverage for
	// indexed functions. Missing, unreadable, malformed, or stale profiles
	// produce warnings on the snapshot instead of failing the build.
	CoverProfile string
	// CoverProfiles optionally lists additional profiles to merge with
	// CoverProfile. Blocks from multiple packages and -coverpkg runs merge by
	// file position.
	CoverProfiles []string
}

// normalizeTarget fills unset GOOS/GOARCH from the host platform so the
// effective target is always explicit on the built snapshot.
func normalizeTarget(opts BuildOptions) BuildOptions {
	opts.GOOS = strings.TrimSpace(opts.GOOS)
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	opts.GOARCH = strings.TrimSpace(opts.GOARCH)
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	return opts
}

// NormalizeTags splits comma- or space-separated tags, trims, deduplicates,
// and sorts them so equivalent tag sets produce identical cache keys.
func NormalizeTags(raw []string) []string {
	seen := map[string]struct{}{}
	for _, value := range raw {
		for _, tag := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n'
		}) {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			seen[tag] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for tag := range seen {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}
