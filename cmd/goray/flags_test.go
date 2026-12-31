package main

import (
	"bytes"
	"errors"
	"flag"
	"strings"
	"testing"
)

func TestHelpFlagReturnsErrHelp(t *testing.T) {
	cases := [][]string{
		{"-h"},
		{"--help"},
		{"--tags", "x", "--help"},
		{"--tags=x", "-h"},
		{".", "--help"},
	}
	for _, args := range cases {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		quietFlagSet(fs)
		var tags string
		fs.StringVar(&tags, "tags", "", "Go build tags")
		if _, err := parseFlagSet(fs, args); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("parseFlagSet(%v) = %v, want flag.ErrHelp", args, err)
		}
	}
}

func TestHelpFlagNotTriggeredAfterDoubleDashOrAsValue(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	quietFlagSet(fs)
	var tags string
	fs.StringVar(&tags, "tags", "", "Go build tags")
	positionals, err := parseFlagSet(fs, []string{"--", "--help"})
	if err != nil || len(positionals) != 1 || positionals[0] != "--help" {
		t.Fatalf("-- --help = %v (%v), want positional --help", positionals, err)
	}

	fs = flag.NewFlagSet("test", flag.ContinueOnError)
	quietFlagSet(fs)
	fs.StringVar(&tags, "tags", "", "Go build tags")
	positionals, err = parseFlagSet(fs, []string{"--tags", "--help", "."})
	if err != nil || tags != "--help" || len(positionals) != 1 || positionals[0] != "." {
		t.Fatalf("--tags --help = tags %q positionals %v (%v)", tags, positionals, err)
	}

	opts, err := parseExportArgs([]string{"dot", "-o", "-h"})
	if err != nil || opts.out != "-h" {
		t.Fatalf("export -o -h = %+v (%v), want out -h", opts, err)
	}
	opts, err = parseExportArgs([]string{"html", "--", "--help"})
	if err != nil || opts.path != "--help" {
		t.Fatalf("export html -- --help = %+v (%v), want path --help", opts, err)
	}
	dbOpts, err := parseDBArgs([]string{"path", "--db", "--help"})
	if err != nil || dbOpts.dbPath != "--help" {
		t.Fatalf("db path --db --help = %+v (%v), want db --help", dbOpts, err)
	}
}

func TestHelpFlagWorksBeforeAfterFlagsAndPositionals(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"serve before", []string{"serve", "--help"}},
		{"serve after positional", []string{"serve", ".", "--help"}},
		{"serve after bool flag", []string{"serve", "--retain-packages", "--help"}},
		{"export before format", []string{"export", "--help"}},
		{"export after format", []string{"export", "html", "--help"}},
		{"export after positional", []string{"export", "html", ".", "--help"}},
		{"db before subcommand", []string{"db", "--help"}},
		{"db after positional", []string{"db", "info", ".", "--help"}},
		{"index after positional", []string{"index", ".", "--help"}},
		{"diff after positional", []string{"diff", "HEAD", ".", "--help"}},
		{"rules after positional", []string{"rules", ".", "--help"}},
		{"impact after positional", []string{"impact", "HEAD", ".", "--help"}},
		{"version after flag", []string{"version", "--short", "--help"}},
		{"completion after shell", []string{"completion", "bash", "--help"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(tc.args, &stdout, &stderr, nil)
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("runCLI(%v) code=%d stderr=%q", tc.args, code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("runCLI(%v) did not print help:\n%s", tc.args, stdout.String())
			}
		})
	}
}
