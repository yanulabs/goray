package index

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestExternalInterfaceDispatch records dispatch edges (and references) for
// calls through an out-of-module interface such as net/http.Handler: the
// concrete in-module implementation is reachable from callers and tests even
// though its static receiver type at the call site is the stdlib interface.
func TestExternalInterfaceDispatch(t *testing.T) {
	root := t.TempDir()
	writeTagModule(t, root, "example.com/extiface", map[string]string{
		"handler/handler.go": `package handler

import "net/http"

type Handler struct{}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {}

type Service struct{}

func Call(h http.Handler) { h.ServeHTTP(nil, nil) }

func Direct() {
	var h http.Handler = &Handler{}
	h.ServeHTTP(nil, nil)
}

func Unused(h http.Handler) { h.ServeHTTP(nil, nil) }
`,
		"handler/handler_test.go": `package handler

import "testing"

func TestCall(t *testing.T) { Call(&Handler{}) }
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var serveID, callID, directID string
	for id, sym := range idx.Symbols {
		if sym.Name != "ServeHTTP" {
			continue
		}
		serveID = id
	}
	for id, sym := range idx.Symbols {
		switch sym.Name {
		case "Call":
			callID = id
		case "Direct":
			directID = id
		}
	}
	if serveID == "" || callID == "" || directID == "" {
		t.Fatalf("fixture symbols not indexed: serve=%q call=%q direct=%q", serveID, callID, directID)
	}

	for _, callerID := range []string{callID, directID} {
		if !slices.Contains(idx.Callers[serveID], callerID) {
			t.Fatalf("external dispatch missing from callers of %s: %v", serveID, idx.Callers[serveID])
		}
		edge, ok := idx.CallEdgeKinds[callerID+"\x00"+serveID]
		if !ok || edge.Kind != "interface_dispatch" || edge.Via != "net/http.Handler" {
			t.Fatalf("edge %s -> %s = %+v, ok=%v; want interface_dispatch via net/http.Handler", callerID, serveID, edge, ok)
		}
	}

	refs := idx.XRefs[serveID]
	foundCallRef := false
	for _, ref := range refs {
		if ref.FromFuncID == callID && strings.HasSuffix(ref.File, "handler/handler.go") && ref.Line > 0 {
			foundCallRef = true
		}
	}
	if !foundCallRef {
		t.Fatalf("references to %s = %+v, want call-site ref from %s", serveID, refs, callID)
	}

	if !idx.TestCovered[serveID] {
		t.Fatalf("ServeHTTP not test-covered; callees=%v xrefs=%+v", idx.Callees[callID], refs)
	}
	tests, _ := idx.ReachingTestsWithPaths(serveID, 0)
	foundTest := false
	for _, reach := range tests {
		if reach.Name == "TestCall" {
			foundTest = true
		}
	}
	if !foundTest {
		t.Fatalf("reaching tests = %+v, want TestCall", tests)
	}
}
