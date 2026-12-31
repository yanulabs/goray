package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
)

type indexOptions struct {
	path         string
	dbPath       string
	tags         string
	goos         string
	goarch       string
	coverProfile string
	timeout      time.Duration
	workspace    bool
	partial      bool
	json         bool
}

type indexResult struct {
	Root             string                  `json:"root"`
	ModulePath       string                  `json:"module_path"`
	ModulePaths      []string                `json:"module_paths,omitempty"`
	BuildTags        []string                `json:"build_tags,omitempty"`
	GOOS             string                  `json:"goos,omitempty"`
	GOARCH           string                  `json:"goarch,omitempty"`
	Workspace        bool                    `json:"workspace"`
	Partial          bool                    `json:"partial"`
	ExcludedPackages []string                `json:"excluded_packages,omitempty"`
	BuildMode        string                  `json:"build_mode"`
	DBPath           string                  `json:"db_path"`
	SummaryDBPath    string                  `json:"summary_db_path"`
	Packages         int                     `json:"packages"`
	Files            int                     `json:"files"`
	Symbols          int                     `json:"symbols"`
	Edges            int                     `json:"edges"`
	Eligible         int                     `json:"eligible"`
	Synced           int                     `json:"synced"`
	CoveragePercent  float64                 `json:"coverage_percent"`
	Warnings         int                     `json:"warnings"`
	CoverageProfile  string                  `json:"coverage_profile,omitempty"`
	CoverageMode     string                  `json:"coverage_mode,omitempty"`
	CoverageWarnings []string                `json:"coverage_warnings,omitempty"`
	DurationMS       int64                   `json:"duration_ms"`
	CacheError       string                  `json:"cache_error,omitempty"`
	CacheQuarantined []cache.QuarantineEvent `json:"cache_quarantined,omitempty"`
}

func newIndexFlagSet(opts *indexOptions) *flag.FlagSet {
	fs := flag.NewFlagSet("index", flag.ContinueOnError)
	quietFlagSet(fs)
	fs.StringVar(&opts.dbPath, "db", "", "SQLite cache path")
	bindIndexFlags(fs, indexFlagValues{
		tags:      &opts.tags,
		goos:      &opts.goos,
		goarch:    &opts.goarch,
		workspace: &opts.workspace,
		timeout:   &opts.timeout,
		partial:   &opts.partial,
	}, indexFlagConfig{
		partialUsage: "index the packages that load when others fail",
	})
	fs.StringVar(&opts.coverProfile, "coverprofile", os.Getenv("GORAY_COVERPROFILE"), "Go cover profile for executed statement coverage (env GORAY_COVERPROFILE)")
	fs.BoolVar(&opts.json, "json", false, "emit JSON stats")
	return fs
}

func parseIndexArgs(args []string) (indexOptions, error) {
	var opts indexOptions
	fs := newIndexFlagSet(&opts)
	positionals, err := parseFlagSet(fs, args)
	if err != nil {
		return indexOptions{}, err
	}
	if opts.timeout < 0 {
		return indexOptions{}, usagef("--timeout must be non-negative")
	}
	opts.path, err = singlePath(positionals, "index")
	if err != nil {
		return indexOptions{}, err
	}
	return opts, nil
}

func runIndex(args []string, stdout, stderr io.Writer) error {
	opts, err := parseIndexArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		printIndexHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := commandContext(context.Background(), opts.timeout)
	defer cancel()
	return indexOnce(ctx, opts, stdout, stderr)
}

func indexOnce(ctx context.Context, opts indexOptions, stdout, stderr io.Writer) error {
	start := time.Now()
	root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
	if err != nil {
		return err
	}
	tags := buildTags(opts.tags)
	// Build before opening SQLite. Strict production load errors must leave any
	// existing healthy working state untouched; --partial publishes what loaded.
	idx, err := index.BuildWithOptionsContext(ctx, root, index.BuildOptions{
		Tags: tags, Workspace: opts.workspace, Partial: opts.partial,
		GOOS: opts.goos, GOARCH: opts.goarch, CoverProfile: opts.coverProfile,
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, warning := range idx.TestLoadErrors {
		_, _ = fmt.Fprintf(stderr, "warning: %s\n", warning)
	}
	for _, warning := range idx.CoverageWarnings {
		_, _ = fmt.Fprintf(stderr, "warning: %s\n", warning)
	}
	if idx.Partial {
		_, _ = fmt.Fprintf(stderr, "warning: partial index: %d package(s) excluded: %s\n",
			len(idx.ExcludedPackages), strings.Join(idx.ExcludedPackages, ", "))
	}

	dbPath, summaryDBPath, err := cache.ResolvePathsWithOptions(root, opts.dbPath, cache.PathOptions{
		Tags: tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch,
	})
	if err != nil {
		return err
	}
	summaries, cacheErr := cache.OpenSplitForRoot(dbPath, summaryDBPath, root)
	var quarantine []cache.QuarantineEvent
	var coverage cache.Coverage
	var stats cache.Stats
	if cacheErr != nil {
		printCacheFailure(stderr, cacheErr)
		cacheErr = fmt.Errorf("open summary cache: %w", cacheErr)
	} else {
		quarantine = summaries.Quarantined()
		printCacheQuarantine(stderr, summaries)
		switch err := summaries.Sync(ctx, idx); {
		case err != nil:
			cacheErr = fmt.Errorf("sync index: %w", err)
			printCacheFailure(stderr, cacheErr)
		default:
			if coverage, err = summaries.Coverage(ctx, ""); err != nil {
				cacheErr = fmt.Errorf("read coverage: %w", err)
				printCacheFailure(stderr, cacheErr)
			} else if stats, err = summaries.Stats(ctx); err != nil {
				cacheErr = fmt.Errorf("read stats: %w", err)
				printCacheFailure(stderr, cacheErr)
			}
		}
		if closeErr := summaries.Close(); closeErr != nil {
			printCacheFailure(stderr, fmt.Errorf("close summary cache: %w", closeErr))
			if cacheErr == nil {
				cacheErr = fmt.Errorf("close summary cache: %w", closeErr)
			}
		}
	}

	files := 0
	for _, symbol := range idx.Summary.Symbols {
		if symbol.Kind == "file" {
			files++
		}
	}
	result := indexResult{
		Root:             root,
		ModulePath:       idx.ModulePath,
		ModulePaths:      idx.ModulePaths,
		BuildTags:        idx.BuildTags,
		GOOS:             idx.GOOS,
		GOARCH:           idx.GOARCH,
		Workspace:        idx.Workspace,
		Partial:          idx.Partial,
		ExcludedPackages: idx.ExcludedPackages,
		BuildMode:        "full",
		DBPath:           dbPath,
		SummaryDBPath:    summaryDBPath,
		Packages:         len(idx.Packages),
		Files:            files,
		Symbols:          len(idx.Summary.Symbols),
		Edges:            stats.WorkingEdges,
		Eligible:         coverage.Totals.Eligible,
		Synced:           coverage.Totals.Synced,
		CoveragePercent:  coverage.Totals.CoveragePct,
		Warnings:         len(idx.TestLoadErrors) + len(idx.CoverageWarnings),
		CoverageProfile:  opts.coverProfile,
		CoverageWarnings: append([]string(nil), idx.CoverageWarnings...),
		DurationMS:       time.Since(start).Milliseconds(),
		CacheQuarantined: quarantine,
	}
	if idx.HasCoverage() && idx.Coverage != nil {
		result.CoverageMode = idx.Coverage.Mode
	}
	if result.CoverageProfile == "" && idx.HasCoverage() {
		if profiles := idx.Coverage.Profiles; len(profiles) > 0 {
			result.CoverageProfile = profiles[0]
		}
	}
	if cacheErr != nil {
		result.CacheError = cacheErr.Error()
	}

	if opts.json {
		encoder := json.NewEncoder(stdout)
		return encoder.Encode(result)
	}
	return printIndexResult(stdout, result, time.Since(start))
}

func printIndexResult(w io.Writer, result indexResult, elapsed time.Duration) error {
	_, err := fmt.Fprintf(w, `Indexed %s

  Root:      %s
  Database:  %s
  Summaries: %s
  Packages:  %d
  Files:     %d
  Symbols:   %d
  Edges:     %d
  Eligible:  %d
  Coverage:  %.1f%% (%d / %d synced)
`, result.ModulePath, result.Root, result.DBPath, result.SummaryDBPath,
		result.Packages, result.Files, result.Symbols, result.Edges,
		result.Eligible, result.CoveragePercent, result.Synced, result.Eligible)
	if err != nil {
		return err
	}
	if result.Warnings > 0 {
		if _, err := fmt.Fprintf(w, "  Warnings:  %d\n", result.Warnings); err != nil {
			return err
		}
	}
	if result.Partial {
		if _, err := fmt.Fprintf(w, "  Partial:   true (%d packages excluded)\n", len(result.ExcludedPackages)); err != nil {
			return err
		}
	}
	if result.CoverageProfile != "" {
		mode := result.CoverageMode
		if mode == "" {
			mode = "unavailable"
		}
		if _, err := fmt.Fprintf(w, "  Cover:     %s (%s)\n", result.CoverageProfile, mode); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "  Duration:  %s\n", elapsed.Round(time.Millisecond))
	return err
}
