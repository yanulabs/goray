package main

import (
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

var impactValueFlags = map[string]bool{
	"format": true, "files": true, "depth": true, "limit": true,
	"offset": true, "caller-limit": true, "tags": true,
}

type impactOptions struct {
	baseRef     string
	path        string
	format      string
	files       []string
	depth       int
	limit       int
	offset      int
	callerLimit int
	tags        string
	workspace   bool
	partial     bool
}

func parseImpactArgs(args []string) (impactOptions, error) {
	fs := flag.NewFlagSet("impact", flag.ContinueOnError)
	quietFlagSet(fs)
	opts := impactOptions{
		baseRef: diff.DefaultBaseRef, path: ".", format: "md",
		depth: diff.DefaultChangeDepth, limit: diff.DefaultChangeLimit,
		callerLimit: diff.DefaultChangeCallerLimit,
	}
	fs.StringVar(&opts.format, "format", "md", "output format: md or json")
	var files string
	fs.StringVar(&files, "files", "", "comma-separated repository- or module-relative changed paths")
	fs.IntVar(&opts.depth, "depth", diff.DefaultChangeDepth, "max transitive caller depth")
	fs.IntVar(&opts.limit, "limit", diff.DefaultChangeLimit, "max changed symbols to return")
	fs.IntVar(&opts.offset, "offset", 0, "changed-symbol offset")
	fs.IntVar(&opts.callerLimit, "caller-limit", diff.DefaultChangeCallerLimit, "max transitive callers per symbol")
	fs.StringVar(&opts.tags, "tags", "", "Go build tags (comma- or space-separated)")
	fs.BoolVar(&opts.workspace, "workspace", false, "index all modules in the active go.work")
	fs.BoolVar(&opts.partial, "partial", false, "index packages that load instead of failing on broken packages")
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
	opts.files = splitImpactFiles(files)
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
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	report, err := diff.BuildChangeImpactContext(ctx, diff.Options{
		BaseRef:   opts.baseRef,
		Path:      opts.path,
		Tags:      buildTags(opts.tags),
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
	if opts.format == "json" {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	return printImpactMarkdown(stdout, report)
}
