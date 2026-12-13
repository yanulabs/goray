package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/tools"
)

type fakeReportSource struct {
	state             reportProjectState
	switchedRoot      string
	switchedWorkspace bool
	switchErr         error
}

func (f *fakeReportSource) ReportProject() (*index.Store, *cache.Cache, func()) {
	return nil, nil, func() {}
}

func (f *fakeReportSource) ReportProjectState() reportProjectState {
	return f.state
}

func (f *fakeReportSource) SwitchProject(_ context.Context, path string, workspace bool) (tools.Project, error) {
	if f.switchErr != nil {
		return tools.Project{}, f.switchErr
	}
	f.switchedRoot = path
	f.switchedWorkspace = workspace
	f.state.RootDir = path
	f.state.Workspace = workspace
	f.state.IndexState = index.StateInitializing
	return tools.Project{}, nil
}

type panickingReportSource struct {
	fakeReportSource
}

func (*panickingReportSource) ReportProject() (*index.Store, *cache.Cache, func()) {
	panic("report boom")
}

func decodeProjectState(t *testing.T, recorder *httptest.ResponseRecorder) reportProjectState {
	t.Helper()
	var state reportProjectState
	if err := json.Unmarshal(recorder.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return state
}

func TestReportProjectStateEndpoint(t *testing.T) {
	source := &fakeReportSource{state: reportProjectState{
		RootDir: "/projects/alpha", Workspace: true,
		IndexState: index.StateReady,
		Watching:   false, WatchError: "watching disabled by --no-watch",
		WatchSkipped:  []string{"/projects/alpha/private: permission denied"},
		LastRebuildAt: "2026-12-13T01:02:03Z",
		Recent: []reportRecentProject{
			{RootDir: "/projects/alpha", Workspace: true},
			{RootDir: "/projects/beta"},
		},
	}}
	handler := reportHandlerFromSource(source, slog.New(slog.DiscardHandler), reportHandlerOptions{switchEnabled: true})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/project", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	state := decodeProjectState(t, recorder)
	if state.RootDir != "/projects/alpha" || !state.SwitchEnabled || len(state.Recent) != 2 {
		t.Fatalf("state = %+v", state)
	}
	if state.Watching || state.WatchError != "watching disabled by --no-watch" ||
		state.LastRebuildAt != "2026-12-13T01:02:03Z" || len(state.WatchSkipped) != 1 {
		t.Fatalf("watch state = %+v", state)
	}
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["watching"] != false || payload["watch_error"] != "watching disabled by --no-watch" ||
		payload["last_rebuild_at"] != "2026-12-13T01:02:03Z" {
		t.Fatalf("watch payload = %v", payload)
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodHead, "/api/project", nil))
	if recorder.Code != http.StatusOK || recorder.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d body=%q", recorder.Code, recorder.Body.String())
	}
}

func TestReportHandlerRecoversFromPanic(t *testing.T) {
	var logs bytes.Buffer
	handler := reportHandlerFromSource(&panickingReportSource{}, slog.New(slog.NewTextHandler(&logs, nil)), reportHandlerOptions{})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "internal server error") {
		t.Fatalf("body = %q", recorder.Body.String())
	}
	logged := logs.String()
	for _, want := range []string{"report handler panicked", "report boom", "goroutine"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log missing %q:\n%s", want, logged)
		}
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ok\n" {
		t.Fatalf("healthy request after panic = %d %q", recorder.Code, recorder.Body.String())
	}
}

func TestReportProjectSwitchEndpoint(t *testing.T) {
	source := &fakeReportSource{state: reportProjectState{RootDir: "/projects/alpha", IndexState: index.StateReady}}
	handler := reportHandlerFromSource(source, slog.New(slog.DiscardHandler), reportHandlerOptions{switchEnabled: true})

	request := httptest.NewRequest(http.MethodPost, "/api/project/switch", strings.NewReader(`{"root_dir":"/projects/beta","workspace":true}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if source.switchedRoot != "/projects/beta" || !source.switchedWorkspace {
		t.Fatalf("switch = %q workspace=%v", source.switchedRoot, source.switchedWorkspace)
	}
	state := decodeProjectState(t, recorder)
	if state.RootDir != "/projects/beta" || state.PreviousRootDir != "/projects/alpha" {
		t.Fatalf("state = %+v", state)
	}
	if state.IndexState != index.StateInitializing || !state.SwitchEnabled {
		t.Fatalf("state = %+v", state)
	}
}

func TestReportProjectSwitchRejections(t *testing.T) {
	source := &fakeReportSource{state: reportProjectState{RootDir: "/projects/alpha"}}
	enabled := reportHandlerFromSource(source, slog.New(slog.DiscardHandler), reportHandlerOptions{switchEnabled: true})

	for _, test := range []struct {
		name        string
		handler     http.Handler
		method      string
		body        string
		contentType string
		origin      string
		want        int
	}{
		{"disabled", reportHandlerFromSource(source, slog.New(slog.DiscardHandler), reportHandlerOptions{}), http.MethodPost, `{"root_dir":"/b"}`, "application/json", "", http.StatusForbidden},
		{"cross-origin", enabled, http.MethodPost, `{"root_dir":"/b"}`, "application/json", "https://evil.example", http.StatusForbidden},
		{"wrong content type", enabled, http.MethodPost, `{"root_dir":"/b"}`, "text/plain", "", http.StatusUnsupportedMediaType},
		{"wrong method", enabled, http.MethodGet, "", "", "", http.StatusMethodNotAllowed},
		{"missing root", enabled, http.MethodPost, `{"workspace":true}`, "application/json", "", http.StatusBadRequest},
		{"unknown field", enabled, http.MethodPost, `{"root_dir":"/b","extra":1}`, "application/json", "", http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			var body *strings.Reader
			if test.body != "" {
				body = strings.NewReader(test.body)
			} else {
				body = strings.NewReader("")
			}
			request := httptest.NewRequest(test.method, "/api/project/switch", body)
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			recorder := httptest.NewRecorder()
			test.handler.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d (body=%s)", recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
	if source.switchedRoot != "" {
		t.Fatalf("rejected request switched to %q", source.switchedRoot)
	}
}

func TestReportProjectSwitchFailure(t *testing.T) {
	source := &fakeReportSource{
		state:     reportProjectState{RootDir: "/projects/alpha", IndexState: index.StateReady},
		switchErr: errors.New("invalid root"),
	}
	handler := reportHandlerFromSource(source, slog.New(slog.DiscardHandler), reportHandlerOptions{switchEnabled: true})
	request := httptest.NewRequest(http.MethodPost, "/api/project/switch", strings.NewReader(`{"root_dir":"/missing"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload.Error, "invalid root") {
		t.Fatalf("error = %q", payload.Error)
	}
}

func TestReportSwitchEnabled(t *testing.T) {
	for _, test := range []struct {
		name string
		opts serveOptions
		want bool
	}{
		{"loopback default", serveOptions{host: "127.0.0.1"}, true},
		{"localhost default", serveOptions{host: "localhost"}, true},
		{"public default", serveOptions{host: "0.0.0.0"}, false},
		{"public explicit on", serveOptions{host: "0.0.0.0", reportSwitch: true, reportSwitchSet: true}, true},
		{"loopback explicit off", serveOptions{host: "127.0.0.1", reportSwitch: false, reportSwitchSet: true}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := reportSwitchEnabled(test.opts); got != test.want {
				t.Fatalf("reportSwitchEnabled = %v, want %v", got, test.want)
			}
		})
	}
}

func TestReportSnapshotInvalidatesOnRoot(t *testing.T) {
	firstRoot, _, _ := newTestModule(t)
	secondRoot, _, _ := newTestModule(t)
	logger := slog.New(slog.DiscardHandler)

	newStore := func(root string) (*index.Store, *cache.Cache) {
		summaries, err := cache.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		store := index.NewStoreWithOptions(root, logger, index.BuildOptions{})
		store.SetBuildHook(func(idx *index.Index) error {
			return summaries.Sync(context.Background(), idx)
		})
		store.StartContext(context.Background())
		if _, err := store.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			store.WaitForBuild()
			_ = summaries.Close()
		})
		return store, summaries
	}
	firstStore, firstSummaries := newStore(firstRoot)
	secondStore, secondSummaries := newStore(secondRoot)

	snapshot := &reportSnapshot{}
	ctx := context.Background()
	_, firstETag, err := snapshot.get(ctx, firstStore, firstSummaries)
	if err != nil {
		t.Fatal(err)
	}
	_, secondETag, err := snapshot.get(ctx, secondStore, secondSummaries)
	if err != nil {
		t.Fatal(err)
	}
	if firstETag == secondETag {
		t.Fatalf("different roots share ETag %q", firstETag)
	}
}
