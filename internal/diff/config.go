package diff

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yanulabs/goray/internal/layering"
)

// DefaultBaselineFile is the baseline snapshot used when neither .goray.yml
// nor --baseline selects another path. Relative baseline paths in a config
// file resolve against the config file directory; relative --baseline paths
// resolve against the indexed root.
const DefaultBaselineFile = ".goray-baseline.json"

const baselineVersion = 1

// diffSettings is the effective diff configuration after merging .goray.yml
// with explicit caller overrides.
type diffSettings struct {
	failOn            []string
	hotspotComplexity int
	ignore            *layering.GlobMatcher
	baselinePath      string
	baselineDisplay   string
	baselineRequired  bool
	writeBaseline     bool
}

func resolveDiffSettings(opts Options, cfg layering.Config, configPath string, configured bool, root string) (diffSettings, error) {
	settings := diffSettings{
		hotspotComplexity: DefaultHotspotComplexity,
		writeBaseline:     opts.WriteBaseline,
	}
	if opts.FailOnSet || len(opts.FailOn) > 0 {
		gates, err := NormalizeGates(opts.FailOn)
		if err != nil {
			return diffSettings{}, &UsageError{Message: fmt.Sprintf("invalid fail_on: %v", err)}
		}
		settings.failOn = gates
	} else if configured && len(cfg.Diff.FailOn) > 0 {
		gates, err := NormalizeGates([]string(cfg.Diff.FailOn))
		if err != nil {
			return diffSettings{}, &UsageError{Message: fmt.Sprintf("invalid config: diff.fail_on: %v", err)}
		}
		settings.failOn = gates
	}

	if cfg.Diff.HotspotComplexity != nil {
		if *cfg.Diff.HotspotComplexity < 1 {
			return diffSettings{}, &UsageError{Message: fmt.Sprintf("invalid config: diff.hotspot_complexity must be >= 1 (got %d)", *cfg.Diff.HotspotComplexity)}
		}
		settings.hotspotComplexity = *cfg.Diff.HotspotComplexity
	}
	if opts.HotspotComplexity < 0 {
		return diffSettings{}, &UsageError{Message: fmt.Sprintf("hotspot complexity must be >= 1 (got %d)", opts.HotspotComplexity)}
	}
	if opts.HotspotComplexity > 0 {
		settings.hotspotComplexity = opts.HotspotComplexity
	}

	ignoreGlobs := []string(cfg.Ignore)
	if opts.IgnoreSet || len(opts.Ignore) > 0 {
		ignoreGlobs = opts.Ignore
	}
	if len(ignoreGlobs) > 0 {
		matcher, err := layering.NewGlobMatcher(ignoreGlobs)
		if err != nil {
			return diffSettings{}, &UsageError{Message: fmt.Sprintf("invalid ignore globs: %v", err)}
		}
		settings.ignore = matcher
	}

	baselinePath, display, required, err := resolveBaselinePath(opts, cfg, configPath, configured, root)
	if err != nil {
		return diffSettings{}, err
	}
	settings.baselinePath = baselinePath
	settings.baselineDisplay = display
	settings.baselineRequired = required
	if settings.writeBaseline && settings.baselinePath == "" {
		return diffSettings{}, &UsageError{Message: "--write-baseline requires a baseline path (set baseline in .goray.yml or pass --baseline)"}
	}
	return settings, nil
}

func resolveBaselinePath(opts Options, cfg layering.Config, configPath string, configured bool, root string) (path, display string, required bool, err error) {
	if opts.BaselinePathSet {
		raw := strings.TrimSpace(filepath.ToSlash(opts.BaselinePath))
		if raw == "" {
			return "", "", false, nil
		}
		resolved := filepath.FromSlash(raw)
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(root, resolved)
		}
		return filepath.Clean(resolved), raw, true, nil
	}
	if configured && strings.TrimSpace(cfg.Baseline) != "" {
		raw := strings.TrimSpace(filepath.ToSlash(cfg.Baseline))
		if diffBaselineIsAbsoluteOrVolume(raw) {
			return "", "", false, &UsageError{Message: fmt.Sprintf("invalid config: baseline %q must be relative to the repository (absolute and volume-qualified paths are not allowed)", cfg.Baseline)}
		}
		resolved := filepath.FromSlash(raw)
		baseDir := root
		if strings.TrimSpace(configPath) != "" {
			baseDir = filepath.Dir(configPath)
		}
		resolved = filepath.Clean(filepath.Join(baseDir, resolved))
		enclosingRoot := enclosingWorktreeRoot(root)
		canonicalRoot, canonErr := canonicalPath(enclosingRoot)
		if canonErr != nil {
			return "", "", false, &UsageError{Message: fmt.Sprintf("invalid config: cannot resolve repository root %s: %v", enclosingRoot, canonErr)}
		}
		canonicalBaseline, canonErr := canonicalPath(resolved)
		if canonErr != nil {
			return "", "", false, &UsageError{Message: fmt.Sprintf("invalid config: cannot resolve baseline %q: %v", cfg.Baseline, canonErr)}
		}
		if !pathWithinRoot(canonicalRoot, canonicalBaseline) {
			return "", "", false, &UsageError{Message: fmt.Sprintf("invalid config: baseline %q resolves outside repository root %s", cfg.Baseline, enclosingRoot)}
		}
		return resolved, raw, true, nil
	}
	defaultPath := filepath.Join(root, DefaultBaselineFile)
	if opts.WriteBaseline {
		return filepath.Clean(defaultPath), DefaultBaselineFile, false, nil
	}
	if info, statErr := os.Stat(defaultPath); statErr == nil && !info.IsDir() {
		return filepath.Clean(defaultPath), DefaultBaselineFile, false, nil
	}
	return "", "", false, nil
}

// diffBaselineIsAbsoluteOrVolume reports whether a config-sourced baseline path
// is absolute or volume-qualified on any supported platform.
func diffBaselineIsAbsoluteOrVolume(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	if filepath.IsAbs(path) || filepath.VolumeName(path) != "" {
		return true
	}
	slashed := strings.ReplaceAll(filepath.ToSlash(path), "\\", "/")
	if strings.HasPrefix(slashed, "/") {
		return true
	}
	if len(slashed) >= 2 && slashed[1] == ':' {
		first := slashed[0]
		if (first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') {
			return true
		}
	}
	return false
}

// enclosingWorktreeRoot returns the canonical directory containing the .git
// entry enclosing root, or root itself when no git root is present.
func enclosingWorktreeRoot(root string) string {
	canonical, err := canonicalPath(root)
	if err != nil {
		canonical = filepath.Clean(root)
	}
	cur := canonical
	for {
		if _, statErr := os.Lstat(filepath.Join(cur, ".git")); statErr == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return canonical
		}
		cur = parent
	}
}

// canonicalPath resolves symlinks in path. When path (or a trailing component)
// does not exist yet, the deepest existing ancestor is canonicalized and the
// remaining components are appended.
func canonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(abs); resolveErr == nil {
		return resolved, nil
	}
	var suffix []string
	cur := abs
	for {
		if resolved, resolveErr := filepath.EvalSymlinks(cur); resolveErr == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
}

func pathWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type baselineDocument struct {
	Version  int               `json:"version"`
	Findings []baselineFinding `json:"findings"`
}

type baselineFinding struct {
	Kind string   `json:"kind"`
	Key  []string `json:"key"`
}

func loadBaseline(path string, required bool) (*baselineDocument, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !required {
			return nil, nil
		}
		return nil, &UsageError{Message: fmt.Sprintf("cannot read baseline %s: %v", path, err)}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var doc baselineDocument
	if err := decoder.Decode(&doc); err != nil {
		return nil, &UsageError{Message: fmt.Sprintf("invalid baseline %s: %v", path, err)}
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, &UsageError{Message: fmt.Sprintf("invalid baseline %s: multiple JSON values are not supported", path)}
		}
		return nil, &UsageError{Message: fmt.Sprintf("invalid baseline %s: %v", path, err)}
	}
	if doc.Version != baselineVersion {
		return nil, &UsageError{Message: fmt.Sprintf("invalid baseline %s: unsupported version %d (want %d)", path, doc.Version, baselineVersion)}
	}
	for i, finding := range doc.Findings {
		if strings.TrimSpace(finding.Kind) == "" {
			return nil, &UsageError{Message: fmt.Sprintf("invalid baseline %s: findings[%d] has no kind", path, i)}
		}
		if len(finding.Key) == 0 {
			return nil, &UsageError{Message: fmt.Sprintf("invalid baseline %s: findings[%d] has an empty key", path, i)}
		}
	}
	return &doc, nil
}

func writeBaseline(path string, findings []baselineFinding) error {
	if path == "" {
		return errors.New("baseline path is empty")
	}
	doc := baselineDocument{
		Version:  baselineVersion,
		Findings: sortedBaselineFindings(findings),
	}
	if doc.Findings == nil {
		doc.Findings = []baselineFinding{}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create baseline directory: %w", err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".goray-baseline-*.tmp")
	if err != nil {
		return fmt.Errorf("write baseline %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write baseline %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write baseline %s: %w", path, err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("write baseline %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("write baseline %s: %w", path, err)
	}
	cleanup = false
	return nil
}
