package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServe(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`,
	}, "\n")

	var out bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, []Tool{{
		Name:        "echo",
		Description: "Echo text",
		InputSchema: map[string]any{"type": "object"},
		Annotations: &ToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false},
		Run: func(_ context.Context, args map[string]any) (string, bool) {
			return "echo:" + args["text"].(string), false
		},
	}})

	srv.SetVersion("v9.9.9")
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	if len(responses) != 5 {
		t.Fatalf("responses = %d, want 5\n%s", len(responses), out.String())
	}

	init := resultOf(t, responses["1"])
	if init["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocol = %v", init["protocolVersion"])
	}
	serverInfo := init["serverInfo"].(map[string]any)
	if serverInfo["version"] != "v9.9.9" || serverInfo["name"] != "goray" {
		t.Fatalf("serverInfo = %v", serverInfo)
	}

	list := resultOf(t, responses["2"])
	tools := list["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "echo" {
		t.Fatalf("tools = %v", tools)
	}
	annotations, ok := tools[0].(map[string]any)["annotations"].(map[string]any)
	if !ok {
		t.Fatalf("tools[0] annotations missing: %v", tools[0])
	}
	for _, key := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
		if _, ok := annotations[key]; !ok {
			t.Fatalf("annotations missing %s: %v", key, annotations)
		}
	}
	if annotations["readOnlyHint"] != true || annotations["openWorldHint"] != false {
		t.Fatalf("annotations = %v", annotations)
	}

	call := resultOf(t, responses["3"])
	content := call["content"].([]any)
	text := content[0].(map[string]any)["text"]
	if text != "echo:hi" || call["isError"] != false {
		t.Fatalf("tool result = %v", call)
	}

	if _, ok := responses["4"]; !ok {
		t.Fatal("missing ping response")
	}
}

func TestDisabledToolsAreOmittedAndRejected(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_tests"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"missing"}}`,
	}, "\n")

	var out bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, []Tool{{
		Name:        "echo",
		Description: "Echo text",
		InputSchema: map[string]any{"type": "object"},
		Run: func(context.Context, map[string]any) (string, bool) {
			return "echo", false
		},
	}})
	srv.SetDisabledTools([]string{"run_tests"})
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	list := resultOf(t, responses["1"])
	tools := list["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "echo" {
		t.Fatalf("tools = %v", tools)
	}

	for _, id := range []string{"2", "3"} {
		result := resultOf(t, responses[id])
		if result["isError"] != true {
			t.Fatalf("response %s is not an error: %v", id, result)
		}
		content := result["content"].([]any)
		text := content[0].(map[string]any)["text"].(string)
		want := "unknown tool: missing"
		if id == "2" {
			want = "disabled by server policy"
		}
		if !strings.Contains(text, want) {
			t.Fatalf("response %s text = %q, want %q", id, text, want)
		}
	}
}

func TestErrors(t *testing.T) {
	input := strings.Join([]string{
		`not json`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"missing"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"nope"}`,
	}, "\n")

	var out bytes.Buffer
	if err := NewServer(strings.NewReader(input), &out, nil).Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	if len(responses) != 3 {
		t.Fatalf("responses = %d\n%s", len(responses), out.String())
	}
	if errorCode(t, responses["null"]) != -32700 {
		t.Fatal("missing parse error")
	}
	if resultOf(t, responses["1"])["isError"] != true {
		t.Fatal("unknown tool must be a tool error")
	}
	if errorCode(t, responses["2"]) != -32601 {
		t.Fatal("missing method-not-found error")
	}
}

func decodeResponses(t *testing.T, output string) map[string]map[string]json.RawMessage {
	t.Helper()
	out := map[string]map[string]json.RawMessage{}
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("bad response %q: %v", line, err)
		}
		var id string
		if value, ok := raw["id"]; ok {
			id = strings.Trim(string(value), `"`)
		}
		out[id] = raw
	}
	return out
}

func resultOf(t *testing.T, raw map[string]json.RawMessage) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(raw["result"], &result); err != nil {
		t.Fatalf("result: %v", err)
	}
	return result
}

func errorCode(t *testing.T, raw map[string]json.RawMessage) int {
	t.Helper()
	var errObj struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(raw["error"], &errObj); err != nil {
		t.Fatalf("error: %v", err)
	}
	return errObj.Code
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestServeReturnsWriteError(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	err := NewServer(strings.NewReader(input), failingWriter{}, nil).Serve(context.Background())
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Serve error = %v, want io.ErrClosedPipe", err)
	}
}

func TestNotificationIgnored(t *testing.T) {
	input := `{"jsonrpc":"2.0","method":"tools/list"}` + "\n"
	var out bytes.Buffer
	if err := NewServer(strings.NewReader(input), &out, nil).Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("notification produced output: %s", out.String())
	}
}

func TestCancelInFlightToolSuppressesReply(t *testing.T) {
	cases := []struct {
		name     string
		id       string
		cancelID string
	}{
		{name: "numeric", id: "7", cancelID: "7"},
		{name: "string", id: `"req-7"`, cancelID: `"req-7"`},
		{name: "escaped string", id: `"req-\u0037"`, cancelID: `"req-7"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, pw := io.Pipe()
			var out bytes.Buffer
			started := make(chan struct{})
			finished := make(chan struct{})
			srv := NewServer(pr, &out, []Tool{{
				Name: "slow",
				Run: func(ctx context.Context, _ map[string]any) (string, bool) {
					close(started)
					<-ctx.Done()
					close(finished)
					return "late result", false
				},
			}})
			serveErr := make(chan error, 1)
			go func() { serveErr <- srv.Serve(context.Background()) }()

			if _, err := fmt.Fprintf(pw, `{"jsonrpc":"2.0","id":%s,"method":"tools/call","params":{"name":"slow","arguments":{}}}`+"\n", tc.id); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("tool did not start")
			}
			if _, err := fmt.Fprintf(pw, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%s}}`+"\n", tc.cancelID); err != nil {
				t.Fatal(err)
			}
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Fatal("notifications/cancelled did not cancel the tool context")
			}
			if err := pw.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-serveErr:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("server did not stop after stdin closed")
			}
			if strings.TrimSpace(out.String()) != "" {
				t.Fatalf("canceled request emitted a response: %s", out.String())
			}
		})
	}
}

func TestQueuedToolCallHonorsCancellation(t *testing.T) {
	cases := []struct {
		name         string
		cancelServer bool
	}{
		{name: "request cancellation"},
		{name: "server cancellation", cancelServer: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ran atomic.Bool
			srv := NewServer(strings.NewReader(""), io.Discard, []Tool{{
				Name: "queued",
				Run: func(context.Context, map[string]any) (string, bool) {
					ran.Store(true)
					return "ran", false
				},
			}})
			for i := 0; i < maxConcurrentReads; i++ {
				srv.readSem <- struct{}{}
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var wg sync.WaitGroup
			sink := stdioSink{server: srv}
			srv.callTool(ctx, Request{
				ID:     json.RawMessage("42"),
				Method: "tools/call",
				Params: json.RawMessage(`{"name":"queued","arguments":{}}`),
			}, "", false, sink, &wg)

			if tc.cancelServer {
				cancel()
			} else {
				srv.handle(context.Background(), Request{
					Method: "notifications/cancelled",
					Params: json.RawMessage(`{"requestId":42}`),
				}, "", sink, &sync.WaitGroup{})
			}

			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("queued tool call did not exit after cancellation")
			}
			if ran.Load() {
				t.Fatal("queued tool ran after cancellation")
			}
		})
	}
}

func TestToolPanicRecoveredAndLogged(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"boom","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"ok"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"shutdown"}`,
	}, "\n")

	var out, logs bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, []Tool{
		{
			Name: "boom",
			Run: func(context.Context, map[string]any) (string, bool) {
				panic("boom goes the tool")
			},
		},
		{
			Name: "echo",
			Run: func(_ context.Context, args map[string]any) (string, bool) {
				return "echo:" + args["text"].(string), false
			},
		},
	})
	srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	if len(responses) != 3 {
		t.Fatalf("responses = %d, want 3\n%s", len(responses), out.String())
	}
	panicked := resultOf(t, responses["1"])
	if panicked["isError"] != true {
		t.Fatalf("panic result = %v", panicked)
	}
	text, _ := panicked["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "internal error: boom panicked") {
		t.Fatalf("panic text = %q", text)
	}

	echo := resultOf(t, responses["2"])
	if echo["isError"] != false {
		t.Fatalf("healthy result = %v", echo)
	}
	echoText := echo["content"].([]any)[0].(map[string]any)["text"]
	if echoText != "echo:ok" {
		t.Fatalf("healthy text = %q", echoText)
	}

	logged := logs.String()
	for _, want := range []string{"tool handler panicked", "boom goes the tool", "goroutine"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("stderr log missing %q:\n%s", want, logged)
		}
	}
	if strings.Contains(out.String(), "goroutine") {
		t.Fatalf("stack trace leaked to stdout:\n%s", out.String())
	}

	srv.callsMu.Lock()
	pending := len(srv.calls)
	srv.callsMu.Unlock()
	if pending != 0 {
		t.Fatalf("panic left %d calls tracked", pending)
	}
}

func TestCanonicalRequestID(t *testing.T) {
	cases := map[string]string{
		`1`:          `1`,
		` 1 `:        `1`,
		`"abc"`:      `"abc"`,
		`"a\u0062c"`: `"abc"`,
		`null`:       "",
		``:           "",
	}
	for raw, want := range cases {
		if got := canonicalRequestID(json.RawMessage(raw)); got != want {
			t.Fatalf("canonicalRequestID(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSendFallsBackToInternalError(t *testing.T) {
	var out bytes.Buffer
	srv := NewServer(strings.NewReader(""), &out, nil)
	srv.send(stdioSink{server: srv}, Response{ID: json.RawMessage("9"), Result: make(chan int)})

	responses := decodeResponses(t, out.String())
	response, ok := responses["9"]
	if !ok {
		t.Fatalf("missing fallback response:\n%s", out.String())
	}
	if code := errorCode(t, response); code != -32603 {
		t.Fatalf("fallback error code = %d, want -32603", code)
	}
}

func TestToolCallValidatesArguments(t *testing.T) {
	var ran atomic.Int64
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"validated","arguments":{"symbol_id":"x","limit":"abc"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"validated","arguments":{"symbol_id":"x","mode":"sideways"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"validated","arguments":{"symbol_id":"x","limt":2}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"validated","arguments":{"symbol_id":"x","limit":2,"mode":"fast"}}}`,
	}, "\n")

	var out bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, []Tool{{
		Name: "validated",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"symbol_id": map[string]any{"type": "string"},
				"limit":     map[string]any{"type": "integer"},
				"mode":      map[string]any{"type": "string", "enum": []string{"fast", "slow"}},
			},
			"required": []string{"symbol_id"},
		},
		Run: func(context.Context, map[string]any) (string, bool) {
			ran.Add(1)
			return "ran", false
		},
	}})
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	for id, parameter := range map[string]string{"1": `"limit"`, "2": `"mode"`, "3": `"limt"`} {
		result := resultOf(t, responses[id])
		if result["isError"] != true {
			t.Fatalf("response %s isError = %v", id, result["isError"])
		}
		content := result["content"].([]any)
		text := content[0].(map[string]any)["text"].(string)
		if !strings.Contains(text, "invalid arguments for validated") || !strings.Contains(text, parameter) {
			t.Fatalf("response %s text = %q, want parameter %s", id, text, parameter)
		}
	}
	valid := resultOf(t, responses["4"])
	if valid["isError"] != false {
		t.Fatalf("valid call isError = %v", valid["isError"])
	}
	if ran.Load() != 1 {
		t.Fatalf("handler ran %d times, want 1", ran.Load())
	}
}

func TestOversizedMessageKeepsServing(t *testing.T) {
	oversized := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"` +
		strings.Repeat("x", maxMessageSize) + `"}}}`
	input := strings.Join([]string{
		oversized,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"shutdown"}`,
	}, "\n")

	var out bytes.Buffer
	srv := NewServer(strings.NewReader(input), &out, []Tool{{
		Name: "echo",
		Run: func(context.Context, map[string]any) (string, bool) {
			t.Fatal("oversized request must not reach the tool")
			return "", false
		},
	}})
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	tooLarge, ok := responses["null"]
	if !ok {
		t.Fatalf("missing oversized error response:\n%s", out.String())
	}
	if code := errorCode(t, tooLarge); code != -32600 {
		t.Fatalf("oversized error code = %d, want -32600", code)
	}
	message := errorMessage(t, tooLarge)
	for _, want := range []string{"maximum size", strconv.Itoa(maxMessageSize), "tools/call"} {
		if !strings.Contains(message, want) {
			t.Fatalf("oversized error message %q missing %q", message, want)
		}
	}
	if _, ok := responses["2"]; !ok {
		t.Fatalf("later request did not succeed:\n%s", out.String())
	}
}

func TestReadMessageDrainsOversizedLine(t *testing.T) {
	next := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	reader := bufio.NewReader(strings.NewReader(
		strings.Repeat("x", maxMessageSize+128) + "\n" + next + "\n",
	))

	line, tooLarge, err := readMessage(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !tooLarge || len(line) != 0 {
		t.Fatalf("first line = %d bytes, tooLarge = %v; want discarded oversized line", len(line), tooLarge)
	}

	line, tooLarge, err = readMessage(reader)
	if err != nil {
		t.Fatal(err)
	}
	if tooLarge || strings.TrimSpace(string(line)) != next {
		t.Fatalf("next line = %q, tooLarge = %v", line, tooLarge)
	}

	line, tooLarge, err = readMessage(bufio.NewReader(strings.NewReader(strings.Repeat("x", maxMessageSize+1))))
	if !tooLarge || len(line) != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("unterminated oversized line = %d bytes, tooLarge = %v, err = %v", len(line), tooLarge, err)
	}
}

func TestInitializeProtocolVersionNegotiation(t *testing.T) {
	cases := []struct {
		name   string
		params string
		want   string
	}{
		{name: "2024-11-05", params: `{"protocolVersion":"2024-11-05"}`, want: "2024-11-05"},
		{name: "2025-03-26", params: `{"protocolVersion":"2025-03-26"}`, want: "2025-03-26"},
		{name: "2025-06-18", params: `{"protocolVersion":"2025-06-18"}`, want: "2025-06-18"},
		{name: "unknown", params: `{"protocolVersion":"2099-01-01"}`, want: latestProtocolVersion},
		{name: "missing field", params: `{}`, want: latestProtocolVersion},
		{name: "null params", params: `null`, want: latestProtocolVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":%s}`, tc.params)
			var out bytes.Buffer
			if err := NewServer(strings.NewReader(input), &out, nil).Serve(context.Background()); err != nil {
				t.Fatal(err)
			}
			responses := decodeResponses(t, out.String())
			result := resultOf(t, responses["1"])
			if got := result["protocolVersion"]; got != tc.want {
				t.Fatalf("protocolVersion = %v, want %s", got, tc.want)
			}
		})
	}
}

func TestInitializeRejectsInvalidParams(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":"nope"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	}, "\n")

	var out bytes.Buffer
	if err := NewServer(strings.NewReader(input), &out, nil).Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	invalid, ok := responses["1"]
	if !ok {
		t.Fatalf("missing invalid-params response:\n%s", out.String())
	}
	if code := errorCode(t, invalid); code != -32602 {
		t.Fatalf("invalid initialize params code = %d, want -32602", code)
	}
	if message := errorMessage(t, invalid); !strings.Contains(message, "invalid initialize params") {
		t.Fatalf("invalid initialize params message = %q", message)
	}
	if _, ok := responses["2"]; !ok {
		t.Fatalf("later request did not succeed:\n%s", out.String())
	}
}

func TestBatchRequestRejected(t *testing.T) {
	input := strings.Join([]string{
		`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	}, "\n")

	var out bytes.Buffer
	if err := NewServer(strings.NewReader(input), &out, nil).Serve(context.Background()); err != nil {
		t.Fatal(err)
	}

	responses := decodeResponses(t, out.String())
	batch, ok := responses["null"]
	if !ok {
		t.Fatalf("missing batch error response:\n%s", out.String())
	}
	if code := errorCode(t, batch); code != -32600 {
		t.Fatalf("batch error code = %d, want -32600", code)
	}
	if message := errorMessage(t, batch); !strings.Contains(message, "batch requests are not supported") {
		t.Fatalf("batch error message = %q", message)
	}
	if _, ok := responses["2"]; !ok {
		t.Fatalf("later request did not succeed:\n%s", out.String())
	}
}

func TestToolProgressNotifications(t *testing.T) {
	cases := []struct {
		name  string
		token string
		want  any
	}{
		{name: "string token", token: `"tok-1"`, want: "tok-1"},
		{name: "numeric token", token: `7`, want: float64(7)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf(
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"},"_meta":{"progressToken":%s}}}`,
				tc.token,
			)
			var out bytes.Buffer
			srv := NewServer(strings.NewReader(input), &out, []Tool{{
				Name: "echo",
				Run: func(context.Context, map[string]any) (string, bool) {
					return "echo:hi", false
				},
			}})
			if err := srv.Serve(context.Background()); err != nil {
				t.Fatal(err)
			}

			responses := map[string]map[string]json.RawMessage{}
			var progress []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
				if line == "" {
					continue
				}
				var raw map[string]json.RawMessage
				if err := json.Unmarshal([]byte(line), &raw); err != nil {
					t.Fatalf("stdout line is not JSON-RPC: %q: %v", line, err)
				}
				var method string
				if rawMethod, ok := raw["method"]; ok {
					if err := json.Unmarshal(rawMethod, &method); err != nil {
						t.Fatalf("notification method: %v", err)
					}
				}
				if method == "notifications/progress" {
					var params map[string]any
					if err := json.Unmarshal(raw["params"], &params); err != nil {
						t.Fatalf("progress params: %v", err)
					}
					progress = append(progress, params)
					continue
				}
				id := ""
				if rawID, ok := raw["id"]; ok {
					id = strings.Trim(string(rawID), `"`)
				}
				responses[id] = raw
			}

			if len(progress) != 2 {
				t.Fatalf("progress notifications = %d, want 2\n%s", len(progress), out.String())
			}
			for i, want := range []float64{0, 1} {
				if progress[i]["progressToken"] != tc.want {
					t.Fatalf("progress[%d] token = %v, want %v", i, progress[i]["progressToken"], tc.want)
				}
				if progress[i]["progress"] != want {
					t.Fatalf("progress[%d] value = %v, want %v", i, progress[i]["progress"], want)
				}
				if progress[i]["total"] != float64(1) {
					t.Fatalf("progress[%d] total = %v, want 1", i, progress[i]["total"])
				}
			}
			result := resultOf(t, responses["1"])
			if result["isError"] != false {
				t.Fatalf("tool result = %v", result)
			}
		})
	}
}

func errorMessage(t *testing.T, raw map[string]json.RawMessage) string {
	t.Helper()
	var errObj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw["error"], &errObj); err != nil {
		t.Fatalf("error: %v", err)
	}
	return errObj.Message
}
