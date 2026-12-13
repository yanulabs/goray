package layering

import (
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/yanulabs/goray/internal/index"
)

// Violation is one forbidden import site with its exact location.
type Violation struct {
	Rule      string `json:"rule"`
	FromLayer string `json:"from_layer,omitempty"`
	ToLayer   string `json:"to_layer,omitempty"`
	From      string `json:"from"`
	To        string `json:"to"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Test      bool   `json:"test,omitempty"`
	Message   string `json:"message"`
}

// Key returns the stable identity used to compare base and head violations.
// The line is deliberately excluded so moving an existing import within the
// same file does not count as a new violation; the exact line is still reported
// for every violation.
func (v Violation) Key() string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%t", v.Rule, v.From, v.To, v.File, v.Test)
}

// Report is the current rules evaluation, optionally augmented with the
// base/head delta by Compare.
type Report struct {
	Configured bool        `json:"configured"`
	ConfigPath string      `json:"config_path,omitempty"`
	Rules      Rules       `json:"rules"`
	Violations []Violation `json:"violations"`
	New        []Violation `json:"new,omitempty"`
	Resolved   []Violation `json:"resolved,omitempty"`
	Total      int         `json:"total"`
	Truncated  bool        `json:"truncated,omitempty"`
}

// Analyzer is a validated, compiled rules config ready to evaluate indexes.
type Analyzer struct {
	config     Config
	configPath string
	configured bool
	patterns   map[string][]layerGlob
}

type layerGlob struct {
	text    string
	pattern *regexp.Regexp
}

// New normalizes and validates cfg, then compiles every layer glob. An
// unconfigured analyzer evaluates to an empty report.
func New(cfg Config, configPath string, configured bool) (*Analyzer, error) {
	cfg = cfg.normalize()
	if !configured {
		cfg = Config{Rules: emptyRules()}
	} else if err := cfg.validate(); err != nil {
		return nil, &ConfigError{Path: configPath, Err: err}
	}
	analyzer := &Analyzer{
		config: cfg, configPath: configPath, configured: configured,
		patterns: make(map[string][]layerGlob, len(cfg.Rules.Layers)),
	}
	for name, globs := range cfg.Rules.Layers {
		compiled := make([]layerGlob, 0, len(globs))
		for _, glob := range globs {
			pattern, err := compileGlob(glob)
			if err != nil {
				return nil, &ConfigError{Path: configPath, Err: fmt.Errorf("layer %q has invalid glob %q: %w", name, glob, err)}
			}
			compiled = append(compiled, layerGlob{text: glob, pattern: pattern})
		}
		analyzer.patterns[name] = compiled
	}
	return analyzer, nil
}

// Evaluate computes current violations. When validateLayers is true every layer
// glob must match at least one indexed package.
func (a *Analyzer) Evaluate(idx *index.Index, validateLayers bool) (Report, error) {
	report := a.emptyReport()
	if !a.configured {
		return report, nil
	}
	if idx == nil {
		return Report{}, errors.New("index is required to evaluate architecture rules")
	}
	matches, err := a.buildLayerMatches(idx, validateLayers)
	if err != nil {
		return Report{}, err
	}

	sites := append([]index.ImportSite(nil), idx.ImportSites...)
	sort.Slice(sites, func(i, j int) bool {
		if sites[i].File != sites[j].File {
			return sites[i].File < sites[j].File
		}
		if sites[i].Line != sites[j].Line {
			return sites[i].Line < sites[j].Line
		}
		if sites[i].FromPkg != sites[j].FromPkg {
			return sites[i].FromPkg < sites[j].FromPkg
		}
		if sites[i].ToPkg != sites[j].ToPkg {
			return sites[i].ToPkg < sites[j].ToPkg
		}
		return !sites[i].Test && sites[j].Test
	})

	seen := map[string]bool{}
	add := func(violation Violation) {
		key := violation.Key()
		if seen[key] {
			return
		}
		seen[key] = true
		report.Total++
		if len(report.Violations) < MaxViolations {
			report.Violations = append(report.Violations, violation)
		}
	}

	for _, site := range sites {
		fromPkg := idx.Packages[site.FromPkg]
		toPkg := idx.Packages[site.ToPkg]
		if fromPkg == nil || toPkg == nil {
			continue
		}
		allowed := a.allowed(site, matches)
		for _, rule := range a.config.Rules.Deny {
			if allowed || !rule.IncludesTest(site.Test) {
				continue
			}
			if !layerContains(matches, rule.From, site.FromPkg) || !layerContains(matches, rule.To, site.ToPkg) {
				continue
			}
			add(Violation{
				Rule: rule.Name, FromLayer: rule.From, ToLayer: rule.To,
				From: site.FromPkg, To: site.ToPkg, File: site.File, Line: site.Line, Test: site.Test,
				Message: ruleMessage(rule),
			})
		}
		if !allowed && a.config.Rules.NoTestOnlyImports && !site.Test && toPkg.TestOnly {
			add(Violation{
				Rule: "no-test-only-imports", From: site.FromPkg, To: site.ToPkg,
				File: site.File, Line: site.Line,
				Message: fmt.Sprintf("production package %s imports test-only package %s", site.FromPkg, site.ToPkg),
			})
		}
	}
	sortViolations(report.Violations)
	report.Truncated = report.Total > len(report.Violations)
	return report, nil
}

func (a *Analyzer) emptyReport() Report {
	rules := a.config.Rules
	if rules.Layers == nil {
		rules.Layers = map[string][]string{}
	}
	if rules.Deny == nil {
		rules.Deny = []Rule{}
	}
	if rules.Allow == nil {
		rules.Allow = []Rule{}
	}
	return Report{
		Configured: a.configured, ConfigPath: a.configPath, Rules: rules,
		Violations: []Violation{},
	}
}

func (a *Analyzer) allowed(site index.ImportSite, matches map[string]map[string]bool) bool {
	for _, rule := range a.config.Rules.Allow {
		if !rule.IncludesTest(site.Test) {
			continue
		}
		if layerContains(matches, rule.From, site.FromPkg) && layerContains(matches, rule.To, site.ToPkg) {
			return true
		}
	}
	return false
}

func (a *Analyzer) buildLayerMatches(idx *index.Index, validate bool) (map[string]map[string]bool, error) {
	packages := make([]string, 0, len(idx.Packages))
	for pkg := range idx.Packages {
		packages = append(packages, pkg)
	}
	sort.Strings(packages)

	matches := make(map[string]map[string]bool, len(a.patterns))
	for _, name := range sortedLayerNames(a.config.Rules.Layers) {
		layer := make(map[string]bool, len(idx.Packages))
		for _, glob := range a.patterns[name] {
			matched := false
			for _, pkg := range packages {
				if packageMatches(idx.Packages[pkg], glob) {
					layer[pkg] = true
					matched = true
				}
			}
			if validate && !matched {
				return nil, &ConfigError{
					Path: a.configPath,
					Err:  fmt.Errorf("layer %q glob %q matches no packages", name, glob.text),
				}
			}
		}
		matches[name] = layer
	}
	return matches, nil
}

func packageMatches(pkg *index.PkgInfo, glob layerGlob) bool {
	if pkg == nil {
		return false
	}
	values := []string{pkg.PkgPath, pkg.RelPath}
	if pkg.ModuleArea != "" {
		values = append(values, pkg.ModuleArea, "mod:"+pkg.ModuleArea)
	}
	for _, value := range values {
		if value != "" && globMatches(glob.pattern, glob.text, value) {
			return true
		}
	}
	return false
}

func layerContains(matches map[string]map[string]bool, layer, pkg string) bool {
	if layer == "*" {
		return true
	}
	return matches[layer][pkg]
}

func ruleMessage(rule Rule) string {
	if rule.Message != "" {
		return rule.Message
	}
	return fmt.Sprintf("dependency from layer %s to layer %s is forbidden", rule.From, rule.To)
}

func sortViolations(violations []Violation) {
	sort.Slice(violations, func(i, j int) bool {
		left, right := violations[i], violations[j]
		if left.Rule != right.Rule {
			return left.Rule < right.Rule
		}
		if left.From != right.From {
			return left.From < right.From
		}
		if left.To != right.To {
			return left.To < right.To
		}
		if left.File != right.File {
			return left.File < right.File
		}
		if left.Line != right.Line {
			return left.Line < right.Line
		}
		return !left.Test && right.Test
	})
}

// Compare marks head violations absent from base as new and base violations
// absent from head as resolved. The head report supplies the current rules and
// violation list.
func Compare(base, head Report) Report {
	out := head
	out.New = nil
	out.Resolved = nil
	baseKeys := make(map[string]bool, len(base.Violations))
	for _, violation := range base.Violations {
		baseKeys[violation.Key()] = true
	}
	headKeys := make(map[string]bool, len(head.Violations))
	for _, violation := range head.Violations {
		headKeys[violation.Key()] = true
		if !baseKeys[violation.Key()] {
			out.New = append(out.New, violation)
		}
	}
	for _, violation := range base.Violations {
		if !headKeys[violation.Key()] {
			out.Resolved = append(out.Resolved, violation)
		}
	}
	sortViolations(out.New)
	sortViolations(out.Resolved)
	out.Truncated = base.Truncated || head.Truncated
	return out
}

// RuleSummary returns one deterministic human-readable line per deny and allow
// rule.
func RuleSummary(rules Rules) []string {
	lines := make([]string, 0, len(rules.Deny)+len(rules.Allow)+1)
	for _, rule := range rules.Deny {
		lines = append(lines, ruleSummary("deny", rule))
	}
	for _, rule := range rules.Allow {
		lines = append(lines, ruleSummary("allow", rule))
	}
	if rules.NoTestOnlyImports {
		lines = append(lines, "forbid production imports of test-only packages")
	}
	return lines
}

func ruleSummary(kind string, rule Rule) string {
	tests := "all imports"
	if rule.IncludeTests != nil && !*rule.IncludeTests {
		tests = "production imports"
	}
	line := fmt.Sprintf("%s `%s`: %s -> %s (%s)", kind, rule.Name, rule.From, rule.To, tests)
	if rule.Message != "" {
		line += ": " + rule.Message
	}
	return line
}
