package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/diff"
)

var diffValueFlags = map[string]bool{
	"format": true, "fail-on": true, "tags": true, "head": true,
	"o": true, "out": true, "timeout": true, "config": true,
	"goos": true, "goarch": true, "hotspot-complexity": true,
	"ignore": true, "baseline": true,
}

const defaultDiffTimeout = 2 * time.Minute

type diffOptions struct {
	baseRef           string
	headRef           string
	path              string
	format            string
	failOn            []string
	failOnSet         bool
	hotspotComplexity int
	ignore            []string
	ignoreSet         bool
	baselinePath      string
	baselineSet       bool
	writeBaseline     bool
	tags              string
	goos              string
	goarch            string
	out               string
	timeout           time.Duration
	workspace         bool
	partial           bool
	configPath        string
}

func parseDiffArgs(args []string) (diffOptions, error) {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	quietFlagSet(fs)
	opts := diffOptions{baseRef: diff.DefaultBaseRef, path: ".", format: "md", timeout: defaultDiffTimeout}
	fs.StringVar(&opts.format, "format", "md", "output format: md, json, or sarif")
	var failOn string
	fs.StringVar(&failOn, "fail-on", "", "comma-separated gates: cycles, dead_code, dead_code_unreachable, breaking_api, undocumented_api, untested_hotspots, layering")
	fs.StringVar(&opts.configPath, "config", "", "config file (default: .goray.yml or .goray.json)")
	fs.IntVar(&opts.hotspotComplexity, "hotspot-complexity", 0, "untested hotspot cyclomatic complexity threshold (overrides diff.hotspot_complexity)")
	var ignore string
	fs.StringVar(&ignore, "ignore", "", "comma-separated path/package globs excluded from findings (overrides config ignore)")
	fs.StringVar(&opts.baselinePath, "baseline", "", "baseline file of accepted findings (overrides config baseline; relative to indexed root)")
	fs.BoolVar(&opts.writeBaseline, "write-baseline", false, "snapshot current findings to the baseline file and exit 0")
	fs.StringVar(&opts.tags, "tags", "", "Go build tags (comma- or space-separated)")
	fs.StringVar(&opts.goos, "goos", os.Getenv("GORAY_GOOS"), "target GOOS for indexing both sides (default: host; env GORAY_GOOS)")
	fs.StringVar(&opts.goarch, "goarch", os.Getenv("GORAY_GOARCH"), "target GOARCH for indexing both sides (default: host; env GORAY_GOARCH)")
	fs.StringVar(&opts.headRef, "head", "", "git revision for the head side (two-commit diff)")
	fs.StringVar(&opts.out, "o", "", "output file (atomic replace)")
	fs.StringVar(&opts.out, "out", "", "output file (atomic replace)")
	fs.DurationVar(&opts.timeout, "timeout", defaultDiffTimeout, "indexing timeout (0 disables)")
	fs.BoolVar(&opts.workspace, "workspace", false, "index all modules in the active go.work")
	fs.BoolVar(&opts.partial, "partial", false, "index packages that load instead of failing on broken packages")
	positionals, err := parseFlagSet(fs, args)
	if err != nil {
		return diffOptions{}, err
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	opts.failOnSet = visited["fail-on"]
	opts.ignoreSet = visited["ignore"]
	opts.baselineSet = visited["baseline"]
	if visited["hotspot-complexity"] && opts.hotspotComplexity < 1 {
		return diffOptions{}, usagef("--hotspot-complexity must be >= 1")
	}
	opts.ignore = splitCommaList(ignore)
	switch opts.format {
	case "md", "json", "sarif":
	default:
		return diffOptions{}, usagef("unknown diff format %q (use md, json, or sarif)", opts.format)
	}
	if opts.timeout < 0 {
		return diffOptions{}, usagef("--timeout must be non-negative")
	}
	if len(positionals) > 2 {
		return diffOptions{}, usagef("diff accepts at most a base ref and a path")
	}
	applyBase := func(value string) error {
		base, head, err := parseDiffRange(value)
		if err != nil {
			return err
		}
		if base != "" {
			opts.baseRef = base
		}
		// An explicit --head always wins over a base..head positional.
		if opts.headRef == "" && head != "" {
			opts.headRef = head
		}
		return nil
	}
	switch len(positionals) {
	case 2:
		if positionals[0] != "" {
			if err := applyBase(positionals[0]); err != nil {
				return diffOptions{}, err
			}
		}
		if positionals[1] != "" {
			opts.path = positionals[1]
		}
	case 1:
		if positionals[0] != "" {
			// A single path-like positional is a path, not a base ref:
			// `goray diff ./subpkg` must compare HEAD with that subtree.
			if isDiffPathArg(positionals[0]) {
				opts.path = positionals[0]
			} else if err := applyBase(positionals[0]); err != nil {
				return diffOptions{}, err
			}
		}
	}
	if opts.writeBaseline && opts.headRef != "" {
		return diffOptions{}, usagef("--write-baseline requires a working-tree diff; omit --head and base..head")
	}
	for _, gate := range strings.Split(failOn, ",") {
		gate = strings.TrimSpace(gate)
		if gate == "" {
			continue
		}
		if !diff.ValidGate(gate) {
			return diffOptions{}, usagef("unknown --fail-on gate %q", gate)
		}
		opts.failOn = append(opts.failOn, gate)
	}
	return opts, nil
}

func splitCommaList(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// parseDiffRange splits base..head syntax. A value without ".." is a plain
// base ref; empty sides default to HEAD, matching git's range convention.
func parseDiffRange(value string) (base, head string, err error) {
	if strings.Contains(value, "...") {
		return "", "", usagef("invalid diff range %q (use base..head)", value)
	}
	if !strings.Contains(value, "..") {
		return value, "", nil
	}
	parts := strings.SplitN(value, "..", 2)
	base, head = parts[0], parts[1]
	if base == "" {
		base = diff.DefaultBaseRef
	}
	if head == "" {
		head = diff.DefaultBaseRef
	}
	return base, head, nil
}

// isDiffPathArg reports whether a single positional argument denotes a path
// rather than a git revision. Explicit relative and absolute paths always do;
// a bare existing directory is also treated as a path.
func isDiffPathArg(arg string) bool {
	if arg == "." || arg == ".." || strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../") || filepath.IsAbs(arg) {
		return true
	}
	info, err := os.Stat(arg)
	return err == nil && info.IsDir()
}

func runDiff(args []string, stdout, stderr io.Writer) error {
	opts, err := parseDiffArgs(args)
	if err != nil {
		return err
	}
	report, err := buildDiff(opts, stderr)
	if err != nil {
		return err
	}
	if opts.writeBaseline && stderr != nil && report.BaselinePath != "" {
		_, _ = fmt.Fprintf(stderr, "goray diff: wrote baseline %s\n", report.BaselinePath)
	}
	if err := writeDiffOutput(stdout, report, opts); err != nil {
		return err
	}
	if len(report.Failed) > 0 {
		return fmt.Errorf("diff gates failed: %s", strings.Join(report.Failed, ", "))
	}
	return nil
}

// writeDiffOutput renders the report to stdout or atomically replaces --out.
func writeDiffOutput(stdout io.Writer, report diff.Report, opts diffOptions) error {
	var data []byte
	switch opts.format {
	case "sarif":
		var err error
		data, err = diff.MarshalSARIF(report)
		if err != nil {
			return err
		}
	case "json":
		var buf bytes.Buffer
		encoder := json.NewEncoder(&buf)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return err
		}
		data = buf.Bytes()
	default:
		var buf strings.Builder
		if err := printDiffMarkdown(&buf, report); err != nil {
			return err
		}
		data = []byte(buf.String())
	}
	if opts.out != "" {
		return writeAtomic(opts.out, data, ".goray-diff-*.tmp")
	}
	_, err := stdout.Write(data)
	return err
}

func buildDiff(opts diffOptions, stderr io.Writer) (diff.Report, error) {
	ctx, cancel := commandContext(context.Background(), opts.timeout)
	defer cancel()
	return buildDiffContext(ctx, opts, stderr)
}

// buildDiffContext compares the working tree with a git revision, or two git
// revisions when headRef is set. The caller owns ctx so long indexing runs can
// be canceled.
func buildDiffContext(ctx context.Context, opts diffOptions, stderr io.Writer) (diff.Report, error) {
	report, err := diff.BuildContext(ctx, diff.Options{
		BaseRef:           opts.baseRef,
		HeadRef:           opts.headRef,
		Path:              opts.path,
		Tags:              buildTags(opts.tags),
		GOOS:              opts.goos,
		GOARCH:            opts.goarch,
		Workspace:         opts.workspace,
		FailOn:            opts.failOn,
		FailOnSet:         opts.failOnSet,
		HotspotComplexity: opts.hotspotComplexity,
		Ignore:            opts.ignore,
		IgnoreSet:         opts.ignoreSet,
		BaselinePath:      opts.baselinePath,
		BaselinePathSet:   opts.baselineSet,
		WriteBaseline:     opts.writeBaseline,
		Partial:           opts.partial,
		ConfigPath:        opts.configPath,
	})
	if err != nil {
		var usage *diff.UsageError
		if errors.As(err, &usage) {
			return diff.Report{}, usagef("%s", usage.Message)
		}
		return diff.Report{}, err
	}
	if stderr != nil {
		_, _ = fmt.Fprintf(stderr, "goray diff: base %s (%d symbols) -> %s (%d symbols)\n",
			report.BaseRef, report.Summary.SymbolsBase, report.HeadRef, report.Summary.Symbols)
	}
	return report, nil
}
