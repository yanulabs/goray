package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
)

var dbSubcommands = []string{"info", "path", "rm", "prune", "gc", "export-summaries", "import-summaries"}

type dbOptions struct {
	command    string
	path       string
	dbPath     string
	out        string
	importFile string
	tags       []string
	goos       string
	goarch     string
	workspace  bool
	summaries  bool
	all        bool
	dryRun     bool
	force      bool
	ttl        string
	capacity   string
}

func newDBFlagSet(command string, opts *dbOptions, tags *string) *flag.FlagSet {
	fs := flag.NewFlagSet("db "+command, flag.ContinueOnError)
	quietFlagSet(fs)
	bindStoreFlags := func() {
		fs.StringVar(&opts.dbPath, "db", "", "SQLite cache path")
		bindIndexFlags(fs, indexFlagValues{
			tags:      tags,
			goos:      &opts.goos,
			goarch:    &opts.goarch,
			workspace: &opts.workspace,
		}, indexFlagConfig{
			goosUsage:      "target GOOS selecting the working database (default: host; env GORAY_GOOS)",
			goarchUsage:    "target GOARCH selecting the working database (default: host; env GORAY_GOARCH)",
			workspaceUsage: "resolve paths in the active go.work",
		})
	}
	switch command {
	case "prune":
		fs.BoolVar(&opts.dryRun, "dry-run", false, "print targets without deleting them")
		fs.BoolVar(&opts.force, "force", false, "remove even if another process holds a lock")
	case "gc":
		bindStoreFlags()
		fs.BoolVar(&opts.dryRun, "dry-run", false, "report what would be removed without changing the DB")
		fs.StringVar(&opts.ttl, "ttl", "", "summary TTL for gc (duration or never; env GORAY_SUMMARY_TTL)")
		fs.StringVar(&opts.capacity, "capacity", "", "unreferenced summary limit for gc (0 disables; env GORAY_SUMMARY_CAPACITY)")
	case "info":
		bindStoreFlags()
	case "path":
		bindStoreFlags()
		fs.BoolVar(&opts.summaries, "summaries", false, "target the shared summary database")
	case "rm":
		bindStoreFlags()
		fs.BoolVar(&opts.summaries, "summaries", false, "target the shared summary database")
		fs.BoolVar(&opts.all, "all", false, "remove both working and summary databases")
		fs.BoolVar(&opts.dryRun, "dry-run", false, "print targets without deleting them")
		fs.BoolVar(&opts.force, "force", false, "remove even if another process holds a lock")
	case "export-summaries":
		bindStoreFlags()
		bindOutputFlag(fs, &opts.out, "write JSONL to a file instead of stdout")
	case "import-summaries":
		bindStoreFlags()
		fs.BoolVar(&opts.all, "all", false, "import records whose hashes do not match the current working tree")
	}
	return fs
}

func parseDBArgs(args []string) (dbOptions, error) {
	if len(args) == 0 {
		return dbOptions{}, usagef("db requires a subcommand: info, path, rm, prune, gc, export-summaries, or import-summaries")
	}
	if isHelpFlagToken(args[0]) {
		return dbOptions{}, flag.ErrHelp
	}
	opts := dbOptions{command: args[0]}
	switch opts.command {
	case "info", "path", "rm", "prune", "gc", "export-summaries", "import-summaries":
	default:
		return dbOptions{}, usagef("unknown db subcommand %q (use info, path, rm, prune, gc, export-summaries, or import-summaries)", opts.command)
	}

	var tags string
	fs := newDBFlagSet(opts.command, &opts, &tags)
	positionals, err := parseFlagSet(fs, args[1:])
	if err != nil {
		return dbOptions{}, err
	}
	opts.tags = buildTags(tags)
	switch opts.command {
	case "prune":
		if len(positionals) != 0 {
			return dbOptions{}, usagef("db prune accepts no path")
		}
		opts.path = "."
		return opts, nil
	case "import-summaries":
		if len(positionals) < 1 || len(positionals) > 2 {
			return dbOptions{}, usagef("db import-summaries requires a file and optional path")
		}
		opts.importFile = positionals[0]
		opts.path = "."
		if len(positionals) == 2 {
			opts.path = positionals[1]
		}
		return opts, nil
	default:
		opts.path, err = singlePath(positionals, "db "+opts.command)
		return opts, err
	}
}

func runDB(args []string, stdout, stderr io.Writer) error {
	opts, err := parseDBArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		printDBHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if opts.command == "prune" {
		return runDBPrune(opts, stdout)
	}
	if opts.command == "gc" {
		return runDBGC(opts, stdout)
	}
	if opts.command == "export-summaries" {
		return runDBExportSummaries(opts, stdout)
	}
	if opts.command == "import-summaries" {
		return runDBImportSummaries(opts, stdout, stderr)
	}
	if opts.command == "rm" {
		if dbPath, ok := explicitDBPath(opts.dbPath); ok {
			if dbPath == ":memory:" {
				return usagef("refusing to remove :memory: database")
			}
			result, removeErr := cache.RemoveDB(dbPath, removeOptions(opts))
			if removeErr != nil {
				return removeErr
			}
			printRemoved(stdout, result, opts.dryRun)
			return nil
		}
	}
	root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
	if err != nil {
		return err
	}
	if opts.command == "path" {
		var dbPath string
		pathOpts := cache.PathOptions{Tags: opts.tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch}
		if opts.summaries {
			dbPath, err = cache.ResolveSummaryPathWithOptions(root, opts.dbPath, pathOpts)
		} else {
			dbPath, err = cache.ResolvePathWithOptions(root, opts.dbPath, pathOpts)
		}
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(stdout, dbPath)
		return nil
	}
	if opts.command == "rm" {
		return runDBRemove(opts, root, stdout)
	}

	workingPath, summaryPath, err := cache.ResolvePathsWithOptions(root, opts.dbPath, cache.PathOptions{
		Tags: opts.tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch,
	})
	if err != nil {
		return err
	}
	summaries, err := cache.OpenSplit(workingPath, summaryPath)
	if err != nil {
		return fmt.Errorf("open summary cache: %w", err)
	}
	printCacheQuarantine(stderr, summaries)
	stats, statsErr := summaries.Stats(context.Background())
	closeErr := summaries.Close()
	if statsErr != nil {
		return statsErr
	}
	if closeErr != nil {
		return closeErr
	}
	_, _ = fmt.Fprintln(stdout, render.JSON(stats))
	return nil
}

func explicitDBPath(flagPath string) (string, bool) {
	if flagPath != "" {
		return flagPath, true
	}
	if env := os.Getenv("GORAY_DB"); env != "" {
		return env, true
	}
	return "", false
}

func removeOptions(opts dbOptions) cache.RemoveOptions {
	return cache.RemoveOptions{DryRun: opts.dryRun, Force: opts.force}
}

func printRemoved(stdout io.Writer, result cache.RemoveResult, dryRun bool) {
	if len(result.Files) == 0 {
		_, _ = fmt.Fprintln(stdout, "nothing to remove")
		return
	}
	verb := "removed"
	if dryRun {
		verb = "would remove"
	}
	for _, file := range result.Files {
		_, _ = fmt.Fprintf(stdout, "%s %s (%d bytes)\n", verb, file.Path, file.Size)
	}
}

func runDBRemove(opts dbOptions, root string, stdout io.Writer) error {
	removeFlags := removeOptions(opts)
	working, summary, err := cache.ResolvePathsWithOptions(root, "", cache.PathOptions{
		Tags: opts.tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch,
	})
	if err != nil {
		return err
	}
	targets := []string{working}
	switch {
	case opts.summaries:
		targets = []string{summary}
	case opts.all:
		targets = []string{working, summary}
	}
	seen := map[string]bool{}
	for _, target := range targets {
		if target == "" || seen[target] || target == ":memory:" {
			continue
		}
		seen[target] = true
		result, err := cache.RemoveDB(target, removeFlags)
		if err != nil {
			return err
		}
		printRemoved(stdout, result, opts.dryRun)
	}
	return nil
}

func runDBPrune(opts dbOptions, stdout io.Writer) error {
	result, err := cache.Prune(removeOptions(opts))
	if err != nil {
		return err
	}
	verb := "removed"
	if opts.dryRun {
		verb = "would remove"
	}
	for _, file := range result.Removed {
		_, _ = fmt.Fprintf(stdout, "%s %s (%d bytes)\n", verb, file.Path, file.Size)
	}
	for _, skipped := range result.Skipped {
		_, _ = fmt.Fprintf(stdout, "skipped %s: %s\n", skipped.Path, skipped.Reason)
	}
	if len(result.Removed) == 0 && len(result.Skipped) == 0 {
		_, _ = fmt.Fprintln(stdout, "nothing to prune")
	}
	_, _ = fmt.Fprintf(stdout, "reclaimed bytes: %d\n", result.ReclaimedBytes)
	return nil
}

func runDBGC(opts dbOptions, stdout io.Writer) error {
	retention, err := cache.ResolveRetention(opts.ttl, opts.capacity)
	if err != nil {
		return usagef("%s", err)
	}
	var workingPath, summaryPath string
	if dbPath, ok := explicitDBPath(opts.dbPath); ok {
		if dbPath == ":memory:" {
			return usagef("refusing to run gc on the :memory: database")
		}
		workingPath, summaryPath = dbPath, dbPath
	} else {
		root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
		if err != nil {
			return err
		}
		workingPath, summaryPath, err = cache.ResolvePathsWithOptions(root, "", cache.PathOptions{
			Tags: opts.tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch,
		})
		if err != nil {
			return err
		}
	}
	store, err := cache.OpenSplit(workingPath, summaryPath)
	if err != nil {
		return fmt.Errorf("open summary cache: %w", err)
	}
	result, gcErr := store.RunGCWithOptions(context.Background(), time.Now().UTC(), cache.GCOptions{
		TTL:      retention.TTL,
		Capacity: retention.Capacity,
		DryRun:   opts.dryRun,
	})
	closeErr := store.Close()
	if gcErr != nil {
		return gcErr
	}
	if closeErr != nil {
		return closeErr
	}
	payload := struct {
		cache.GCResult
		DBPath        string `json:"db_path"`
		SummaryDBPath string `json:"summary_db_path"`
	}{
		GCResult:      result,
		DBPath:        workingPath,
		SummaryDBPath: summaryPath,
	}
	_, _ = fmt.Fprintln(stdout, render.JSON(payload))
	return nil
}

func openDBTransferStore(opts dbOptions) (*cache.Cache, error) {
	var workingPath, summaryPath string
	if dbPath, ok := explicitDBPath(opts.dbPath); ok {
		if dbPath == ":memory:" {
			return nil, usagef("refusing to use the :memory: database for db %s", opts.command)
		}
		workingPath, summaryPath = dbPath, dbPath
	} else {
		root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
		if err != nil {
			return nil, err
		}
		workingPath, summaryPath, err = cache.ResolvePathsWithOptions(root, "", cache.PathOptions{
			Tags: opts.tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch,
		})
		if err != nil {
			return nil, err
		}
	}
	store, err := cache.OpenSplit(workingPath, summaryPath)
	if err != nil {
		return nil, fmt.Errorf("open summary cache: %w", err)
	}
	return store, nil
}

func runDBExportSummaries(opts dbOptions, stdout io.Writer) error {
	store, err := openDBTransferStore(opts)
	if err != nil {
		return err
	}
	ctx := context.Background()
	var exportErr error
	if opts.out == "" {
		_, exportErr = store.ExportSummaries(ctx, stdout)
	} else {
		exportErr = writeSummaryExport(opts.out, func(w io.Writer) error {
			_, err := store.ExportSummaries(ctx, w)
			return err
		})
	}
	closeErr := store.Close()
	if exportErr != nil {
		return exportErr
	}
	return closeErr
}

func writeSummaryExport(path string, write func(io.Writer) error) (err error) {
	dir := filepath.Dir(path)
	//nolint:gosec // exported summaries are user-facing artifacts and must remain readable.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".goray-summaries-*.jsonl")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = write(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func runDBImportSummaries(opts dbOptions, stdout, stderr io.Writer) error {
	file, err := os.Open(opts.importFile)
	if err != nil {
		return fmt.Errorf("open summary import: %w", err)
	}
	defer func() { _ = file.Close() }()
	store, err := openDBTransferStore(opts)
	if err != nil {
		return err
	}
	summary, importErr := store.ImportSummaries(context.Background(), file, cache.ImportOptions{All: opts.all})
	closeErr := store.Close()
	if importErr != nil {
		return importErr
	}
	payload := struct {
		cache.ImportSummary
		File string `json:"file"`
		All  bool   `json:"all"`
	}{ImportSummary: summary, File: opts.importFile, All: opts.all}
	_, _ = fmt.Fprintln(stdout, render.JSON(payload))
	if closeErr != nil {
		return closeErr
	}
	if summary.Total == 0 {
		return fmt.Errorf("no summary records found in %s", opts.importFile)
	}
	if summary.Inserted == 0 && summary.Unchanged == 0 && summary.Skipped > 0 {
		_, _ = fmt.Fprintf(stderr, "goray: no summaries imported (%d skipped); index the working tree first or use --all\n", summary.Skipped)
	}
	if summary.Failed == summary.Total {
		return fmt.Errorf("all %d summary records failed validation", summary.Total)
	}
	return nil
}
