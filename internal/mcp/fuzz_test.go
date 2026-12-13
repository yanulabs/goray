package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
)

// FuzzReadMessage exercises the bounded line reader with adversarial chunk
// boundaries (tiny buffer forces ErrBufferFull paths) and oversized lines.
func FuzzReadMessage(f *testing.F) {
	f.Add("")
	f.Add("\n")
	f.Add("hello\n")
	f.Add("no newline at eof")
	f.Add(strings.Repeat("a", 9000) + "\n")
	f.Add("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n{\"x\":1}\n")
	f.Fuzz(func(t *testing.T, data string) {
		reader := bufio.NewReaderSize(strings.NewReader(data), 16)
		for i := 0; i < 3; i++ {
			line, tooLarge, err := readMessage(reader)
			if !tooLarge && len(line) > maxMessageSize {
				t.Fatalf("line = %d bytes exceeds maxMessageSize=%d without tooLarge", len(line), maxMessageSize)
			}
			if err != nil {
				return
			}
		}
	})
}

// FuzzHandleDispatch drives the JSON-RPC method dispatcher with fuzzed
// method names and parameter bytes. It must never panic or hang; tool
// execution is stubbed to an echo tool.
func FuzzHandleDispatch(f *testing.F) {
	for _, seed := range [][2]any{
		{"ping", nil},
		{"initialize", []byte(`{"protocolVersion":"2025-06-18"}`)},
		{"initialize", []byte(`{`)},
		{"tools/list", nil},
		{"tools/call", []byte(`{"name":"echo","arguments":{"text":"hi"}}`)},
		{"tools/call", []byte(`{"name":"echo","arguments":`)},
		{"tools/call", []byte(`not json`)},
		{"resources/read", []byte(`{"uri":"goray://map?workspace=bogus"}`)},
		{"resources/read", []byte(`{}`)},
		{"prompts/get", []byte(`{"name":"review-change-impact","arguments":{"base_ref":"main"}}`)},
		{"bogus/method", []byte(`{}`)},
		{"", nil},
	} {
		method, _ := seed[0].(string)
		params, _ := seed[1].([]byte)
		f.Add(method, params)
	}
	f.Fuzz(func(_ *testing.T, method string, params []byte) {
		if len(params) > 8192 {
			params = params[:8192]
		}
		srv := NewServer(strings.NewReader(""), io.Discard, []Tool{{
			Name:        "echo",
			Description: "Echo text",
			InputSchema: map[string]any{"type": "object"},
			Run: func(_ context.Context, _ map[string]any) (string, bool) {
				return "echo", false
			},
		}})
		var wg sync.WaitGroup
		sink := &collectSink{}
		req := Request{ID: json.RawMessage(`1`), Method: method, Params: params}
		srv.handle(context.Background(), req, "fuzz", sink, &wg)
		wg.Wait()
	})
}
