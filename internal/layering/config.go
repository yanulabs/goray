// Package layering evaluates declarative architecture dependency rules from a
// .goray.yml config file against package import edges.
package layering

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultConfigFile is the config name searched for from the indexed root up to
// the enclosing repository root. DefaultJSONConfigFile is checked when the YAML
// name is absent; JSON is valid YAML, so both share one schema and parser.
const (
	DefaultConfigFile     = ".goray.yml"
	DefaultJSONConfigFile = ".goray.json"
)

// MaxViolations bounds one evaluation. Total reports the untruncated count.
const MaxViolations = 1000

// Config is the .goray.yml document: architecture layering rules plus optional
// diff gates, thresholds, ignores, and baseline settings. All sections are
// optional so rules-only and diff-only files are both valid.
type Config struct {
	Rules    Rules      `yaml:"rules" json:"rules"`
	Diff     DiffConfig `yaml:"diff,omitempty" json:"diff,omitempty"`
	Ignore   StringList `yaml:"ignore,omitempty" json:"ignore,omitempty"`
	Baseline string     `yaml:"baseline,omitempty" json:"baseline,omitempty"`
}

// DiffConfig holds defaults for goray diff. Explicit CLI flags and MCP
// arguments override these values.
type DiffConfig struct {
	// FailOn lists the gates that fail a diff when triggered.
	FailOn StringList `yaml:"fail_on,omitempty" json:"fail_on,omitempty"`
	// HotspotComplexity is the minimum cyclomatic complexity for an untested
	// function to count as a hotspot. Nil selects the default (10).
	HotspotComplexity *int `yaml:"hotspot_complexity,omitempty" json:"hotspot_complexity,omitempty"`
}

// StringList accepts either a scalar string or a YAML/JSON sequence of
// strings. Comma- and whitespace-separated fail_on values are split later by
// NormalizeDiffGates; ignore globs are used verbatim.
type StringList []string

// UnmarshalYAML implements yaml.Unmarshaler for StringList.
func (l *StringList) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		if value.Tag == "!!null" {
			*l = nil
			return nil
		}
		var item string
		if err := value.Decode(&item); err != nil {
			return err
		}
		*l = StringList{item}
		return nil
	case yaml.SequenceNode:
		var items []string
		if err := value.Decode(&items); err != nil {
			return err
		}
		*l = StringList(items)
		return nil
	case yaml.DocumentNode, yaml.MappingNode, yaml.AliasNode:
		return fmt.Errorf("line %d: expected a string or a list of strings", value.Line)
	default:
		return fmt.Errorf("line %d: expected a string or a list of strings", value.Line)
	}
}

// DiffGateNames lists every supported diff fail_on gate in canonical order.
var DiffGateNames = []string{
	"cycles", "dead_code", "dead_code_unreachable", "breaking_api",
	"undocumented_api", "untested_hotspots", "layering",
}

// ValidDiffGate reports whether gate is a supported diff fail_on gate.
func ValidDiffGate(gate string) bool {
	for _, name := range DiffGateNames {
		if gate == name {
			return true
		}
	}
	return false
}

// NormalizeDiffGates accepts comma-, space-, or tab-separated gate names,
// validates each, and collapses duplicates while preserving first-seen order.
func NormalizeDiffGates(values []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		for _, gate := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n'
		}) {
			if gate == "" || seen[gate] {
				continue
			}
			if !ValidDiffGate(gate) {
				return nil, fmt.Errorf("unknown fail_on gate %q (use %s)", gate, strings.Join(DiffGateNames, ", "))
			}
			seen[gate] = true
			out = append(out, gate)
		}
	}
	return out, nil
}

// Rules declares named layers plus allow/deny dependency rules.
type Rules struct {
	Layers map[string][]string `yaml:"layers" json:"layers"`
	Deny   []Rule              `yaml:"deny,omitempty" json:"deny,omitempty"`
	Allow  []Rule              `yaml:"allow,omitempty" json:"allow,omitempty"`
	// NoTestOnlyImports rejects production import sites whose target package
	// has no production files (for example a test-only support package).
	NoTestOnlyImports bool `yaml:"no_test_only_imports,omitempty" json:"no_test_only_imports,omitempty"`
}

// Rule forbids (deny) or exempts (allow) dependency edges from one layer to
// another. IncludeTests defaults to true when omitted.
type Rule struct {
	Name         string `yaml:"name,omitempty" json:"name"`
	From         string `yaml:"from" json:"from"`
	To           string `yaml:"to" json:"to"`
	Message      string `yaml:"message,omitempty" json:"message,omitempty"`
	IncludeTests *bool  `yaml:"include_tests,omitempty" json:"include_tests,omitempty"`
}

// IncludesTest reports whether the rule applies to a test import site.
func (r Rule) IncludesTest(test bool) bool {
	if !test {
		return true
	}
	return r.IncludeTests == nil || *r.IncludeTests
}

// ConfigError marks an invalid or unreadable config. Callers map it to a usage
// error (exit 2).
type ConfigError struct {
	Path string
	Err  error
}

func (e *ConfigError) Error() string {
	if e.Path == "" {
		return e.Err.Error()
	}
	return fmt.Sprintf("%s: %v", e.Path, e.Err)
}

// Unwrap exposes the underlying parse or validation error.
func (e *ConfigError) Unwrap() error { return e.Err }

// Load resolves an explicit config path or searches for .goray.yml (then
// .goray.json) from root upward. The boolean reports whether a config file was
// found. A missing default config is not an error; an explicit or unreadable
// path is.
func Load(root, explicit string) (Config, string, bool, error) {
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	if strings.TrimSpace(explicit) != "" {
		path := explicit
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		cfg, err := LoadFile(path)
		if err != nil {
			return Config{}, "", false, err
		}
		return cfg, path, true, nil
	}
	path, ok := FindConfig(root)
	if !ok {
		return Config{}, "", false, nil
	}
	cfg, err := LoadFile(path)
	if err != nil {
		return Config{}, "", false, err
	}
	return cfg, path, true, nil
}

// FindConfig searches root and its parents for .goray.yml or .goray.json,
// stopping after the first directory that contains a .git entry (the
// repository root). In each directory .goray.yml wins over .goray.json.
func FindConfig(root string) (string, bool) {
	dir, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	if resolved, resolveErr := filepath.EvalSymlinks(dir); resolveErr == nil {
		dir = resolved
	}
	if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	for {
		for _, name := range []string{DefaultConfigFile, DefaultJSONConfigFile} {
			candidate := filepath.Join(dir, name)
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				return candidate, true
			}
		}
		if _, statErr := os.Stat(filepath.Join(dir, ".git")); statErr == nil {
			return "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// LoadFile parses and statically validates one YAML config file. Unknown keys
// and multiple documents are rejected.
func LoadFile(path string) (Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return Config{}, &ConfigError{Path: path, Err: err}
	}
	defer func() { _ = file.Close() }()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	var cfg Config
	if err := decoder.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			cfg = Config{Rules: emptyRules()}
		} else {
			return Config{}, &ConfigError{Path: path, Err: err}
		}
	} else {
		var extra any
		if extraErr := decoder.Decode(&extra); !errors.Is(extraErr, io.EOF) {
			if extraErr == nil {
				return Config{}, &ConfigError{Path: path, Err: errors.New("multiple YAML documents are not supported")}
			}
			return Config{}, &ConfigError{Path: path, Err: extraErr}
		}
	}
	cfg = cfg.normalize()
	if err := cfg.validate(); err != nil {
		return Config{}, &ConfigError{Path: path, Err: err}
	}
	return cfg, nil
}

func emptyRules() Rules {
	return Rules{Layers: map[string][]string{}, Deny: []Rule{}, Allow: []Rule{}}
}

func (c Config) normalize() Config {
	out := Config{
		Rules: Rules{
			Layers:            make(map[string][]string, len(c.Rules.Layers)),
			Deny:              make([]Rule, 0, len(c.Rules.Deny)),
			Allow:             make([]Rule, 0, len(c.Rules.Allow)),
			NoTestOnlyImports: c.Rules.NoTestOnlyImports,
		},
		Diff: DiffConfig{
			FailOn: make(StringList, 0, len(c.Diff.FailOn)),
		},
		Ignore:   make(StringList, 0, len(c.Ignore)),
		Baseline: normalizeGlob(c.Baseline),
	}
	for name, globs := range c.Rules.Layers {
		cleaned := make([]string, 0, len(globs))
		for _, glob := range globs {
			glob = normalizeGlob(glob)
			if glob != "" {
				cleaned = append(cleaned, glob)
			}
		}
		out.Rules.Layers[name] = cleaned
	}
	out.Rules.Deny = normalizeRules(c.Rules.Deny)
	out.Rules.Allow = normalizeRules(c.Rules.Allow)
	for _, value := range c.Diff.FailOn {
		if value = strings.TrimSpace(value); value != "" {
			out.Diff.FailOn = append(out.Diff.FailOn, value)
		}
	}
	if c.Diff.HotspotComplexity != nil {
		value := *c.Diff.HotspotComplexity
		out.Diff.HotspotComplexity = &value
	}
	for _, glob := range c.Ignore {
		out.Ignore = append(out.Ignore, normalizeGlob(glob))
	}
	return out
}

func normalizeRules(rules []Rule) []Rule {
	out := make([]Rule, 0, len(rules))
	for _, rule := range rules {
		rule.Name = strings.TrimSpace(rule.Name)
		rule.From = strings.TrimSpace(rule.From)
		rule.To = strings.TrimSpace(rule.To)
		rule.Message = strings.TrimSpace(rule.Message)
		if rule.Name == "" && rule.From != "" && rule.To != "" {
			rule.Name = rule.From + "->" + rule.To
		}
		out = append(out, rule)
	}
	return out
}

func normalizeGlob(glob string) string {
	glob = strings.TrimSpace(filepath.ToSlash(glob))
	glob = strings.TrimPrefix(glob, "./")
	return glob
}

// isAbsoluteOrVolumePath reports whether path is absolute or volume-qualified
// on any supported platform. Config-sourced baseline paths must be relative so
// they cannot point outside the repository or worktree.
func isAbsoluteOrVolumePath(path string) bool {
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

func (c Config) validate() error {
	for name, globs := range c.Rules.Layers {
		if name == "" {
			return errors.New("layer name must not be empty")
		}
		if name == "*" {
			return errors.New(`layer name "*" is reserved for rule references`)
		}
		if name != strings.TrimSpace(name) {
			return fmt.Errorf("layer name %q has surrounding whitespace", name)
		}
		if len(globs) == 0 {
			return fmt.Errorf("layer %q must declare at least one package or module glob", name)
		}
		for _, glob := range globs {
			if glob == "" {
				return fmt.Errorf("layer %q contains an empty glob", name)
			}
			if _, err := compileGlob(glob); err != nil {
				return fmt.Errorf("layer %q has invalid glob %q: %w", name, glob, err)
			}
		}
	}
	names := map[string]bool{}
	for i, rule := range c.Rules.Deny {
		if err := validateRule("deny", i, rule, c.Rules.Layers, names); err != nil {
			return err
		}
	}
	for i, rule := range c.Rules.Allow {
		if err := validateRule("allow", i, rule, c.Rules.Layers, names); err != nil {
			return err
		}
	}
	if c.Diff.HotspotComplexity != nil && *c.Diff.HotspotComplexity < 1 {
		return fmt.Errorf("diff.hotspot_complexity must be >= 1 (got %d)", *c.Diff.HotspotComplexity)
	}
	if len(c.Diff.FailOn) > 0 {
		if _, err := NormalizeDiffGates([]string(c.Diff.FailOn)); err != nil {
			return fmt.Errorf("diff.fail_on: %w", err)
		}
	}
	for i, glob := range c.Ignore {
		if glob == "" {
			return fmt.Errorf("ignore[%d] must not be empty", i)
		}
		if _, err := compileGlob(glob); err != nil {
			return fmt.Errorf("ignore[%d] has invalid glob %q: %w", i, glob, err)
		}
	}
	if isAbsoluteOrVolumePath(c.Baseline) {
		return fmt.Errorf("baseline %q must be relative to the repository (absolute and volume-qualified paths are not allowed)", c.Baseline)
	}
	return nil
}

func validateRule(kind string, index int, rule Rule, layers map[string][]string, names map[string]bool) error {
	if rule.Name == "" {
		return fmt.Errorf("%s[%d] has no name", kind, index)
	}
	if names[rule.Name] {
		return fmt.Errorf("duplicate rule name %q", rule.Name)
	}
	names[rule.Name] = true
	if rule.From == "" || rule.To == "" {
		return fmt.Errorf("%s %q must set both from and to", kind, rule.Name)
	}
	if rule.From != "*" {
		if _, ok := layers[rule.From]; !ok {
			return fmt.Errorf("%s %q references unknown from layer %q", kind, rule.Name, rule.From)
		}
	}
	if rule.To != "*" {
		if _, ok := layers[rule.To]; !ok {
			return fmt.Errorf("%s %q references unknown to layer %q", kind, rule.Name, rule.To)
		}
	}
	return nil
}

// compileGlob converts a layer glob to an anchored regular expression. A
// single * stays within one path segment, ** crosses segments, **/ matches
// zero or more leading segments, and a trailing /** also matches its base.
func compileGlob(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	runes := []rune(glob)
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '*':
			if i+1 < len(runes) && runes[i+1] == '*' {
				for i+1 < len(runes) && runes[i+1] == '*' {
					i++
				}
				if i+1 < len(runes) && runes[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := i + 1
			if end < len(runes) && (runes[end] == '!' || runes[end] == '^') {
				end++
			}
			if end < len(runes) && runes[end] == ']' {
				end++
			}
			for end < len(runes) && runes[end] != ']' {
				end++
			}
			if end >= len(runes) {
				return nil, errors.New("unterminated character class")
			}
			class := string(runes[i+1 : end])
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i = end
		case '\\':
			if i+1 < len(runes) {
				i++
				b.WriteString(regexp.QuoteMeta(string(runes[i])))
			} else {
				b.WriteString(`\\`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(runes[i])))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// GlobMatcher is a validated set of path/package globs (for example diff
// ignore entries). Matching uses the same syntax as layer globs: * stays within
// one path segment, ** crosses segments, and dir/** also matches dir.
type GlobMatcher struct {
	patterns []layerGlob
}

// NewGlobMatcher normalizes, validates, and compiles globs. Empty globs are
// rejected so typos do not silently match nothing.
func NewGlobMatcher(globs []string) (*GlobMatcher, error) {
	matcher := &GlobMatcher{patterns: make([]layerGlob, 0, len(globs))}
	for i, raw := range globs {
		glob := normalizeGlob(raw)
		if glob == "" {
			return nil, fmt.Errorf("ignore[%d] must not be empty", i)
		}
		pattern, err := compileGlob(glob)
		if err != nil {
			return nil, fmt.Errorf("ignore[%d] has invalid glob %q: %w", i, glob, err)
		}
		matcher.patterns = append(matcher.patterns, layerGlob{text: glob, pattern: pattern})
	}
	return matcher, nil
}

// Match reports whether any value matches any configured glob.
func (m *GlobMatcher) Match(values ...string) bool {
	if m == nil || len(m.patterns) == 0 {
		return false
	}
	for _, value := range values {
		if value == "" {
			continue
		}
		normalized := normalizeGlob(value)
		for _, glob := range m.patterns {
			if globMatches(glob.pattern, glob.text, normalized) {
				return true
			}
		}
	}
	return false
}

// Len reports the number of configured globs.
func (m *GlobMatcher) Len() int {
	if m == nil {
		return 0
	}
	return len(m.patterns)
}

// globMatches reports whether pattern matches value, including the implicit
// base package for a trailing /**.
func globMatches(pattern *regexp.Regexp, patternText, value string) bool {
	value = strings.TrimPrefix(filepath.ToSlash(value), "./")
	if pattern.MatchString(value) {
		return true
	}
	if strings.HasSuffix(patternText, "/**") {
		base := strings.TrimSuffix(patternText, "/**")
		if value == base {
			return true
		}
	}
	return false
}

func sortedLayerNames(layers map[string][]string) []string {
	out := make([]string, 0, len(layers))
	for name := range layers {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
