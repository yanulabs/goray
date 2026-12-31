package mcp

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
)

const (
	// sessionHeader is the optional MCP session identifier. The HTTP transport is
	// stateless: the server echoes the client's value to scope cancellation
	// notifications, but keeps no session table. A client that omits it can still
	// use every tool, and two clients that omit it share one cancellation scope.
	sessionHeader = "Mcp-Session-Id"

	maxSessionIDLength = 128
)

var (
	errEmptyBody    = errors.New("empty request body")
	errBodyTooLarge = errors.New("request body exceeds the MCP message limit")
)

// HTTPOptions configures the streamable-HTTP MCP handler.
type HTTPOptions struct {
	// Token enables bearer authentication when non-empty. Non-loopback binds
	// should always set it; the CLI enforces that policy.
	Token string

	// AllowedHosts lists the host:port authorities accepted in Host and Origin
	// headers. The CLI passes the actual listener addresses. When empty, only
	// loopback authorities are accepted, which protects direct package users
	// from DNS-rebinding requests by default.
	AllowedHosts []string

	// MaxBodyBytes bounds one POST body. Zero uses the stdio message limit
	// (4 MiB).
	MaxBodyBytes int64
}

// HTTPHandler returns a stateless streamable-HTTP handler for the shared tool
// registry. It accepts one JSON-RPC object per POST and returns one JSON
// response (or 202 with no body for notifications and canceled calls). MCP
// progress notifications are not streamed over HTTP; the final tool result is
// still returned. The handler validates Host and Origin, enforces an optional
// bearer token, and bounds request bodies.
func (s *Server) HTTPHandler(options HTTPOptions) http.Handler {
	handler := &httpHandler{
		server:       s,
		allowedHosts: normalizeHosts(options.AllowedHosts),
		maxBodyBytes: options.MaxBodyBytes,
	}
	if handler.maxBodyBytes <= 0 {
		handler.maxBodyBytes = maxMessageSize
	}
	if options.Token != "" {
		handler.requireToken = true
		handler.tokenHash = sha256.Sum256([]byte(options.Token))
	}
	return handler
}

type httpHandler struct {
	server       *Server
	requireToken bool
	tokenHash    [sha256.Size]byte
	allowedHosts []string
	maxBodyBytes int64
}

type httpErrorResponse struct {
	Error string `json:"error"`
}

func (h *httpHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setMCPHeaders(w)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeMCPError(w, http.StatusMethodNotAllowed, "method not allowed; POST one JSON-RPC object")
		return
	}
	if !h.hostAllowed(r.Host) {
		writeMCPError(w, http.StatusForbidden, "invalid Host header")
		return
	}
	if !h.originAllowed(r) {
		writeMCPError(w, http.StatusForbidden, "cross-origin MCP request rejected")
		return
	}
	if !h.authorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="goray-mcp"`)
		writeMCPError(w, http.StatusUnauthorized, "missing or invalid bearer token")
		return
	}
	if !requestHasJSONContentType(r) {
		writeMCPError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return
	}
	if !requestAcceptsJSON(r) {
		writeMCPError(w, http.StatusNotAcceptable, "accept must include application/json or text/event-stream")
		return
	}
	sessionID := strings.TrimSpace(r.Header.Get(sessionHeader))
	if sessionID != "" && !validSessionID(sessionID) {
		writeMCPError(w, http.StatusBadRequest, "invalid Mcp-Session-Id header")
		return
	}

	body, err := readMCPBody(w, r, h.maxBodyBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			writeMCPError(w, http.StatusRequestEntityTooLarge, "request body exceeds the MCP message limit")
			return
		}
		writeMCPError(w, http.StatusBadRequest, err.Error())
		return
	}

	responses := h.server.HandleMessage(r.Context(), body, sessionID)
	if len(responses) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if len(responses) != 1 {
		writeMCPError(w, http.StatusInternalServerError, "internal error: one request produced multiple responses")
		return
	}
	if responses[0].Error == nil && isInitializeRequest(body) {
		id, err := newSessionID()
		if err != nil {
			writeMCPError(w, http.StatusInternalServerError, "failed to create MCP session id")
			return
		}
		w.Header().Set(sessionHeader, id)
	}
	writeMCPResponse(w, http.StatusOK, responses[0])
}

func setMCPHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func writeMCPResponse(w http.ResponseWriter, status int, response Response) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func writeMCPError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(httpErrorResponse{Error: message})
}

// hostAllowed protects the loopback default from DNS-rebinding requests. When
// the CLI supplies listener authorities, an exact host and (when present) port
// match is required.
func (h *httpHandler) hostAllowed(authority string) bool {
	authority = strings.TrimSpace(authority)
	if authority == "" {
		return false
	}
	host, port := splitAuthority(authority)
	if host == "" {
		return false
	}
	if len(h.allowedHosts) == 0 {
		return isLoopbackAuthority(host)
	}
	for _, allowed := range h.allowedHosts {
		allowedHost, allowedPort := splitAuthority(allowed)
		if !strings.EqualFold(host, allowedHost) {
			continue
		}
		if allowedPort == "" || port == allowedPort {
			return true
		}
		if port == "" && (allowedPort == "80" || allowedPort == "443") {
			return true
		}
	}
	return false
}

func (h *httpHandler) originAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Non-browser MCP clients usually omit Origin.
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if !strings.EqualFold(parsed.Scheme, scheme) || !strings.EqualFold(parsed.Host, r.Host) {
		return false
	}
	return h.hostAllowed(parsed.Host)
}

func (h *httpHandler) authorized(r *http.Request) bool {
	if !h.requireToken {
		return true
	}
	const prefix = "bearer "
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return false
	}
	provided := strings.TrimSpace(header[len(prefix):])
	hash := sha256.Sum256([]byte(provided))
	return subtle.ConstantTimeCompare(hash[:], h.tokenHash[:]) == 1
}

func requestHasJSONContentType(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}

// requestAcceptsJSON is deliberately generous: any MCP-compatible Accept value
// is accepted, and the handler always returns JSON rather than opening an SSE
// stream. Clients that advertise only text/event-stream still receive the final
// JSON response because a single tool result does not need streaming.
func requestAcceptsJSON(r *http.Request) bool {
	accept := strings.TrimSpace(r.Header.Get("Accept"))
	if accept == "" {
		return true
	}
	for _, part := range strings.Split(accept, ",") {
		mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil {
			continue
		}
		switch strings.ToLower(mediaType) {
		case "application/json", "text/event-stream", "application/*", "*/*":
			return true
		}
	}
	return false
}

func readMCPBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, errEmptyBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, errBodyTooLarge
		}
		return nil, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errEmptyBody
	}
	return body, nil
}

func isInitializeRequest(body []byte) bool {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Method != "initialize" {
		return false
	}
	trimmed := bytes.TrimSpace(envelope.ID)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func newSessionID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func validSessionID(id string) bool {
	if id == "" || len(id) > maxSessionIDLength {
		return false
	}
	for _, ch := range id {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
		case ch == '-', ch == '_', ch == '.':
		default:
			return false
		}
	}
	return true
}

func normalizeHosts(hosts []string) []string {
	normalized := make([]string, 0, len(hosts))
	for _, host := range hosts {
		if trimmed := strings.TrimSpace(host); trimmed != "" {
			normalized = append(normalized, trimmed)
		}
	}
	return normalized
}

func splitAuthority(authority string) (host, port string) {
	authority = strings.TrimSpace(authority)
	if host, port, err := net.SplitHostPort(authority); err == nil {
		return strings.Trim(host, "[]"), port
	}
	return strings.Trim(authority, "[]"), ""
}

func isLoopbackAuthority(host string) bool {
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
