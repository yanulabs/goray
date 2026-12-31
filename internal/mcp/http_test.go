package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newHTTPTestHandler(t *testing.T, tools []Tool, options HTTPOptions) (http.Handler, *Server) {
	t.Helper()
	server := NewServer(strings.NewReader(""), io.Discard, tools)
	return server.HTTPHandler(options), server
}

func postHandler(t *testing.T, handler http.Handler, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return postHandlerContext(t, context.Background(), handler, body, headers)
}

func postHandlerContext(t *testing.T, ctx context.Context, handler http.Handler, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:4331/mcp", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	for key, value := range headers {
		if key == "Host" {
			request.Host = value
			continue
		}
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeHTTPResponse(t *testing.T, recorder *httptest.ResponseRecorder) Response {
	t.Helper()
	var response Response
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode HTTP response %q: %v", recorder.Body.String(), err)
	}
	return response
}

func decodeHTTPResult(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	response := decodeHTTPResponse(t, recorder)
	if response.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", response.Error)
	}
	raw, err := json.Marshal(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestHTTPProtocolInitializeListCall(t *testing.T) {
	var counter atomic.Int64
	handler, _ := newHTTPTestHandler(t, []Tool{
		{
			Name:        "echo",
			Description: "Echo text",
			InputSchema: map[string]any{"type": "object"},
			Run: func(_ context.Context, args map[string]any) (string, bool) {
				return "echo:" + args["text"].(string), false
			},
		},
		{
			Name:        "counter",
			Description: "Count shared calls",
			InputSchema: map[string]any{"type": "object"},
			Run: func(context.Context, map[string]any) (string, bool) {
				counter.Add(1)
				return "count", false
			},
		},
	}, HTTPOptions{})

	initialize := postHandler(t, handler,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil)
	if initialize.Code != http.StatusOK {
		t.Fatalf("initialize = %d: %s", initialize.Code, initialize.Body.String())
	}
	if got := initialize.Header().Get("Content-Type"); !strings.Contains(got, "application/json") {
		t.Fatalf("initialize content type = %q", got)
	}
	initResult := decodeHTTPResult(t, initialize)
	if initResult["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion = %v", initResult["protocolVersion"])
	}
	sessionID := initialize.Header().Get(sessionHeader)
	if !validSessionID(sessionID) {
		t.Fatalf("Mcp-Session-Id = %q", sessionID)
	}

	list := postHandler(t, handler, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		map[string]string{sessionHeader: sessionID})
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	if got := list.Header().Get(sessionHeader); got != "" {
		t.Fatalf("tools/list unexpectedly reset session: %q", got)
	}
	toolsList, ok := decodeHTTPResult(t, list)["tools"].([]any)
	if !ok || len(toolsList) != 2 {
		t.Fatalf("tools = %v", toolsList)
	}

	call := postHandler(t, handler,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`,
		map[string]string{sessionHeader: sessionID})
	if call.Code != http.StatusOK {
		t.Fatalf("tools/call = %d: %s", call.Code, call.Body.String())
	}
	callResult := decodeHTTPResult(t, call)
	if callResult["isError"] != false {
		t.Fatalf("tool result = %v", callResult)
	}
	text := callResult["content"].([]any)[0].(map[string]any)["text"]
	if text != "echo:hi" {
		t.Fatalf("tool text = %v", text)
	}

	// Two independent sessions still reach the same registry and index.
	second := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, nil)
	secondSession := second.Header().Get(sessionHeader)
	if secondSession == "" || secondSession == sessionID {
		t.Fatalf("second session = %q, first = %q", secondSession, sessionID)
	}
	for _, session := range []string{sessionID, secondSession} {
		recorder := postHandler(t, handler,
			`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"counter","arguments":{}}}`,
			map[string]string{sessionHeader: session})
		if recorder.Code != http.StatusOK {
			t.Fatalf("counter call = %d: %s", recorder.Code, recorder.Body.String())
		}
	}
	if got := counter.Load(); got != 2 {
		t.Fatalf("shared counter = %d, want 2", got)
	}

	notification := postHandler(t, handler, `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		map[string]string{sessionHeader: sessionID})
	if notification.Code != http.StatusAccepted {
		t.Fatalf("notification = %d, want 202", notification.Code)
	}
	if notification.Body.Len() != 0 {
		t.Fatalf("notification body = %q", notification.Body.String())
	}
}

func TestHTTPCancellationSuppressesResponse(t *testing.T) {
	started := make(chan struct{})
	finished := make(chan struct{})
	handler, server := newHTTPTestHandler(t, []Tool{{
		Name: "slow",
		Run: func(ctx context.Context, _ map[string]any) (string, bool) {
			close(started)
			<-ctx.Done()
			close(finished)
			return "late", false
		},
	}}, HTTPOptions{})

	const sessionID = "client-a"
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	t.Cleanup(cancelRequest)
	callDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		callDone <- postHandlerContext(t, requestCtx, handler,
			`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow","arguments":{}}}`,
			map[string]string{sessionHeader: sessionID})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("tool did not start")
	}

	cancelled := postHandler(t, handler,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`,
		map[string]string{sessionHeader: sessionID})
	if cancelled.Code != http.StatusAccepted {
		t.Fatalf("cancellation = %d, want 202", cancelled.Code)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not reach the tool context")
	}
	select {
	case recorder := <-callDone:
		if recorder.Code != http.StatusAccepted {
			t.Fatalf("canceled tools/call = %d: %s", recorder.Code, recorder.Body.String())
		}
		if recorder.Body.Len() != 0 {
			t.Fatalf("canceled tools/call body = %q, want empty", recorder.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled tools/call did not return")
	}

	server.callsMu.Lock()
	pending := len(server.calls)
	server.callsMu.Unlock()
	if pending != 0 {
		t.Fatalf("cancellation left %d tracked calls", pending)
	}
}

func TestHTTPCancellationIsScopedToSession(t *testing.T) {
	blocked := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(blocked) })
	}
	t.Cleanup(release)
	handler, server := newHTTPTestHandler(t, []Tool{{
		Name: "block",
		Run: func(_ context.Context, _ map[string]any) (string, bool) {
			<-blocked
			return "done", false
		},
	}}, HTTPOptions{})

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- postHandler(t, handler,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"block","arguments":{}}}`,
			map[string]string{sessionHeader: "client-a"})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		server.callsMu.Lock()
		tracked := len(server.calls)
		server.callsMu.Unlock()
		if tracked == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tool call was not tracked")
		}
		time.Sleep(time.Millisecond)
	}

	// The same numeric id from another session must not cancel client-a's call.
	other := postHandler(t, handler,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
		map[string]string{sessionHeader: "client-b"})
	if other.Code != http.StatusAccepted {
		t.Fatalf("other cancellation = %d", other.Code)
	}
	server.callsMu.Lock()
	stillTracked := len(server.calls)
	server.callsMu.Unlock()
	if stillTracked != 1 {
		t.Fatalf("cross-session cancellation removed the call: %d tracked", stillTracked)
	}
	release()
	select {
	case recorder := <-done:
		if recorder.Code != http.StatusOK {
			t.Fatalf("tools/call = %d: %s", recorder.Code, recorder.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tool call did not finish")
	}
}

func TestHTTPRejectsOversizedBody(t *testing.T) {
	handler, _ := newHTTPTestHandler(t, nil, HTTPOptions{})
	oversized := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` +
		strings.Repeat("x", maxMessageSize) + `"}}`
	recorder := postHandler(t, handler, oversized, nil)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request = %d: %s", recorder.Code, recorder.Body.String())
	}

	// The same handler keeps serving normal requests.
	normal := postHandler(t, handler, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, nil)
	if normal.Code != http.StatusOK {
		t.Fatalf("ping after oversized request = %d: %s", normal.Code, normal.Body.String())
	}

	custom, _ := newHTTPTestHandler(t, nil, HTTPOptions{MaxBodyBytes: 16})
	if recorder := postHandler(t, custom, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("custom body limit = %d", recorder.Code)
	}
}

func TestHTTPHostAndOriginValidation(t *testing.T) {
	handler, _ := newHTTPTestHandler(t, nil, HTTPOptions{})

	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "evil.example:4331"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("invalid Host = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Origin": "http://evil.example:4331"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("cross-origin = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Origin": "null"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("null origin = %d: %s", recorder.Code, recorder.Body.String())
	}
	sameOrigin := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Origin": "http://127.0.0.1:4331"})
	if sameOrigin.Code != http.StatusOK {
		t.Fatalf("same-origin = %d: %s", sameOrigin.Code, sameOrigin.Body.String())
	}
	for _, host := range []string{"[::1]:4331", "[::1]"} {
		if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
			map[string]string{"Host": host}); recorder.Code != http.StatusOK {
			t.Fatalf("loopback Host %q = %d: %s", host, recorder.Code, recorder.Body.String())
		}
	}

	allowed, _ := newHTTPTestHandler(t, nil, HTTPOptions{AllowedHosts: []string{"mcp.local:4331"}})
	if recorder := postHandler(t, allowed, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "mcp.local:4331"}); recorder.Code != http.StatusOK {
		t.Fatalf("allowlisted Host = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := postHandler(t, allowed, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "127.0.0.1:4331"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("unlisted loopback Host = %d: %s", recorder.Code, recorder.Body.String())
	}
	// A loopback authority with a different port is rejected as well.
	if recorder := postHandler(t, allowed, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "mcp.local:9999"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("Host with wrong port = %d: %s", recorder.Code, recorder.Body.String())
	}
	// A port-pinned allowlist rejects an omitted Host port, including with a
	// matching Origin header.
	if recorder := postHandler(t, allowed, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "mcp.local"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("Host with omitted port = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := postHandler(t, allowed, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "mcp.local", "Origin": "http://mcp.local"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("matching Origin with omitted Host port = %d: %s", recorder.Code, recorder.Body.String())
	}

	hostOnly, _ := newHTTPTestHandler(t, nil, HTTPOptions{AllowedHosts: []string{"mcp.local"}})
	for _, host := range []string{"mcp.local", "mcp.local:4331"} {
		if recorder := postHandler(t, hostOnly, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
			map[string]string{"Host": host}); recorder.Code != http.StatusOK {
			t.Fatalf("host-only allowlisted Host %q = %d: %s", host, recorder.Code, recorder.Body.String())
		}
	}

	defaultPorts, _ := newHTTPTestHandler(t, nil, HTTPOptions{AllowedHosts: []string{"mcp.local:80", "secure.local:443"}})
	for _, host := range []string{"mcp.local", "secure.local"} {
		if recorder := postHandler(t, defaultPorts, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
			map[string]string{"Host": host}); recorder.Code != http.StatusOK {
			t.Fatalf("default-port allowlisted Host %q = %d: %s", host, recorder.Code, recorder.Body.String())
		}
	}
	if recorder := postHandler(t, defaultPorts, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Host": "mcp.local:81"}); recorder.Code != http.StatusForbidden {
		t.Fatalf("Host with wrong port for default-port allowlist = %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestHTTPFailedInitializeDoesNotIssueSessionID(t *testing.T) {
	handler, _ := newHTTPTestHandler(t, nil, HTTPOptions{})

	recorder := postHandler(t, handler,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":"invalid"}`, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("failed initialize = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get(sessionHeader); got != "" {
		t.Fatalf("failed initialize issued Mcp-Session-Id %q", got)
	}
	response := decodeHTTPResponse(t, recorder)
	if response.Error == nil || response.Error.Code != -32602 {
		t.Fatalf("failed initialize response = %+v, want -32602", response.Error)
	}
}

func TestHTTPBearerToken(t *testing.T) {
	handler, _ := newHTTPTestHandler(t, nil, HTTPOptions{Token: "s3cret-token"})

	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("missing token = %d", recorder.Code)
	} else if got := recorder.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Authorization": "Bearer wrong"}); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d", recorder.Code)
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Authorization": "bearer s3cret-token"}); recorder.Code != http.StatusOK {
		t.Fatalf("valid token = %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestHTTPRequestValidation(t *testing.T) {
	handler, _ := newHTTPTestHandler(t, nil, HTTPOptions{})

	get := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:4331/mcp", nil)
	getRecorder := httptest.NewRecorder()
	handler.ServeHTTP(getRecorder, get)
	if getRecorder.Code != http.StatusMethodNotAllowed || getRecorder.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET = %d %q", getRecorder.Code, getRecorder.Header().Get("Allow"))
	}

	noContentType := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:4331/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	noContentTypeRecorder := httptest.NewRecorder()
	handler.ServeHTTP(noContentTypeRecorder, noContentType)
	if noContentTypeRecorder.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("missing content type = %d", noContentTypeRecorder.Code)
	}

	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Accept": "text/html"}); recorder.Code != http.StatusNotAcceptable {
		t.Fatalf("bad Accept = %d", recorder.Code)
	}
	if recorder := postHandler(t, handler, ``, nil); recorder.Code != http.StatusBadRequest {
		t.Fatalf("empty body = %d", recorder.Code)
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{sessionHeader: "bad session"}); recorder.Code != http.StatusBadRequest {
		t.Fatalf("bad session id = %d", recorder.Code)
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Content-Type": "application/json; charset=utf-8", "Accept": "text/event-stream"}); recorder.Code != http.StatusOK {
		t.Fatalf("charset/SSE Accept = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		map[string]string{"Accept": "*/*"}); recorder.Code != http.StatusOK {
		t.Fatalf("wildcard Accept = %d: %s", recorder.Code, recorder.Body.String())
	}

	batch := postHandler(t, handler, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, nil)
	if batch.Code != http.StatusOK {
		t.Fatalf("batch status = %d", batch.Code)
	}
	if response := decodeHTTPResponse(t, batch); response.Error == nil || response.Error.Code != -32600 {
		t.Fatalf("batch response = %+v", response)
	}
	invalid := postHandler(t, handler, `not json`, nil)
	if response := decodeHTTPResponse(t, invalid); response.Error == nil || response.Error.Code != -32700 {
		t.Fatalf("parse error response = %+v", response)
	}
}

func TestHandleMessageTransportNeutral(t *testing.T) {
	var calls atomic.Int64
	server := NewServer(strings.NewReader(""), io.Discard, []Tool{{
		Name: "value",
		Run: func(context.Context, map[string]any) (string, bool) {
			calls.Add(1)
			return "value", false
		},
	}})

	responses := server.HandleMessage(context.Background(),
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"value","arguments":{}}}`), "")
	if len(responses) != 1 || responses[0].JSONRPC != "2.0" || responses[0].Error != nil {
		t.Fatalf("responses = %+v", responses)
	}
	if calls.Load() != 1 {
		t.Fatalf("tool calls = %d", calls.Load())
	}
	if responses := server.HandleMessage(context.Background(),
		[]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), ""); len(responses) != 0 {
		t.Fatalf("notification responses = %+v", responses)
	}
	if responses := server.HandleMessage(context.Background(), []byte(`[]`), ""); len(responses) != 1 ||
		responses[0].Error == nil || responses[0].Error.Code != -32600 {
		t.Fatalf("batch responses = %+v", responses)
	}
	oversized := append([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping","params":"`), bytes.Repeat([]byte("x"), maxMessageSize)...)
	if responses := server.HandleMessage(context.Background(), oversized, ""); len(responses) != 1 ||
		responses[0].Error == nil || responses[0].Error.Code != -32600 {
		t.Fatalf("oversized responses = %+v", responses)
	}
	// HTTP shutdown only answers; it does not stop a shared server.
	if responses := server.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"shutdown"}`), ""); len(responses) != 1 {
		t.Fatalf("shutdown responses = %+v", responses)
	}
	if responses := server.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"ping"}`), ""); len(responses) != 1 {
		t.Fatalf("ping after shutdown responses = %+v", responses)
	}
}

func TestHTTPResponseBodyIsNotFramed(t *testing.T) {
	handler, _ := newHTTPTestHandler(t, nil, HTTPOptions{})
	recorder := postHandler(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	body := recorder.Body.Bytes()
	if bytes.Contains(body, []byte("\n{")) || bytes.HasPrefix(body, []byte("event:")) {
		t.Fatalf("HTTP response used stdio/SSE framing: %q", body)
	}
	if !strings.HasSuffix(recorder.Body.String(), "\n") {
		t.Fatalf("HTTP response is not a single JSON object: %q", recorder.Body.String())
	}
}

func TestValidSessionID(t *testing.T) {
	for _, value := range []string{"abc", "A.b_c-9", strings.Repeat("a", maxSessionIDLength)} {
		if !validSessionID(value) {
			t.Fatalf("validSessionID(%q) = false", value)
		}
	}
	for _, value := range []string{"", "bad session", "../x", "a\nb", strings.Repeat("a", maxSessionIDLength+1)} {
		if validSessionID(value) {
			t.Fatalf("validSessionID(%q) = true", value)
		}
	}
}
