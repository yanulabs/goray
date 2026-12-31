package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/diff"
)

const defaultImpactTimeout = 2 * time.Minute

type impactOptions struct {
	baseRef     string
	path        string
	format      string
	files       []string
	filesRaw    string
	depth       int
	limit       int
	offset      int
	callerLimit int
	tags        string
	goos        string
	goarch      string
	out         string
	timeout     time.Duration
	workspace   bool
	partial     bool
}

func newImpactFlagSet(opts *impactOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("impact", flag.ContinueOnError)
	quietFlagSet(fs)
	fs.StringVar(&opts.format, "format", "md", "output format: md or json")
	fs.StringVar(&opts.filesRaw, "files", "", "comma-separated repository- or module-relative changed paths")
	fs.IntVar(&opts.depth, "depth", diff.DefaultChangeDepth, "max transitive caller depth")
	fs.IntVar(&opts.limit, "limit", diff.DefaultChangeLimit, "max changed symbols to return")
	fs.IntVar(&opts.offset, "offset", 0, "changed-symbol offset")
	fs.IntVar(&opts.callerLimit, "caller-limit", diff.DefaultChangeCallerLimit, "max transitive callers per symbol")
	bindOutputFlag(fs, &opts.out, "output file (atomic replace)")
	bindIndexFlags(fs, indexFlagValues{
		tags:      &opts.tags,
		goos:      &opts.goos,
		goarch:    &opts.goarch,
		workspace: &opts.workspace,
		timeout:   &opts.timeout,
		partial:   &opts.partial,
	}, indexFlagConfig{timeoutDefault: defaultImpactTimeout})
	return fs
}

func parseImpactArgs(args []string) (impactOptions, error) {
	opts := impactOptions{
		baseRef: diff.DefaultBaseRef, path: ".", format: "md",
		depth: diff.DefaultChangeDepth, limit: diff.DefaultChangeLimit,
		callerLimit: diff.DefaultChangeCallerLimit,
	}
	fs := newImpactFlagSet(&opts)
	positionals, err := parseFlagSet(fs, args)
	if err != nil {
		return impactOptions{}, err
	}
	switch opts.format {
	case "md", "json":
	default:
		return impactOptions{}, usagef("unknown impact format %q (use md or json)", opts.format)
	}
	if opts.depth < 0 || opts.limit < 0 || opts.offset < 0 || opts.callerLimit < 0 {
		return impactOptions{}, usagef("impact depth, limit, offset, and caller-limit must be non-negative")
	}
	if opts.timeout < 0 {
		return impactOptions{}, usagef("--timeout must be non-negative")
	}
	opts.files = splitImpactFiles(opts.filesRaw)
	if len(positionals) > 2 {
		return impactOptions{}, usagef("impact accepts at most a base ref and a path")
	}
	switch len(positionals) {
	case 2:
		if positionals[0] != "" {
			opts.baseRef = positionals[0]
		}
		if positionals[1] != "" {
			opts.path = positionals[1]
		}
	case 1:
		if positionals[0] != "" {
			if isDiffPathArg(positionals[0]) {
				opts.path = positionals[0]
			} else {
				opts.baseRef = positionals[0]
			}
		}
	}
	return opts, nil
}

func splitImpactFiles(value string) []string {
	var out []string
	for _, file := range strings.Split(value, ",") {
		file = strings.TrimSpace(file)
		if file != "" {
			out = append(out, file)
		}
	}
	return out
}

func runImpact(args []string, stdout, stderr io.Writer) error {
	opts, err := parseImpactArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		printImpactHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := commandContext(context.Background(), opts.timeout)
	defer cancel()
	report, err := diff.BuildChangeImpactContext(ctx, diff.Options{
		BaseRef:   opts.baseRef,
		Path:      opts.path,
		Tags:      buildTags(opts.tags),
		GOOS:      opts.goos,
		GOARCH:    opts.goarch,
		Workspace: opts.workspace,
		Partial:   opts.partial,
	}, diff.ChangeImpactOptions{
		Files:       opts.files,
		Depth:       opts.depth,
		CallerLimit: opts.callerLimit,
		Limit:       opts.limit,
		Offset:      opts.offset,
	})
	if err != nil {
		var usage *diff.UsageError
		if errors.As(err, &usage) {
			return usagef("%s", usage.Message)
		}
		return err
	}
	if stderr != nil {
		_, _ = fmt.Fprintf(stderr, "goray impact: base %s -> working tree (%d changed symbols, %d tests)\n",
			opts.baseRef, report.Summary.ChangedSymbols, report.Summary.Tests)
	}
	return writeImpactOutput(stdout, report, opts)
}

func writeImpactOutput(stdout io.Writer, report diff.ChangeImpactReport, opts impactOptions) error {
	var buf bytes.Buffer
	if opts.format == "json" {
		encoder := json.NewEncoder(&buf)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return err
		}
	} else if err := printImpactMarkdown(&buf, report); err != nil {
		return err
	}
	if opts.out != "" {
		return writeAtomic(opts.out, buf.Bytes(), ".goray-impact-*.tmp")
	}
	_, err := stdout.Write(buf.Bytes())
	return err
}
