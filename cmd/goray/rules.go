package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

type rulesOptions struct {
	path       string
	configPath string
	format     string
	tags       string
	goos       string
	goarch     string
	timeout    time.Duration
	workspace  bool
	partial    bool
}

func newRulesFlagSet(opts *rulesOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("rules", flag.ContinueOnError)
	quietFlagSet(fs)
	fs.StringVar(&opts.configPath, "config", "", "architecture rules config file (default: .goray.yml)")
	fs.StringVar(&opts.format, "format", "md", "output format: md or json")
	bindIndexFlags(fs, indexFlagValues{
		tags:      &opts.tags,
		goos:      &opts.goos,
		goarch:    &opts.goarch,
		workspace: &opts.workspace,
		timeout:   &opts.timeout,
		partial:   &opts.partial,
	}, indexFlagConfig{})
	return fs
}

func parseRulesArgs(args []string) (rulesOptions, error) {
	opts := rulesOptions{path: ".", format: "md"}
	fs := newRulesFlagSet(&opts)
	positionals, err := parseFlagSet(fs, args)
	if err != nil {
		return rulesOptions{}, err
	}
	switch opts.format {
	case "md", "json":
	default:
		return rulesOptions{}, usagef("unknown rules format %q (use md or json)", opts.format)
	}
	if opts.timeout < 0 {
		return rulesOptions{}, usagef("--timeout must be non-negative")
	}
	opts.path, err = singlePath(positionals, "rules")
	if err != nil {
		return rulesOptions{}, err
	}
	return opts, nil
}

func runRules(args []string, stdout, stderr io.Writer) error {
	opts, err := parseRulesArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		printRulesHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
	if err != nil {
		return err
	}
	cfg, configPath, configured, err := layering.Load(root, opts.configPath)
	if err != nil {
		return usagef("%s", err)
	}
	analyzer, err := layering.New(cfg, configPath, configured)
	if err != nil {
		return usagef("%s", err)
	}
	ctx, cancel := commandContext(context.Background(), opts.timeout)
	defer cancel()
	idx, err := index.BuildWithOptionsContext(ctx, root, index.BuildOptions{
		Tags: buildTags(opts.tags), Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch, Partial: opts.partial,
	})
	if err != nil {
		return err
	}
	report, err := analyzer.Evaluate(idx, true)
	if err != nil {
		return usagef("%s", err)
	}
	if stderr != nil && report.Configured {
		_, _ = fmt.Fprintf(stderr, "goray rules: %d violation(s) from %s\n", report.Total, configPath)
	}
	if opts.format == "json" {
		var buf bytes.Buffer
		encoder := json.NewEncoder(&buf)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return err
		}
		_, err = stdout.Write(buf.Bytes())
		return err
	}
	_, err = io.WriteString(stdout, layering.MarkdownDocument(report))
	return err
}
