package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
	"github.com/yanulabs/goray/internal/report"
)

var exportValueFlags = map[string]bool{"o": true, "out": true, "db": true, "tags": true, "timeout": true, "goos": true, "goarch": true}

type exportOptions struct {
	format    string
	path      string
	out       string
	dbPath    string
	tags      string
	goos      string
	goarch    string
	timeout   time.Duration
	workspace bool
	open      bool
}

func parseExportArgs(args []string) (exportOptions, error) {
	if len(args) == 0 {
		return exportOptions{}, usagef("export requires a format: html, md, or dot")
	}
	opts := exportOptions{format: args[0]}
	if strings.HasPrefix(opts.format, "-") {
		return exportOptions{}, usagef("export requires a format: html, md, or dot")
	}
	switch opts.format {
	case "html", "md", "dot":
	default:
		return exportOptions{}, usagef("unknown export format %q (use html, md, or dot)", opts.format)
	}

	fs := flag.NewFlagSet("export "+opts.format, flag.ContinueOnError)
	quietFlagSet(fs)
	fs.StringVar(&opts.out, "o", "", "output file")
	fs.StringVar(&opts.out, "out", "", "output file")
	fs.StringVar(&opts.dbPath, "db", "", "SQLite cache path")
	fs.StringVar(&opts.tags, "tags", "", "Go build tags (comma- or space-separated)")
	fs.StringVar(&opts.goos, "goos", os.Getenv("GORAY_GOOS"), "target GOOS for indexing (default: host; env GORAY_GOOS)")
	fs.StringVar(&opts.goarch, "goarch", os.Getenv("GORAY_GOARCH"), "target GOARCH for indexing (default: host; env GORAY_GOARCH)")
	fs.DurationVar(&opts.timeout, "timeout", 0, "indexing timeout (0 disables)")
	fs.BoolVar(&opts.workspace, "workspace", false, "index all modules in the active go.work")
	fs.BoolVar(&opts.open, "open", false, "open HTML report")
	positionals, err := parseFlagSet(fs, args[1:])
	if err != nil {
		return exportOptions{}, err
	}
	if opts.timeout < 0 {
		return exportOptions{}, usagef("--timeout must be non-negative")
	}
	opts.path, err = singlePath(positionals, "export "+opts.format)
	if err != nil {
		return exportOptions{}, err
	}
	if opts.open && opts.format != "html" {
		return exportOptions{}, usagef("--open is only valid with html exports")
	}
	return opts, nil
}

func runExport(args []string, stdout, stderr io.Writer, opener func(string) error) error {
	opts, err := parseExportArgs(args)
	if err != nil {
		return err
	}
	ctx, cancel := commandContext(context.Background(), opts.timeout)
	defer cancel()
	return export(ctx, opts, stdout, stderr, opener)
}

func export(ctx context.Context, opts exportOptions, stdout, stderr io.Writer, opener func(string) error) error {
	root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
	if err != nil {
		return err
	}
	content, err := renderExport(ctx, root, opts, stderr)
	if err != nil {
		return err
	}

	if opts.open {
		target := opts.out
		if target == "" {
			target = filepath.Join(os.TempDir(), "goray-"+cache.RepoSlug(root)+"-report.html")
			_, _ = fmt.Fprintln(stderr, target)
		}
		if err := writeReport(target, []byte(content), opts.format); err != nil {
			return err
		}
		if err := opener(target); err != nil {
			return fmt.Errorf("open %s: %w", target, err)
		}
		return nil
	}
	if opts.out != "" {
		return writeReport(opts.out, []byte(content), opts.format)
	}
	_, err = io.WriteString(stdout, content)
	return err
}

func renderExport(ctx context.Context, root string, opts exportOptions, stderr io.Writer) (string, error) {
	tags := buildTags(opts.tags)
	idx, err := index.BuildWithOptionsContext(ctx, root, index.BuildOptions{Tags: tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch})
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	formats := render.NewRegistry()
	pathOpts := cache.PathOptions{Tags: tags, Workspace: opts.workspace, GOOS: opts.goos, GOARCH: opts.goarch}
	switch opts.format {
	case "html":
		workingPath, summaryPath, err := cache.ResolvePathsWithOptions(root, opts.dbPath, pathOpts)
		if err != nil {
			return "", err
		}
		return buildHTML(ctx, idx, workingPath, summaryPath, stderr)
	case "md":
		base, ok := formats.RenderCodebaseMap("markdown", idx)
		if !ok {
			return "", errors.New("markdown renderer is not registered")
		}
		summaries, err := markdownSummaries(ctx, root, idx, opts.dbPath, pathOpts, stderr)
		if err != nil {
			return "", err
		}
		return base + summaries, nil
	case "dot":
		content, ok := formats.RenderCodebaseMap("dot", idx)
		if !ok {
			return "", errors.New("dot renderer is not registered")
		}
		return content, nil
	}
	return "", usagef("unknown export format %q (use html, md, or dot)", opts.format)
}

func markdownSummaries(ctx context.Context, root string, idx *index.Index, dbFlag string, pathOpts cache.PathOptions, stderr io.Writer) (string, error) {
	workingPath, summaryPath, err := cache.ResolvePathsWithOptions(root, dbFlag, pathOpts)
	if err != nil {
		return "", err
	}
	summaries, err := cache.OpenSplitForRoot(workingPath, summaryPath, idx.RootDir)
	if err != nil {
		printCacheFailure(stderr, err)
		return report.MarkdownSummaries(ctx, idx, nil)
	}
	printCacheQuarantine(stderr, summaries)
	section, sectionErr := report.MarkdownSummaries(ctx, idx, summaries)
	if sectionErr != nil {
		printCacheFailure(stderr, sectionErr)
		_ = summaries.Close()
		return report.MarkdownSummaries(ctx, idx, nil)
	}
	if closeErr := summaries.Close(); closeErr != nil {
		printCacheFailure(stderr, fmt.Errorf("close summary cache: %w", closeErr))
	}
	return section, nil
}

func buildHTML(ctx context.Context, idx *index.Index, workingPath, summaryPath string, stderr io.Writer) (string, error) {
	summaries, err := cache.OpenSplitForRoot(workingPath, summaryPath, idx.RootDir)
	if err != nil {
		printCacheFailure(stderr, err)
		return buildHTMLWithoutCache(ctx, idx)
	}
	printCacheQuarantine(stderr, summaries)
	reportData, err := report.Build(ctx, idx, summaries)
	if err != nil {
		printCacheFailure(stderr, err)
		_ = summaries.Close()
		return buildHTMLWithoutCache(ctx, idx)
	}
	html, err := render.RenderHTML(reportData)
	closeErr := summaries.Close()
	if closeErr != nil {
		printCacheFailure(stderr, fmt.Errorf("close summary cache: %w", closeErr))
	}
	if err != nil {
		return "", err
	}
	return html, nil
}

func buildHTMLWithoutCache(ctx context.Context, idx *index.Index) (string, error) {
	reportData, err := report.Build(ctx, idx, nil)
	if err != nil {
		return "", err
	}
	return render.RenderHTML(reportData)
}

func writeReport(path string, data []byte, format string) error {
	if format == "html" {
		return writeAtomic(path, data, ".goray-report-*.html")
	}
	dir := filepath.Dir(path)
	//nolint:gosec // exported reports are user-facing artifacts and must remain readable.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	//nolint:gosec // exported reports are user-facing artifacts and must remain readable.
	return os.WriteFile(path, data, 0o644)
}

func writeAtomic(path string, data []byte, pattern string) (err error) {
	dir := filepath.Dir(path)
	//nolint:gosec // exported reports are user-facing artifacts and must remain readable.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, pattern)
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
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func openBrowser(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", path)
	case "linux":
		cmd = exec.CommandContext(ctx, "xdg-open", path)
	case "windows":
		cmd = exec.CommandContext(ctx, "cmd", "/c", "start", "", path)
	default:
		return fmt.Errorf("unsupported platform %s", runtime.GOOS)
	}
	return cmd.Run()
}
