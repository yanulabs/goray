package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/mcp"
)

const defaultMCPHTTPHost = "127.0.0.1"

// mcpHTTPConfig is the validated streamable-HTTP MCP transport configuration.
// The transport is off unless enabled.
type mcpHTTPConfig struct {
	enabled     bool
	host        string
	port        int
	token       string
	nonLoopback bool
}

// resolveMCPHTTPOptions validates the --mcp-http family. Loopback is the
// default: an empty host binds 127.0.0.1, and any non-loopback bind needs both
// the explicit opt-in flag and a bearer token. The stdio transport is unaffected.
func resolveMCPHTTPOptions(opts serveOptions) (mcpHTTPConfig, error) {
	addr := strings.TrimSpace(opts.mcpHTTPAddr)
	token := opts.mcpToken
	if addr == "" {
		if token != "" {
			return mcpHTTPConfig{}, usagef("--mcp-token requires --mcp-http")
		}
		if opts.mcpHTTPNonLoopback {
			return mcpHTTPConfig{}, usagef("--mcp-http-non-loopback requires --mcp-http")
		}
		return mcpHTTPConfig{}, nil
	}
	if token != "" && !validMCPToken(token) {
		return mcpHTTPConfig{}, usagef("--mcp-token must contain only visible ASCII characters")
	}
	host, portValue, err := net.SplitHostPort(addr)
	if err != nil {
		return mcpHTTPConfig{}, usagef("--mcp-http must be host:port (for example 127.0.0.1:4331): %s", err)
	}
	if host == "" {
		host = defaultMCPHTTPHost
	}
	port, err := strconv.Atoi(portValue)
	if err != nil || port < 0 || port > 65535 {
		return mcpHTTPConfig{}, usagef("--mcp-http port must be between 0 and 65535")
	}
	loopback := isLoopbackHost(host)
	if !loopback && !opts.mcpHTTPNonLoopback {
		return mcpHTTPConfig{}, usagef(
			"--mcp-http %q is not a loopback address; pass --mcp-http-non-loopback and --mcp-token", addr)
	}
	if !loopback && token == "" {
		return mcpHTTPConfig{}, usagef("--mcp-http on a non-loopback address requires --mcp-token")
	}
	return mcpHTTPConfig{
		enabled: true, host: host, port: port, token: token, nonLoopback: !loopback,
	}, nil
}

func validMCPToken(token string) bool {
	if token == "" {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] < 0x21 || token[i] > 0x7e {
			return false
		}
	}
	return true
}

// startMCPHTTPServer binds the optional MCP HTTP listener and serves the same
// server instance as stdio. It never participates in report listener fallback:
// clients are configured with the exact MCP address.
func startMCPHTTPServer(ctx context.Context, cfg mcpHTTPConfig, server *mcp.Server, logger *slog.Logger) (*http.Server, string, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port)))
	if err != nil {
		return nil, "", fmt.Errorf("listen on MCP HTTP %s:%d: %w", cfg.host, cfg.port, err)
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", server.HTTPHandler(mcp.HTTPOptions{
		Token:        cfg.token,
		AllowedHosts: mcpHTTPAllowedHosts(cfg.host, listener),
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("MCP HTTP server stopped", "err", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	return httpServer, mcpHTTPURL(cfg.host, listenerPort(listener)), nil
}

// mcpHTTPAllowedHosts returns the Host/Origin authorities accepted by the
// handler. Loopback listeners also accept localhost and both loopback IPs;
// non-loopback listeners accept the configured host and the resolved listener
// address only.
func mcpHTTPAllowedHosts(host string, listener net.Listener) []string {
	port := strconv.Itoa(listenerPort(listener))
	hosts := map[string]struct{}{}
	add := func(value string) {
		value = strings.Trim(strings.TrimSpace(value), "[]")
		if value == "" || value == "0.0.0.0" || value == "::" {
			return
		}
		hosts[net.JoinHostPort(value, port)] = struct{}{}
	}
	add(host)
	if tcp, ok := listener.Addr().(*net.TCPAddr); ok {
		add(tcp.IP.String())
	}
	wildcard := host == "" || host == "0.0.0.0" || host == "::"
	if wildcard {
		// A wildcard bind is reachable through every local interface, and clients
		// choose which address to put in Host. Enumerating local interfaces keeps
		// the allowlist exact instead of accepting arbitrary Host values.
		if addresses, err := net.InterfaceAddrs(); err == nil {
			for _, address := range addresses {
				if network, ok := address.(*net.IPNet); ok && network.IP != nil {
					add(network.IP.String())
				}
			}
		}
	}
	if wildcard || isLoopbackHost(host) || strings.EqualFold(host, "localhost") {
		add("127.0.0.1")
		add("::1")
		add("localhost")
	}
	allowed := make([]string, 0, len(hosts))
	for authority := range hosts {
		allowed = append(allowed, authority)
	}
	sort.Strings(allowed)
	return allowed
}

// mcpHTTPURL builds the advertised endpoint. Wildcard binds are shown as
// loopback so the printed URL is dialable by a local client; the explicit
// non-loopback path always has a concrete host.
func mcpHTTPURL(host string, port int) string {
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = defaultMCPHTTPHost
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/mcp"
}
