package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestResolveMCPHTTPOptions(t *testing.T) {
	cases := []struct {
		name    string
		opts    serveOptions
		want    mcpHTTPConfig
		wantErr string
	}{
		{name: "disabled", want: mcpHTTPConfig{}},
		{
			name: "loopback",
			opts: serveOptions{mcpHTTPAddr: "127.0.0.1:4331"},
			want: mcpHTTPConfig{enabled: true, host: "127.0.0.1", port: 4331},
		},
		{
			name: "empty host defaults to loopback",
			opts: serveOptions{mcpHTTPAddr: ":4331"},
			want: mcpHTTPConfig{enabled: true, host: "127.0.0.1", port: 4331},
		},
		{
			name: "localhost",
			opts: serveOptions{mcpHTTPAddr: "localhost:0"},
			want: mcpHTTPConfig{enabled: true, host: "localhost", port: 0},
		},
		{
			name: "ipv6 loopback",
			opts: serveOptions{mcpHTTPAddr: "[::1]:4331"},
			want: mcpHTTPConfig{enabled: true, host: "::1", port: 4331},
		},
		{
			name: "loopback with token",
			opts: serveOptions{mcpHTTPAddr: "127.0.0.1:4331", mcpToken: "secret"},
			want: mcpHTTPConfig{enabled: true, host: "127.0.0.1", port: 4331, token: "secret"},
		},
		{
			name:    "non-loopback requires opt-in",
			opts:    serveOptions{mcpHTTPAddr: "0.0.0.0:4331"},
			wantErr: "non-loopback",
		},
		{
			name:    "non-loopback opt-in requires token",
			opts:    serveOptions{mcpHTTPAddr: "0.0.0.0:4331", mcpHTTPNonLoopback: true},
			wantErr: "requires --mcp-token",
		},
		{
			name: "non-loopback with opt-in and token",
			opts: serveOptions{mcpHTTPAddr: "0.0.0.0:4331", mcpHTTPNonLoopback: true, mcpToken: "secret"},
			want: mcpHTTPConfig{enabled: true, host: "0.0.0.0", port: 4331, token: "secret", nonLoopback: true},
		},
		{
			name:    "token without transport",
			opts:    serveOptions{mcpToken: "secret"},
			wantErr: "requires --mcp-http",
		},
		{
			name:    "opt-in without transport",
			opts:    serveOptions{mcpHTTPNonLoopback: true},
			wantErr: "requires --mcp-http",
		},
		{
			name:    "missing port",
			opts:    serveOptions{mcpHTTPAddr: "127.0.0.1"},
			wantErr: "host:port",
		},
		{
			name:    "non-numeric port",
			opts:    serveOptions{mcpHTTPAddr: "127.0.0.1:http"},
			wantErr: "between 0 and 65535",
		},
		{
			name:    "port out of range",
			opts:    serveOptions{mcpHTTPAddr: "127.0.0.1:70000"},
			wantErr: "between 0 and 65535",
		},
		{
			name:    "whitespace token",
			opts:    serveOptions{mcpHTTPAddr: "127.0.0.1:4331", mcpToken: "bad token"},
			wantErr: "visible ASCII",
		},
		{
			name:    "non-ascii token",
			opts:    serveOptions{mcpHTTPAddr: "127.0.0.1:4331", mcpToken: "t\u00f6ken"},
			wantErr: "visible ASCII",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveMCPHTTPOptions(tc.opts)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("config = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseServeMCPHTTPFlagsAndEnv(t *testing.T) {
	t.Setenv("GORAY_MCP_HTTP", "127.0.0.1:5100")
	t.Setenv("GORAY_MCP_TOKEN", "env-token")
	t.Setenv("GORAY_MCP_HTTP_NON_LOOPBACK", "false")
	opts, err := parseServeArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.mcpHTTPAddr != "127.0.0.1:5100" || opts.mcpToken != "env-token" || opts.mcpHTTPNonLoopback {
		t.Fatalf("env MCP options = %+v", opts)
	}

	t.Setenv("GORAY_MCP_HTTP", "")
	t.Setenv("GORAY_MCP_TOKEN", "")
	opts, err = parseServeArgs([]string{"--mcp-http", "127.0.0.1:5101", "--mcp-token", "flag-token"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.mcpHTTPAddr != "127.0.0.1:5101" || opts.mcpToken != "flag-token" {
		t.Fatalf("flag MCP options = %+v", opts)
	}
	if _, err := parseServeArgs([]string{"--mcp-http", "127.0.0.1:5101", "--help"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("--help after --mcp-http = %v, want flag.ErrHelp", err)
	}
	if _, err := parseServeArgs([]string{"--mcp-http", "0.0.0.0:5101"}); err == nil {
		t.Fatal("non-loopback --mcp-http without opt-in should fail")
	}
	if _, err := parseServeArgs([]string{"--mcp-http", "0.0.0.0:5101", "--mcp-http-non-loopback", "--mcp-token", "secret"}); err != nil {
		t.Fatalf("explicit non-loopback should parse: %v", err)
	}
}

func TestMCPHTTPAllowedHosts(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	port := strconv.Itoa(listenerPort(listener))
	allowed := mcpHTTPAllowedHosts("127.0.0.1", listener)
	joined := strings.Join(allowed, ",")
	for _, want := range []string{
		"127.0.0.1:" + port,
		"localhost:" + port,
		"[::1]:" + port,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("allowed hosts missing %q: %v", want, allowed)
		}
	}
	if !sortStrings(allowed) {
		t.Fatalf("allowed hosts are not deterministic: %v", allowed)
	}

	remote := mcpHTTPAllowedHosts("192.0.2.10", listener)
	remoteJoined := strings.Join(remote, ",")
	if !strings.Contains(remoteJoined, "192.0.2.10:"+port) {
		t.Fatalf("configured non-loopback host missing: %v", remote)
	}
	if strings.Contains(remoteJoined, "localhost:"+port) {
		t.Fatalf("non-loopback bind unexpectedly allows localhost: %v", remote)
	}

	wildcard := strings.Join(mcpHTTPAllowedHosts("0.0.0.0", listener), ",")
	if !strings.Contains(wildcard, "localhost:"+port) || !strings.Contains(wildcard, "127.0.0.1:"+port) {
		t.Fatalf("wildcard bind is missing loopback aliases: %s", wildcard)
	}
	if got := mcpHTTPURL("0.0.0.0", 4331); got != "http://127.0.0.1:4331/mcp" {
		t.Fatalf("wildcard MCP URL = %q", got)
	}
	if got := mcpHTTPURL("::1", 4331); got != "http://[::1]:4331/mcp" {
		t.Fatalf("IPv6 MCP URL = %q", got)
	}
}

func sortStrings(values []string) bool {
	for i := 1; i < len(values); i++ {
		if values[i-1] > values[i] {
			return false
		}
	}
	return true
}

func (b *syncBuffer) waitForLine(t *testing.T, marker string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		output := b.String()
		if index := strings.Index(output, marker); index >= 0 {
			rest := output[index+len(marker):]
			if end := strings.IndexByte(rest, '\n'); end >= 0 {
				return strings.TrimSpace(rest[:end])
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q in stderr:\n%s", marker, output)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type mcpHTTPClient struct {
	url     string
	token   string
	session string
	nextID  int
	client  *http.Client
}

func (c *mcpHTTPClient) request(t *testing.T, method string, params any) map[string]json.RawMessage {
	t.Helper()
	c.nextID++
	payload := map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method}
	if params != nil {
		payload["params"] = params
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		request.Header.Set("Mcp-Session-Id", c.session)
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	client := c.client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s = %d: %s", method, response.StatusCode, data)
	}
	if method == "initialize" && c.session == "" {
		c.session = response.Header.Get("Mcp-Session-Id")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode %s response %q: %v", method, data, err)
	}
	if raw["error"] != nil {
		t.Fatalf("%s returned error: %s", method, raw["error"])
	}
	return raw
}

func TestServeContextMCPHTTPTwoClientsShareProject(t *testing.T) {
	root, _, _ := newTestModule(t)
	stdinReader, stdinWriter := io.Pipe()
	stdout := &syncBuffer{}
	stderr := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	opts := serveOptions{
		path: root, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true, partial: true,
		mcpHTTPAddr: "127.0.0.1:0", mcpToken: "integration-token",
	}
	go func() {
		done <- serveContext(ctx, opts, stdinReader, stdout, stderr, nil)
	}()
	t.Cleanup(func() {
		cancel()
		_ = stdinWriter.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("serveContext did not stop\nstderr:\n%s", stderr.String())
		}
	})

	endpoint := stderr.waitForLine(t, "GORAY_MCP_HTTP_URL=", 15*time.Second)
	if !strings.HasSuffix(endpoint, "/mcp") {
		t.Fatalf("MCP HTTP URL = %q", endpoint)
	}
	if banner := stderr.String(); !strings.Contains(banner, "MCP:     stdio + "+endpoint) {
		t.Fatalf("banner missing HTTP endpoint:\n%s", banner)
	}
	rootURL := strings.TrimSuffix(endpoint, "/mcp") + "/"
	rootResponse, err := http.Post(rootURL, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = rootResponse.Body.Close()
	if rootResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("MCP listener root = %d, want 404", rootResponse.StatusCode)
	}

	// A request without the bearer token is rejected even on loopback.
	unauthorized, err := http.Post(endpoint, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request = %d", unauthorized.StatusCode)
	}

	clients := []*mcpHTTPClient{
		{url: endpoint, token: "integration-token"},
		{url: endpoint, token: "integration-token"},
	}
	toolsByName := make(map[string]bool)
	for _, client := range clients {
		client.request(t, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
		if client.session == "" {
			t.Fatal("initialize did not assign Mcp-Session-Id")
		}
		list := client.request(t, "tools/list", nil)
		var listResult struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(list["result"], &listResult); err != nil {
			t.Fatal(err)
		}
		for _, tool := range listResult.Tools {
			toolsByName[tool.Name] = true
		}
	}
	if !toolsByName["project_info"] || !toolsByName["get_dependency_graph"] {
		t.Fatalf("shared tool registry = %v", toolsByName)
	}

	type projectInfo struct {
		RootDir    string `json:"root_dir"`
		ModulePath string `json:"module_path"`
		Tools      int    `json:"tools"`
		Ready      bool   `json:"ready"`
	}
	projectInfoFor := func(client *mcpHTTPClient) projectInfo {
		t.Helper()
		raw := client.request(t, "tools/call", map[string]any{
			"name": "project_info", "arguments": map[string]any{},
		})
		var result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(raw["result"], &result); err != nil {
			t.Fatal(err)
		}
		if result.IsError || len(result.Content) == 0 {
			t.Fatalf("project_info result = %s", raw["result"])
		}
		var info projectInfo
		if err := json.Unmarshal([]byte(result.Content[0].Text), &info); err != nil {
			t.Fatalf("decode project_info %q: %v", result.Content[0].Text, err)
		}
		return info
	}
	deadline := time.Now().Add(15 * time.Second)
	for !projectInfoFor(clients[0]).Ready {
		if time.Now().After(deadline) {
			t.Fatalf("index did not become ready\nstderr:\n%s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	infos := []projectInfo{projectInfoFor(clients[0]), projectInfoFor(clients[1])}
	if infos[0].RootDir == "" || infos[0].RootDir != infos[1].RootDir {
		t.Fatalf("clients saw different roots: %+v", infos)
	}
	if infos[0].ModulePath != "example.com/check" || infos[1].ModulePath != infos[0].ModulePath {
		t.Fatalf("clients saw different modules: %+v", infos)
	}
	if infos[0].Tools != infos[1].Tools || infos[0].Tools == 0 {
		t.Fatalf("clients saw different tool counts: %+v", infos)
	}

	// Stdio stays live and shares the same server while HTTP requests are served.
	if _, err := io.WriteString(stdinWriter, `{"jsonrpc":"2.0","id":99,"method":"ping"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	stdout.waitForLine(t, `"id":99`, 5*time.Second)
	if strings.Contains(stdout.String(), "GORAY_MCP_HTTP_URL") {
		t.Fatalf("HTTP banner leaked to MCP stdout:\n%s", stdout.String())
	}
}
