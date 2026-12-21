package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
	"github.com/yanulabs/goray/internal/tools"
)

var serveValueFlags = map[string]bool{
	"db": true, "log-level": true, "port": true, "tags": true,
	"host": true, "port-range": true, "port-file": true,
	"summary-ttl": true, "summary-capacity": true,
	"enable-tools": true, "disable-tools": true, "allowed-roots": true,
	"mcp-http": true, "mcp-token": true, "run-tests-max-timeout": true,
	"goos": true, "goarch": true, "since": true,
}

type serveOptions struct {
	path               string
	dbPath             string
	logLevel           string
	tags               string
	goos               string
	goarch             string
	host               string
	portFile           string
	summaryTTL         string
	summaryCapacity    string
	enableTools        []string
	disableTools       []string
	allowedRoots       []string
	mcpHTTPAddr        string
	mcpToken           string
	since              string
	churnWindow        time.Duration
	workspace          bool
	readOnly           bool
	port               int
	portRange          int
	runTestsMaxTimeout int
	strictPort         bool
	noWatch            bool
	retainPackages     bool
	partial            bool
	open               bool
	reportSwitch       bool
	mcpHTTPNonLoopback bool
	retention          cache.Retention
	// reportSwitchSet distinguishes an explicit --report-switch=false (or
	// GORAY_REPORT_SWITCH=false) from the loopback default.
	reportSwitchSet bool
}

func parseServeArgs(args []string) (serveOptions, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	quietFlagSet(fs)
	var opts serveOptions
	fs.StringVar(&opts.dbPath, "db", "", "SQLite cache path")
	fs.StringVar(&opts.logLevel, "log-level", envOr("GORAY_LOG_LEVEL", "info"), "log level")
	fs.IntVar(&opts.port, "port", envInt("GORAY_PORT", defaultServePort), "local HTTP port")
	fs.IntVar(&opts.portRange, "port-range", envInt("GORAY_PORT_RANGE", defaultPortRange), "candidate port window")
	fs.StringVar(&opts.host, "host", envOr("GORAY_HOST", defaultServeHost), "bind host")
	fs.StringVar(&opts.portFile, "port-file", os.Getenv("GORAY_PORT_FILE"), "write chosen URL and PID")
	fs.StringVar(&opts.summaryTTL, "summary-ttl", "", "summary TTL or never")
	fs.StringVar(&opts.summaryCapacity, "summary-capacity", "", "unreferenced summary limit; 0 disables")
	fs.StringVar(&opts.mcpHTTPAddr, "mcp-http", os.Getenv("GORAY_MCP_HTTP"), "optional streamable-HTTP MCP listen address (host:port)")
	fs.StringVar(&opts.mcpToken, "mcp-token", os.Getenv("GORAY_MCP_TOKEN"), "bearer token required by the HTTP MCP transport")
	fs.BoolVar(&opts.mcpHTTPNonLoopback, "mcp-http-non-loopback", envBool("GORAY_MCP_HTTP_NON_LOOPBACK"), "allow --mcp-http on a non-loopback address (requires --mcp-token)")
	fs.BoolVar(&opts.strictPort, "strict-port", envBool("GORAY_STRICT_PORT"), "fail instead of moving to another port")
	fs.StringVar(&opts.tags, "tags", "", "Go build tags (comma- or space-separated)")
	fs.StringVar(&opts.goos, "goos", os.Getenv("GORAY_GOOS"), "target GOOS for indexing (default: host; env GORAY_GOOS)")
	fs.StringVar(&opts.goarch, "goarch", os.Getenv("GORAY_GOARCH"), "target GOARCH for indexing (default: host; env GORAY_GOARCH)")
	fs.StringVar(&opts.since, "since", "", "default git churn window relative to the HEAD commit timestamp (e.g. 30d, 12w, 720h; default: 90d)")
	fs.BoolVar(&opts.workspace, "workspace", false, "index all modules in the active go.work")
	fs.BoolVar(&opts.noWatch, "no-watch", false, "disable watching")
	fs.BoolVar(&opts.retainPackages, "retain-packages", false, "retain type-checked packages for faster incremental rebuilds (uses more memory)")
	fs.BoolVar(&opts.partial, "partial", true, "serve an index from packages that load when others fail (default: true)")
	fs.BoolVar(&opts.open, "open", false, "open local report")
	fs.BoolVar(&opts.reportSwitch, "report-switch", envBool("GORAY_REPORT_SWITCH"), "enable project switching in the report UI (default: loopback only)")
	fs.BoolVar(&opts.readOnly, "read-only", envBool("GORAY_READ_ONLY"), "remove command-executing and state-changing MCP tools (env GORAY_READ_ONLY)")
	var enableTools, disableTools, allowedRoots string
	fs.StringVar(&enableTools, "enable-tools", "", "comma- or space-separated allowlist of MCP tool names")
	fs.StringVar(&disableTools, "disable-tools", "", "comma- or space-separated MCP tool names to remove")
	fs.StringVar(&allowedRoots, "allowed-roots", "", "comma- or space-separated directories that MCP project roots must stay within")
	fs.IntVar(&opts.runTestsMaxTimeout, "run-tests-max-timeout", envInt("GORAY_RUN_TESTS_MAX_TIMEOUT", 0), "maximum timeout_seconds accepted by run_tests in seconds; 0 keeps the default bound (env GORAY_RUN_TESTS_MAX_TIMEOUT)")
	positionals, err := parseFlagSet(fs, args)
	if err != nil {
		return serveOptions{}, err
	}
	opts.enableTools = uniqueStrings(splitPolicyList(enableTools))
	opts.disableTools = uniqueStrings(splitPolicyList(disableTools))
	opts.allowedRoots = uniqueStrings(splitPolicyList(allowedRoots))
	if _, ok := os.LookupEnv("GORAY_REPORT_SWITCH"); ok {
		opts.reportSwitchSet = true
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "report-switch" {
			opts.reportSwitchSet = true
		}
	})
	if opts.port < 0 || opts.port > 65535 {
		return serveOptions{}, usagef("--port must be between 0 and 65535")
	}
	if opts.portRange <= 0 || opts.portRange > 65535 {
		return serveOptions{}, usagef("--port-range must be between 1 and 65535")
	}
	if opts.runTestsMaxTimeout < 0 {
		return serveOptions{}, usagef("--run-tests-max-timeout must not be negative")
	}
	if opts.since != "" {
		window, err := index.ParseChurnWindow(opts.since)
		if err != nil {
			return serveOptions{}, usagef("%s", err)
		}
		opts.churnWindow = window
	}
	if opts.host == "" {
		return serveOptions{}, usagef("--host must not be empty")
	}
	opts.path, err = singlePath(positionals, "serve")
	if err != nil {
		return serveOptions{}, err
	}
	if err := validateServePolicy(&opts); err != nil {
		return serveOptions{}, err
	}
	retention, err := cache.ResolveRetention(opts.summaryTTL, opts.summaryCapacity)
	if err != nil {
		return serveOptions{}, usagef("%s", err)
	}
	opts.retention = retention
	if _, err := resolveMCPHTTPOptions(opts); err != nil {
		return serveOptions{}, err
	}
	return opts, nil
}

// reportSwitchEnabled enables the browser mutation endpoint by default on
// loopback binds. Any non-loopback bind requires an explicit --report-switch
// (or GORAY_REPORT_SWITCH=true); an explicit false disables loopback too.
func reportSwitchEnabled(opts serveOptions) bool {
	if opts.reportSwitchSet {
		return opts.reportSwitch
	}
	host := opts.host
	if host == "" {
		host = defaultServeHost
	}
	return isLoopbackHost(host)
}

func runServe(args []string, stderr io.Writer, opener func(string) error) error {
	opts, err := parseServeArgs(args)
	if err != nil {
		return err
	}
	return serve(opts, stderr, opener)
}

func serve(opts serveOptions, stderr io.Writer, opener func(string) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveContext(ctx, opts, os.Stdin, os.Stdout, stderr, opener)
}

func serveContext(ctx context.Context, opts serveOptions, stdin io.Reader, stdout, stderr io.Writer, opener func(string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	tags := buildTags(opts.tags)
	level, err := parseLevel(opts.logLevel)
	if err != nil {
		return usagef("%s", err)
	}
	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))
	formats := render.NewRegistry()
	mcpCfg, err := resolveMCPHTTPOptions(opts)
	if err != nil {
		return err
	}

	projects, err := newServeProjects(ctx, opts, tags, logger)
	if err != nil {
		return err
	}
	defer projects.Close()
	active := projects.Current()
	if active == nil {
		return errors.New("no active project")
	}

	var summaries tools.Summaries
	if active.summaries != nil {
		summaries = active.summaries
	}
	buildInfo := currentVersionInfo()
	policy := tools.Policy{
		ReadOnly:      opts.readOnly,
		EnabledTools:  opts.enableTools,
		DisabledTools: opts.disableTools,
		AllowedRoots:  projects.allowedRoots,
		ServerVersion: buildInfo.Version,
		ServerCommit:  buildInfo.Commit,
		ServerBuiltAt: buildInfo.Built,

		RunTestsMaxTimeoutSeconds: opts.runTestsMaxTimeout,
	}
	registry := tools.NewWithPolicy(active.store, formats, summaries, projects, policy)
	server := mcp.NewServer(stdin, stdout, registry)
	server.SetDisabledTools(tools.DisabledToolNames(registry))
	server.SetVersion(buildVersion())
	server.SetLogger(logger)

	listenCfg := listenConfig{
		port: opts.port, portRange: opts.portRange, host: opts.host, strict: opts.strictPort,
	}
	reserved, err := listenConfigured(listenCfg)
	if err != nil {
		return err
	}
	listener := reserved.listener
	url := localURL(listener)
	if reserved.fallback {
		_, _ = fmt.Fprintf(stderr, "  Port %d is in use, trying another one...\n", reserved.requested)
	}
	if !isLoopbackHost(opts.host) {
		_, _ = fmt.Fprintf(stderr, "  warning: binding non-loopback host %s; the report UI is network-accessible\n", opts.host)
	}
	switchEnabled := reportSwitchEnabled(opts)
	if !isLoopbackHost(opts.host) && switchEnabled {
		_, _ = fmt.Fprintln(stderr, "  warning: report project switching is enabled on a non-loopback bind")
	}
	var mcpHTTPServer *http.Server
	mcpHTTPURL := ""
	if mcpCfg.enabled {
		mcpHTTPServer, mcpHTTPURL, err = startMCPHTTPServer(ctx, mcpCfg, server, logger)
		if err != nil {
			_ = listener.Close()
			return err
		}
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = mcpHTTPServer.Shutdown(shutdownCtx)
		}()
		if mcpCfg.nonLoopback {
			_, _ = fmt.Fprintf(stderr, "  warning: MCP HTTP is network-accessible on %s; bearer token required\n", mcpHTTPURL)
		}
	}
	printServeBanner(stderr, url, mcpHTTPURL)
	_, _ = fmt.Fprintf(stderr, "  GORAY_REPORT_URL=%s\n", url)
	if mcpHTTPURL != "" {
		_, _ = fmt.Fprintf(stderr, "  GORAY_MCP_HTTP_URL=%s\n", mcpHTTPURL)
	}
	if opts.portFile != "" {
		if err := writePortFile(opts.portFile, url); err != nil {
			_ = listener.Close()
			return err
		}
		defer func() { _ = os.Remove(opts.portFile) }()
	}
	if opts.open && opener != nil {
		if err := opener(url); err != nil {
			logger.Warn("open local report", "err", err)
		}
	}

	if active.summaries != nil {
		logger.Info("summary cache ready", "root", active.root, "worktree_db", active.summaries.Path(), "summary_db", active.summaries.SummaryPath(),
			"summary_ttl", retentionTTLLabel(opts.retention.TTL), "summary_capacity", opts.retention.Capacity)
	} else {
		logger.Warn("summary cache unavailable; analysis tools continue without summary state", "root", active.root)
	}

	reportServer := startReportServer(ctx, listener, projects, logger, reportHandlerOptions{switchEnabled: switchEnabled})
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = reportServer.Shutdown(shutdownCtx)
	}()

	err = server.Serve(ctx)
	// Serve can return while ctx is still alive (stdin EOF or MCP shutdown).
	// Cancel before the deferred waits run so AutoRebuild, in-flight builds, and
	// the report server stop instead of blocking WaitForAuto/WaitForBuild.
	cancel()
	return err
}

// writePortFile publishes the chosen URL and PID so the Vite dev proxy and
// scripts can follow a moved port without scraping stderr.
func writePortFile(path, url string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	body := fmt.Sprintf("GORAY_REPORT_URL=%s\nPID=%d\n", url, os.Getpid())
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func parseLevel(value string) (slog.Level, error) {
	switch strings.ToLower(value) {
	case "", "info":
		return slog.LevelInfo, nil
	case "error":
		return slog.LevelError, nil
	case "off":
		return slog.Level(127), nil
	default:
		return 0, fmt.Errorf("invalid log level %q (use off, error, or info)", value)
	}
}

func retentionTTLLabel(ttl time.Duration) string {
	if ttl <= 0 {
		return "never"
	}
	return ttl.String()
}
