package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

var rulesValueFlags = map[string]bool{"config": true, "format": true, "tags": true, "timeout": true, "goos": true, "goarch": true}

type rulesOptions struct {
	path       string
	configPath string
	format     string
	tags       string
	goos       string
	goarch     string
	timeout    time.Duration
	workspace  bool
}

func parseRulesArgs(args []string) (rulesOptions, error) {
	fs := flag.NewFlagSet("rules", flag.ContinueOnError)
	quietFlagSet(fs)
	opts := rulesOptions{path: ".", format: "md"}
	fs.StringVar(&opts.configPath, "config", "", "architecture rules config file (default: .goray.yml)")
	fs.StringVar(&opts.format, "format", "md", "output format: md or json")
	fs.StringVar(&opts.tags, "tags", "", "Go build tags (comma- or space-separated)")
	fs.StringVar(&opts.goos, "goos", os.Getenv("GORAY_GOOS"), "target GOOS for indexing (default: host; env GORAY_GOOS)")
	fs.StringVar(&opts.goarch, "goarch", os.Getenv("GORAY_GOARCH"), "target GOARCH for indexing (default: host; env GORAY_GOARCH)")
	fs.DurationVar(&opts.timeout, "timeout", 0, "indexing timeout (0 disables)")
	fs.BoolVar(&opts.workspace, "workspace", false, "index all modules in the active go.work")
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
	if wantsHelp(args, rulesValueFlags) {
		printRulesHelp(stdout)
		return nil
	}
	opts, err := parseRulesArgs(args)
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
		Tags: buildTags(opts.tags), Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch,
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
