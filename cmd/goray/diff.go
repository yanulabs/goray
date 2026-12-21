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

const defaultDiffTimeout = 2 * time.Minute

type diffOptions struct {
	baseRef      string
	headRef      string
	path         string
	format       string
	failOn       []string
	failOnRaw    string
	tags         string
	goos         string
	goarch       string
	coverProfile string
	out          string
	timeout      time.Duration
	workspace    bool
	partial      bool
	configPath   string
}

func newDiffFlagSet(opts *diffOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	quietFlagSet(fs)
	fs.StringVar(&opts.format, "format", "md", "output format: md, json, or sarif")
	fs.StringVar(&opts.failOnRaw, "fail-on", "", "comma-separated gates: cycles, dead_code, breaking_api, undocumented_api, untested_hotspots, layering")
	fs.StringVar(&opts.configPath, "config", "", "architecture rules config file (default: .goray.yml)")
	bindIndexFlags(fs, indexFlagValues{
		tags:      &opts.tags,
		goos:      &opts.goos,
		goarch:    &opts.goarch,
		workspace: &opts.workspace,
		timeout:   &opts.timeout,
		partial:   &opts.partial,
	}, indexFlagConfig{
		timeoutDefault: defaultDiffTimeout,
		goosUsage:      "target GOOS for indexing both sides (default: host; env GORAY_GOOS)",
		goarchUsage:    "target GOARCH for indexing both sides (default: host; env GORAY_GOARCH)",
	})
	fs.StringVar(&opts.coverProfile, "coverprofile", os.Getenv("GORAY_COVERPROFILE"), "Go cover profile for executed coverage on the head side (env GORAY_COVERPROFILE)")
	fs.StringVar(&opts.headRef, "head", "", "git revision for the head side (two-commit diff)")
	bindOutputFlag(fs, &opts.out, "output file (atomic replace)")
	return fs
}

func parseDiffArgs(args []string) (diffOptions, error) {
	opts := diffOptions{baseRef: diff.DefaultBaseRef, path: ".", format: "md"}
	fs := newDiffFlagSet(&opts)
	positionals, err := parseFlagSet(fs, args)
	if err != nil {
		return diffOptions{}, err
	}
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
	for _, gate := range strings.Split(opts.failOnRaw, ",") {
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
	if errors.Is(err, flag.ErrHelp) {
		printDiffHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	report, err := buildDiff(opts, stderr)
	if err != nil {
		return err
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
		BaseRef:      opts.baseRef,
		HeadRef:      opts.headRef,
		Path:         opts.path,
		Tags:         buildTags(opts.tags),
		GOOS:         opts.goos,
		GOARCH:       opts.goarch,
		Workspace:    opts.workspace,
		FailOn:       opts.failOn,
		Partial:      opts.partial,
		ConfigPath:   opts.configPath,
		CoverProfile: opts.coverProfile,
	})
	if err != nil {
		var usage *diff.UsageError
		if errors.As(err, &usage) {
			return diff.Report{}, usagef("%s", usage.Message)
		}
		return diff.Report{}, err
	}
	if stderr != nil {
		for _, warning := range report.CoverageWarnings {
			_, _ = fmt.Fprintf(stderr, "warning: %s\n", warning)
		}
	}
	if stderr != nil {
		_, _ = fmt.Fprintf(stderr, "goray diff: base %s (%d symbols) -> %s (%d symbols)\n",
			report.BaseRef, report.Summary.SymbolsBase, report.HeadRef, report.Summary.Symbols)
	}
	return report, nil
}
