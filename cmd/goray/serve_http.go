package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
	"github.com/yanulabs/goray/internal/report"
	"github.com/yanulabs/goray/internal/tools"
)

const (
	defaultServePort = 4321
	defaultPortRange = 100
	defaultServeHost = "127.0.0.1"

	// Winsock reports WSAEADDRINUSE (10048) instead of the synthetic POSIX
	// EADDRINUSE value used by syscall on Windows. syscall.Errno values are
	// comparable on every platform, so checking both is harmless elsewhere.
	wsaEAddrInUse syscall.Errno = 10048
)

type listenConfig struct {
	port      int
	portRange int
	host      string
	strict    bool
}

type listenResult struct {
	listener  net.Listener
	requested int
	port      int
	fallback  bool
}

// listenConfigured reserves a listener atomically. Only EADDRINUSE advances to
// the next candidate; every other bind error is returned immediately.
func listenConfigured(cfg listenConfig) (listenResult, error) {
	if cfg.port < 0 || cfg.port > 65535 {
		return listenResult{}, fmt.Errorf("invalid port %d", cfg.port)
	}
	if cfg.host == "" {
		cfg.host = defaultServeHost
	}
	if cfg.portRange <= 0 {
		cfg.portRange = defaultPortRange
	}
	listen := func(p int) (net.Listener, error) {
		return net.Listen("tcp", net.JoinHostPort(cfg.host, strconv.Itoa(p)))
	}
	result := listenResult{requested: cfg.port}
	if cfg.port == 0 {
		ln, err := listen(0)
		if err != nil {
			return listenResult{}, fmt.Errorf("listen on %s:0: %w", cfg.host, err)
		}
		result.listener = ln
		result.port = listenerPort(ln)
		return result, nil
	}

	last := cfg.port + cfg.portRange - 1
	if last > 65535 {
		last = 65535
	}
	for p := cfg.port; p <= last; p++ {
		ln, err := listen(p)
		if err == nil {
			result.listener = ln
			result.port = p
			result.fallback = p != cfg.port
			return result, nil
		}
		if !isAddrInUse(err) {
			return listenResult{}, fmt.Errorf("listen on %s:%d: %w", cfg.host, p, err)
		}
		if cfg.strict {
			return listenResult{}, fmt.Errorf("port %d is already in use (strict port mode): %w", p, err)
		}
	}
	return listenResult{}, fmt.Errorf(
		"no free port in range %d-%d on %s; stop the process using one of these ports or pass --port 0",
		cfg.port, last, cfg.host,
	)
}

func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, wsaEAddrInUse)
}

func listenerPort(ln net.Listener) int {
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

func localURL(ln net.Listener) string {
	addr := ln.Addr().String()
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok && tcp.Port == 0 {
		addr = tcp.IP.String() + ":0"
	}
	return "http://" + addr + "/"
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func printServeBanner(w io.Writer, url, mcpHTTPURL string) {
	_, _ = fmt.Fprintf(w, "\n  goray dev\n\n  ➜  Local:   %s\n", url)
	if mcpHTTPURL == "" {
		_, _ = fmt.Fprint(w, "  ➜  MCP:     stdio\n")
	} else {
		_, _ = fmt.Fprintf(w, "  ➜  MCP:     stdio + %s\n", mcpHTTPURL)
	}
	_, _ = fmt.Fprint(w, "  ➜  Press Ctrl+C to stop\n\n")
}

// reportProjectSource resolves the active project for each report request so
// the live UI follows switch_project without restarting the HTTP server.
type reportProjectSource interface {
	ReportProject() (*index.Store, *cache.Cache, func())
	ReportProjectState() reportProjectState
}

// reportProjectSwitcher is implemented by serveProjects. The browser mutation
// endpoint is only wired when the serve bind opts in to it.
type reportProjectSwitcher interface {
	SwitchProject(ctx context.Context, path string, workspace bool) (tools.Project, error)
}

// reportRecentProject is one entry in the in-memory project selector history.
type reportRecentProject struct {
	RootDir   string `json:"root_dir"`
	Workspace bool   `json:"workspace"`
}

// reportProjectState is the small, non-blocking payload behind /api/project.
// The report payload itself only exists after indexing completes; this state
// lets the header show the new root and its initializing/rebuilding progress
// while the previous graph remains on screen.
type reportProjectState struct {
	RootDir          string                  `json:"root_dir"`
	Workspace        bool                    `json:"workspace"`
	IndexState       index.State             `json:"index_state"`
	Partial          bool                    `json:"partial,omitempty"`
	ExcludedPackages []string                `json:"excluded_packages,omitempty"`
	Indexing         bool                    `json:"indexing"`
	Ready            bool                    `json:"ready"`
	ModulePath       string                  `json:"module_path,omitempty"`
	LastError        string                  `json:"last_error,omitempty"`
	CacheError       string                  `json:"cache_error,omitempty"`
	CacheFailures    int                     `json:"cache_failures,omitempty"`
	CacheQuarantined []cache.QuarantineEvent `json:"cache_quarantined,omitempty"`
	Watching         bool                    `json:"watching"`
	WatchDirectories int                     `json:"watch_directories,omitempty"`
	WatchError       string                  `json:"watch_error,omitempty"`
	WatchSkipped     []string                `json:"watch_skipped,omitempty"`
	LastRebuildAt    string                  `json:"last_rebuild_at,omitempty"`
	SwitchEnabled    bool                    `json:"switch_enabled"`
	PreviousRootDir  string                  `json:"previous_root_dir,omitempty"`
	Recent           []reportRecentProject   `json:"recent"`
}

type reportHandlerOptions struct {
	switchEnabled bool
}

type projectSwitchRequest struct {
	RootDir   string `json:"root_dir"`
	Workspace bool   `json:"workspace"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func startReportServer(ctx context.Context, ln net.Listener, source reportProjectSource, logger *slog.Logger, options reportHandlerOptions) *http.Server {
	server := &http.Server{
		Handler:           reportHandlerFromSource(source, logger, options),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("report server stopped", "err", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	return server
}

type reportSnapshot struct {
	mu         sync.Mutex
	store      *index.Store
	idx        *index.Index
	root       string
	generation uint64
	built      bool
	data       render.HTMLReport
	etag       string
}

// get returns the assembled report plus an ETag keyed by the immutable index
// snapshot, active root, and summary-cache generation. Unchanged snapshots
// keep their original GeneratedAt so clients can detect a true no-op poll.
// Keying the cache on the root makes a switch_project invalidate immediately
// even if a store or index pointer is ever reused.
func (c *reportSnapshot) get(ctx context.Context, store *index.Store, summaries *cache.Cache) (render.HTMLReport, string, error) {
	idx, err := store.Wait(ctx)
	if err != nil {
		return render.HTMLReport{}, "", fmt.Errorf("index is not ready: %w", err)
	}
	var generation uint64
	if summaries != nil {
		generation = summaries.Generation()
	}
	root := idx.RootDir

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.built && c.store == store && c.idx == idx && c.root == root && c.generation == generation {
		return c.data, c.etag, nil
	}
	data, err := report.BuildFromCache(ctx, idx, summaries)
	if err != nil {
		return render.HTMLReport{}, "", err
	}
	c.store, c.idx, c.root, c.generation, c.data, c.built = store, idx, root, generation, data, true
	c.etag = reportETag(root, idx.BuiltAt, generation)
	return data, c.etag, nil
}

func reportETag(root string, builtAt time.Time, generation uint64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", root, builtAt.UnixNano(), generation)))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func etagMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

type staticReportProjectSource struct {
	store     *index.Store
	summaries *cache.Cache
}

func (s staticReportProjectSource) ReportProject() (*index.Store, *cache.Cache, func()) {
	return s.store, s.summaries, func() {}
}

func (s staticReportProjectSource) ReportProjectState() reportProjectState {
	state := projectStateFromStore(s.store)
	if s.summaries != nil {
		state.CacheQuarantined = s.summaries.Quarantined()
	}
	return state
}

// projectStateFromStore is the read-only fallback for embedders and tests that
// use a single store rather than serveProjects.
func projectStateFromStore(store *index.Store) reportProjectState {
	if store == nil {
		return reportProjectState{Recent: []reportRecentProject{}}
	}
	status := store.Status()
	recent := make([]reportRecentProject, 0, 1)
	if status.RootDir != "" {
		recent = append(recent, reportRecentProject{RootDir: status.RootDir, Workspace: status.Workspace})
	}
	return reportProjectState{
		RootDir: status.RootDir, Workspace: status.Workspace,
		IndexState: status.IndexState, Partial: status.Partial, ExcludedPackages: status.ExcludedPackages,
		Indexing: status.Indexing, Ready: status.Ready,
		ModulePath: status.ModulePath, LastError: status.LastError,
		CacheError: status.CacheError, CacheFailures: status.CacheFailures,
		Watching: status.Watching, WatchDirectories: status.WatchDirectories,
		WatchError: status.WatchError, WatchSkipped: status.WatchSkipped,
		LastRebuildAt: status.LastRebuildAt,
		Recent:        recent,
	}
}

func reportHandlerFromSource(source reportProjectSource, logger *slog.Logger, options reportHandlerOptions) http.Handler {
	mux := http.NewServeMux()
	snapshot := &reportSnapshot{}
	build := func(ctx context.Context) (render.HTMLReport, string, error) {
		store, summaries, release := source.ReportProject()
		defer release()
		if store == nil {
			return render.HTMLReport{}, "", errors.New("no active project")
		}
		return snapshot.get(ctx, store, summaries)
	}
	mux.HandleFunc("/", reportIndexHandler(build, logger))
	mux.HandleFunc("/api/report", reportAPIHandler(build, logger))
	mux.HandleFunc("/api/project", reportProjectHandler(source, options))
	mux.HandleFunc("/api/project/switch", reportProjectSwitchHandler(source, logger, options))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	return recoverReportPanics(logger, mux)
}

// reportBuildFunc builds the live HTML report (and its ETag) for one request.
type reportBuildFunc func(ctx context.Context) (render.HTMLReport, string, error)

func reportIndexHandler(build reportBuildFunc, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		data, _, err := build(r.Context())
		if err != nil {
			logger.Warn("report request failed", "err", err)
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		html, err := render.RenderHTMLLive(data)
		if err != nil {
			logger.Warn("report render failed", "err", err)
			http.Error(w, "report render failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = io.WriteString(w, html)
	}
}

func reportAPIHandler(build reportBuildFunc, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/report" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		data, etag, err := build(r.Context())
		if err != nil {
			logger.Warn("report API request failed", "err", err)
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("ETag", etag)
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err := json.NewEncoder(w).Encode(data); err != nil {
			logger.Warn("report API encode failed", "err", err)
		}
	}
}

func reportProjectHandler(source reportProjectSource, options reportHandlerOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/project" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		state := source.ReportProjectState()
		state.SwitchEnabled = options.switchEnabled
		writeJSON(w, r, http.StatusOK, state)
	}
}

func reportProjectSwitchHandler(source reportProjectSource, logger *slog.Logger, options reportHandlerOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/project/switch" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !options.switchEnabled {
			writeJSONError(w, http.StatusForbidden, "project switching is disabled; on non-loopback hosts restart goray with --report-switch")
			return
		}
		if !requestIsSameOrigin(r) {
			writeJSONError(w, http.StatusForbidden, "cross-origin project switch rejected")
			return
		}
		if !requestHasJSONContentType(r) {
			writeJSONError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
			return
		}
		switcher, ok := source.(reportProjectSwitcher)
		if !ok {
			writeJSONError(w, http.StatusForbidden, "project switching is unavailable in this server")
			return
		}
		var request projectSwitchRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid switch request: "+err.Error())
			return
		}
		if strings.TrimSpace(request.RootDir) == "" {
			writeJSONError(w, http.StatusBadRequest, "root_dir is required")
			return
		}
		previous := source.ReportProjectState()
		if _, err := switcher.SwitchProject(r.Context(), request.RootDir, request.Workspace); err != nil {
			logger.Warn("report project switch failed", "root", request.RootDir, "err", err)
			writeJSONError(w, http.StatusBadRequest, "switch failed: "+err.Error())
			return
		}
		state := source.ReportProjectState()
		state.SwitchEnabled = true
		state.PreviousRootDir = previous.RootDir
		logger.Info("report project switched", "root", state.RootDir, "previous_root", previous.RootDir, "workspace", state.Workspace)
		writeJSON(w, r, http.StatusOK, state)
	}
}

// recoverReportPanics turns a handler panic into a logged 500 instead of the
// connection reset net/http's own recovery produces. The report server keeps
// serving subsequent requests.
func recoverReportPanics(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.Error("report handler panicked",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", recovered,
					"stack", string(debug.Stack()),
				)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorResponse{Error: message})
}

// requestHasJSONContentType blocks simple cross-site form posts; the project
// selector itself always sends application/json.
func requestHasJSONContentType(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

// requestIsSameOrigin rejects browser mutations from another origin while
// allowing non-browser clients such as curl (no Origin header).
func requestIsSameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.EqualFold(parsed.Scheme, scheme) && strings.EqualFold(parsed.Host, r.Host)
}
