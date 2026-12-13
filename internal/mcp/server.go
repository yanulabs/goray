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
	"os"
	"runtime/debug"
	"sync"
)

const (
	maxConcurrentReads = 8

	// maxMessageSize bounds one JSON-RPC line. Oversized lines are drained and
	// rejected without buffering more than this amount.
	maxMessageSize = 4 << 20
)

// responseSink receives the encoded JSON-RPC messages produced while one
// inbound message is dispatched. The stdio sink writes every message as a line;
// the HTTP sink collects responses and drops notifications because one HTTP
// response body cannot carry a stream of progress events.
type responseSink interface {
	response(data []byte)
	notification(data []byte)
}

type stdioSink struct{ server *Server }

func (sink stdioSink) response(data []byte)     { sink.server.writeLine(data) }
func (sink stdioSink) notification(data []byte) { sink.server.writeLine(data) }

type collectSink struct {
	mu        sync.Mutex
	responses []Response
}

func (sink *collectSink) response(data []byte) {
	var response Response
	if err := json.Unmarshal(data, &response); err != nil {
		return
	}
	sink.mu.Lock()
	sink.responses = append(sink.responses, response)
	sink.mu.Unlock()
}

func (sink *collectSink) notification([]byte) {}

func (sink *collectSink) collected() []Response {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return append([]Response(nil), sink.responses...)
}

// Server is a JSON-RPC MCP server shared by the stdio and HTTP transports.
type Server struct {
	in        io.Reader
	out       io.Writer
	byName    map[string]Tool
	specs     []ToolSpec
	disabled  map[string]bool
	version   string
	readSem   chan struct{}
	writeMu   sync.Mutex
	outMu     sync.Mutex
	writeErr  error
	writeErrC chan error
	log       *slog.Logger

	// callsMu guards calls, which tracks the cancel function of every
	// in-flight tool call so notifications/cancelled can stop it.
	callsMu sync.Mutex
	calls   map[string]context.CancelFunc
}

// NewServer creates a server with the given transport and tool registry.
func NewServer(in io.Reader, out io.Writer, tools []Tool) *Server {
	s := &Server{
		in:        in,
		out:       out,
		byName:    make(map[string]Tool, len(tools)),
		specs:     make([]ToolSpec, 0, len(tools)),
		disabled:  make(map[string]bool),
		version:   "dev",
		readSem:   make(chan struct{}, maxConcurrentReads),
		writeErrC: make(chan error, 1),
		log:       slog.New(slog.NewTextHandler(os.Stderr, nil)),
		calls:     make(map[string]context.CancelFunc),
	}
	for _, tool := range tools {
		s.byName[tool.Name] = tool
		s.specs = append(s.specs, tool.spec())
	}
	return s
}

// SetVersion configures the version advertised during initialize.
func (s *Server) SetVersion(version string) {
	if version != "" {
		s.version = version
	}
}

// SetLogger configures where panic diagnostics are written. It must be called
// before Serve starts. The default logger writes to stderr so diagnostics never
// contaminate the JSON-RPC channel on stdout.
func (s *Server) SetLogger(logger *slog.Logger) {
	if logger != nil {
		s.log = logger
	}
}

// SetDisabledTools records tool names that exist but are intentionally not
// registered by server policy. Calls to them return a clear policy error
// instead of the generic unknown-tool result. It must be called before Serve.
func (s *Server) SetDisabledTools(names []string) {
	for _, name := range names {
		if name != "" {
			s.disabled[name] = true
		}
	}
}

// Serve reads JSON-RPC messages until stdin closes, shutdown is received, or
// ctx is done.
func (s *Server) Serve(ctx context.Context) (err error) {
	lines := make(chan inboundMessage)
	errCh := make(chan error, 1)
	go func() {
		defer close(lines)
		reader := bufio.NewReader(s.in)
		for {
			line, tooLarge, readErr := readMessage(reader)
			if tooLarge {
				select {
				case lines <- inboundMessage{tooLarge: true}:
				case <-ctx.Done():
					return
				}
			} else {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					select {
					case lines <- inboundMessage{line: bytes.Clone(trimmed)}:
					case <-ctx.Done():
						return
					}
				}
			}
			if readErr != nil {
				errCh <- readErr
				return
			}
		}
	}()

	sink := stdioSink{server: s}
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		if err == nil {
			err = s.pendingWriteError()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-s.writeErrC:
			return err
		case msg, ok := <-lines:
			if !ok {
				if err := s.pendingWriteError(); err != nil {
					return err
				}
				if readErr := <-errCh; readErr != nil && !errors.Is(readErr, io.EOF) {
					return readErr
				}
				return nil
			}
			if msg.tooLarge {
				s.tooLargeResponse(sink)
				continue
			}
			if s.dispatch(ctx, msg.line, "", sink, &wg) {
				return nil
			}
		}
	}
}

// HandleMessage dispatches one raw JSON-RPC message against the shared tool
// registry and returns every response produced by it. Tool calls block until
// the handler finishes or is canceled. sessionID scopes cancellation
// notifications so concurrent HTTP clients do not cancel each other's calls;
// pass an empty string when the transport has only one client. Notifications
// produce no responses, including notifications/cancelled, which still stops a
// matching in-flight call started by another request.
func (s *Server) HandleMessage(ctx context.Context, raw []byte, sessionID string) []Response {
	sink := &collectSink{}
	var wg sync.WaitGroup
	_ = s.dispatch(ctx, bytes.TrimSpace(raw), sessionID, sink, &wg)
	wg.Wait()
	return sink.collected()
}

// dispatch validates one inbound message and routes it. It reports whether the
// transport should stop, which only the stdio transport uses for "shutdown".
func (s *Server) dispatch(ctx context.Context, line []byte, sessionID string, sink responseSink, wg *sync.WaitGroup) (shutdown bool) {
	if len(line) > maxMessageSize {
		s.tooLargeResponse(sink)
		return false
	}
	if len(line) == 0 {
		s.send(sink, Response{ID: json.RawMessage("null"), Error: &Error{Code: -32600, Message: "empty JSON-RPC message"}})
		return false
	}
	if line[0] == '[' {
		s.send(sink, Response{ID: json.RawMessage("null"), Error: &Error{
			Code:    -32600,
			Message: "batch requests are not supported; send one JSON-RPC object per message",
		}})
		return false
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		s.send(sink, Response{ID: json.RawMessage("null"), Error: &Error{Code: -32700, Message: "invalid JSON"}})
		return false
	}
	return s.handle(ctx, req, sessionID, sink, wg)
}

// tooLargeResponse is the shared oversized-message error for both transports.
func (s *Server) tooLargeResponse(sink responseSink) {
	s.send(sink, Response{ID: json.RawMessage("null"), Error: &Error{
		Code: -32600,
		Message: fmt.Sprintf(
			"message exceeds maximum size of %d bytes (%d MiB); split large requests into smaller tools/call messages",
			maxMessageSize, maxMessageSize/(1<<20),
		),
	}})
}

// inboundMessage is one transport event: a trimmed request line or a marker for
// a line that exceeded maxMessageSize.
type inboundMessage struct {
	line     []byte
	tooLarge bool
}

// readMessage reads one newline-delimited message. A message larger than maxMessageSize
// is discarded while the rest of the line is drained, keeping memory bounded
// and leaving the reader positioned at the next message. A final line without a
// newline is returned together with io.EOF.
func readMessage(reader *bufio.Reader) (line []byte, tooLarge bool, err error) {
	for {
		chunk, readErr := reader.ReadSlice('\n')
		if len(chunk) > 0 {
			if tooLarge || len(line)+len(chunk) > maxMessageSize {
				tooLarge = true
				line = nil
			} else {
				line = append(line, chunk...)
			}
		}
		if readErr == nil {
			return line, tooLarge, nil
		}
		if errors.Is(readErr, bufio.ErrBufferFull) {
			continue
		}
		return line, tooLarge, readErr
	}
}

func (s *Server) handle(ctx context.Context, req Request, sessionID string, sink responseSink, wg *sync.WaitGroup) (shutdown bool) {
	notification := isNotification(req)

	switch req.Method {
	case "initialize":
		protocol := latestProtocolVersion
		if params := bytes.TrimSpace(req.Params); len(params) > 0 && !bytes.Equal(params, []byte("null")) {
			var initParams struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if err := json.Unmarshal(params, &initParams); err != nil {
				if !notification {
					s.send(sink, Response{ID: req.ID, Error: &Error{Code: -32602, Message: "invalid initialize params: " + err.Error()}})
				}
				break
			}
			protocol = negotiateProtocolVersion(initParams.ProtocolVersion)
		}
		s.reply(sink, notification, req.ID, map[string]any{
			"protocolVersion": protocol,
			"capabilities": map[string]any{
				"tools":     map[string]any{},
				"resources": map[string]any{},
				"prompts":   map[string]any{},
			},
			"serverInfo": map[string]any{"name": "goray", "version": s.version},
		})

	case "notifications/initialized", "initialized":
		// No response.

	case "notifications/cancelled":
		s.cancelCall(sessionID, req.Params)

	case "ping":
		s.reply(sink, notification, req.ID, map[string]any{})

	case "shutdown":
		s.reply(sink, notification, req.ID, map[string]any{})
		return true

	case "tools/list":
		s.reply(sink, notification, req.ID, map[string]any{"tools": s.specs})

	case "tools/call":
		s.callTool(ctx, req, sessionID, notification, sink, wg)

	case "resources/list":
		s.handleResourcesList(notification, req.ID, sink)

	case "resources/templates/list":
		s.handleResourceTemplatesList(notification, req.ID, sink)

	case "resources/read":
		s.handleResourceRead(ctx, req, sessionID, notification, sink, wg)

	case "prompts/list":
		s.handlePromptsList(notification, req.ID, sink)

	case "prompts/get":
		s.handlePromptGet(notification, req.ID, req.Params, sink)

	default:
		if !notification {
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: -32601, Message: "method not found: " + req.Method}})
		}
	}
	return false
}

func (s *Server) callTool(ctx context.Context, req Request, sessionID string, notification bool, sink responseSink, wg *sync.WaitGroup) {
	var call struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
		Meta      struct {
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(req.Params, &call); err != nil {
		if !notification {
			s.send(sink, Response{ID: req.ID, Error: &Error{Code: -32602, Message: "invalid tools/call params"}})
		}
		return
	}
	if call.Arguments == nil {
		call.Arguments = map[string]any{}
	}
	progressToken := normalizeProgressToken(call.Meta.ProgressToken)

	tool, ok := s.byName[call.Name]
	if !ok {
		if s.disabled[call.Name] {
			s.reply(sink, notification, req.ID, toolResult("tool "+call.Name+" is disabled by server policy", true))
			return
		}
		s.reply(sink, notification, req.ID, toolResult("unknown tool: "+call.Name, true))
		return
	}
	if err := ValidateArguments(tool.InputSchema, call.Arguments); err != nil {
		s.reply(sink, notification, req.ID, toolResult(fmt.Sprintf("invalid arguments for %s: %v", call.Name, err), true))
		return
	}

	s.executeTool(ctx, sessionID, req.ID, notification, sink, wg, tool, call.Arguments, progressToken, func(text string, failed bool) {
		s.reply(sink, false, req.ID, toolResult(text, failed))
	})
}

// executeTool runs one tool under the server concurrency and cancellation
// policy (exclusive write lock or read semaphore, notifications/cancelled
// tracking, progress notifications, panic recovery via runTool) and
// delivers its result through reply, which callers shape per method
// (tools/call results, resources/read contents, ...).
func (s *Server) executeTool(ctx context.Context, sessionID string, id json.RawMessage, notification bool, sink responseSink, wg *sync.WaitGroup, tool Tool, args map[string]any, progressToken json.RawMessage, reply func(text string, failed bool)) {
	reqCtx, cancel := context.WithCancel(ctx)
	key := callKey(sessionID, id)
	tracked := !notification && key != ""
	if tracked {
		s.callsMu.Lock()
		s.calls[key] = cancel
		s.callsMu.Unlock()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer cancel()
		defer func() {
			if tracked {
				s.callsMu.Lock()
				delete(s.calls, key)
				s.callsMu.Unlock()
			}
		}()

		if tool.Exclusive {
			s.writeMu.Lock()
			defer s.writeMu.Unlock()
			if reqCtx.Err() != nil {
				return
			}
		} else {
			select {
			case s.readSem <- struct{}{}:
				defer func() { <-s.readSem }()
			case <-reqCtx.Done():
				return
			}
			if reqCtx.Err() != nil {
				return
			}
		}

		if progressToken != nil {
			s.sendProgress(sink, progressToken, 0, 1, "tool "+tool.Name+" started")
		}
		text, failed := s.runTool(reqCtx, tool, args)
		if !s.finishCall(tracked, key, reqCtx) {
			return
		}
		if progressToken != nil {
			status := "completed"
			if failed {
				status = "failed"
			}
			s.sendProgress(sink, progressToken, 1, 1, "tool "+tool.Name+" "+status)
		}
		if !notification {
			reply(text, failed)
		}
	}()
}

// runTool invokes one handler and converts a panic into an error result. The
// recover keeps a single faulty tool from terminating the whole server; normal
// defer cleanup (cancellation tracking, concurrency slots) still runs after the
// error result is produced.
func (s *Server) runTool(ctx context.Context, tool Tool, args map[string]any) (text string, failed bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.log.Error("tool handler panicked",
				"tool", tool.Name,
				"panic", recovered,
				"stack", string(debug.Stack()),
			)
			text = "internal error: " + tool.Name + " panicked"
			failed = true
		}
	}()
	return tool.Run(ctx, args)
}

// cancelCall cancels one in-flight request by its canonical JSON-RPC id. The
// cancel function runs while callsMu is held so a completion racing with a
// cancellation either observes the canceled context or removes the entry
// before the cancellation can arrive; in both cases a canceled request never
// emits a reply. The session ID scopes IDs for the shared HTTP transport, where
// independent clients commonly start their IDs at 1.
func (s *Server) cancelCall(sessionID string, params json.RawMessage) {
	var cancelled struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &cancelled) != nil {
		return
	}
	key := callKey(sessionID, cancelled.RequestID)
	if key == "" {
		return
	}
	s.callsMu.Lock()
	if cancel := s.calls[key]; cancel != nil {
		cancel()
	}
	s.callsMu.Unlock()
}

// callKey scopes one request ID to its transport session. An empty session is
// the single-client stdio identity.
func callKey(sessionID string, id json.RawMessage) string {
	canonical := canonicalRequestID(id)
	if canonical == "" {
		return ""
	}
	if sessionID == "" {
		return canonical
	}
	return sessionID + "\x00" + canonical
}

// finishCall stops tracking a request and reports whether it may reply. A
// request canceled before this point is suppressed.
func (s *Server) finishCall(tracked bool, key string, reqCtx context.Context) bool {
	if !tracked {
		return reqCtx.Err() == nil
	}
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	delete(s.calls, key)
	return reqCtx.Err() == nil
}

// canonicalRequestID normalizes a JSON-RPC id so a cancellation notification
// matches regardless of insignificant whitespace or string escaping.
func canonicalRequestID(id json.RawMessage) string {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(trimmed)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return string(trimmed)
	}
	return string(canonical)
}

func (s *Server) reply(sink responseSink, notification bool, id json.RawMessage, result any) {
	if notification {
		return
	}
	s.send(sink, Response{ID: id, Result: result})
}

func (s *Server) pendingWriteError() error {
	select {
	case err := <-s.writeErrC:
		return err
	default:
		return nil
	}
}

func (s *Server) send(sink responseSink, resp Response) {
	resp.JSONRPC = "2.0"
	data, err := json.Marshal(resp)
	if err != nil {
		// Never leave the client waiting on an id whose result could not be
		// encoded. A minimal error response usually marshals even when the
		// result contains an unsupported value.
		fallback := Response{
			JSONRPC: "2.0",
			ID:      resp.ID,
			Error:   &Error{Code: -32603, Message: "internal error: failed to encode response"},
		}
		data, err = json.Marshal(fallback)
		if err != nil {
			fallback.ID = json.RawMessage("null")
			data, err = json.Marshal(fallback)
			if err != nil {
				return
			}
		}
	}
	sink.response(data)
}

func (s *Server) notify(sink responseSink, method string, params any) {
	data, err := json.Marshal(Notification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		s.log.Error("failed to encode notification", "method", method, "error", err)
		return
	}
	sink.notification(data)
}

func (s *Server) writeLine(data []byte) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.writeErr != nil {
		return
	}
	if _, err := s.out.Write(append(data, '\n')); err != nil {
		s.writeErr = err
		select {
		case s.writeErrC <- err:
		default:
		}
	}
}

// progressParams is the MCP notifications/progress payload. Progress values are
// deterministic integers so clients and tests can compare them directly.
type progressParams struct {
	ProgressToken json.RawMessage `json:"progressToken"`
	Progress      int             `json:"progress"`
	Total         int             `json:"total"`
	Message       string          `json:"message,omitempty"`
}

func (s *Server) sendProgress(sink responseSink, token json.RawMessage, progress, total int, message string) {
	s.notify(sink, "notifications/progress", progressParams{
		ProgressToken: token,
		Progress:      progress,
		Total:         total,
		Message:       message,
	})
}

// normalizeProgressToken drops absent and null tokens. Any other JSON value is
// passed through because MCP allows string or integer progress tokens.
func normalizeProgressToken(token json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(token)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}

func toolResult(text string, failed bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": failed,
	}
}

func isNotification(req Request) bool {
	trimmed := bytes.TrimSpace(req.ID)
	return len(trimmed) == 0 || string(trimmed) == "null"
}
