package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCorruptFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertQuarantined(t *testing.T, c *Cache, database, path string) QuarantineEvent {
	t.Helper()
	events := c.Quarantined()
	if len(events) != 1 {
		t.Fatalf("quarantine events = %+v, want one", events)
	}
	event := events[0]
	if event.Database != database || event.Path != path {
		t.Fatalf("quarantine event = %+v, want database=%s path=%s", event, database, path)
	}
	if event.QuarantinedPath == "" || !strings.Contains(filepath.Base(event.QuarantinedPath), ".corrupt-") {
		t.Fatalf("quarantine target = %q", event.QuarantinedPath)
	}
	if _, err := os.Stat(event.QuarantinedPath); err != nil {
		t.Fatalf("quarantined file missing: %v", err)
	}
	if !strings.Contains(event.Reason, "not a database") &&
		!strings.Contains(event.Reason, "malformed") {
		t.Fatalf("quarantine reason = %q", event.Reason)
	}
	return event
}

func assertCacheUsable(t *testing.T, c *Cache) {
	t.Helper()
	var version int
	if err := c.db.QueryRow("SELECT COUNT(*) FROM schema_meta").Scan(&version); err != nil {
		t.Fatalf("recovered cache is not usable: %v", err)
	}
}

func TestOpenQuarantinesCorruptWorkingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	writeCorruptFile(t, path, "this is definitely not sqlite")

	c, err := Open(path)
	if err != nil {
		t.Fatalf("Open recovered cache: %v", err)
	}
	defer func() { _ = c.Close() }()
	assertCacheUsable(t, c)
	event := assertQuarantined(t, c, "working", path)
	body, err := os.ReadFile(event.QuarantinedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "this is definitely not sqlite" {
		t.Fatalf("quarantined contents = %q", body)
	}
	if !strings.Contains(event.Warning(), "working cache") {
		t.Fatalf("warning = %q", event.Warning())
	}
}

func TestOpenQuarantinesCorruptSummaryDatabaseInSplitMode(t *testing.T) {
	dir := t.TempDir()
	workingPath := filepath.Join(dir, "working.db")
	summaryPath := filepath.Join(dir, "summary.db")
	writeCorruptFile(t, summaryPath, "garbage summary database")

	c, err := OpenSplit(workingPath, summaryPath)
	if err != nil {
		t.Fatalf("OpenSplit recovered summary cache: %v", err)
	}
	defer func() { _ = c.Close() }()
	assertCacheUsable(t, c)
	event := assertQuarantined(t, c, "summary", summaryPath)
	if !strings.Contains(event.Warning(), "Saved summaries") {
		t.Fatalf("summary warning = %q", event.Warning())
	}
	if _, err := os.Stat(workingPath); err != nil {
		t.Fatalf("working database was not created: %v", err)
	}
}

func TestOpenQuarantinesCorruptWorkingDatabaseInSplitMode(t *testing.T) {
	dir := t.TempDir()
	workingPath := filepath.Join(dir, "working.db")
	summaryPath := filepath.Join(dir, "summary.db")
	writeCorruptFile(t, workingPath, "garbage working database")

	c, err := OpenSplit(workingPath, summaryPath)
	if err != nil {
		t.Fatalf("OpenSplit recovered working cache: %v", err)
	}
	defer func() { _ = c.Close() }()
	assertCacheUsable(t, c)
	assertQuarantined(t, c, "working", workingPath)
	if _, err := os.Stat(summaryPath); err != nil {
		t.Fatalf("summary database was not created: %v", err)
	}
}

func TestOpenQuarantinesBothCorruptDatabases(t *testing.T) {
	dir := t.TempDir()
	workingPath := filepath.Join(dir, "working.db")
	summaryPath := filepath.Join(dir, "summary.db")
	writeCorruptFile(t, workingPath, "garbage working")
	writeCorruptFile(t, summaryPath, "garbage summary")

	c, err := OpenSplit(workingPath, summaryPath)
	if err != nil {
		t.Fatalf("OpenSplit recovered both databases: %v", err)
	}
	defer func() { _ = c.Close() }()
	assertCacheUsable(t, c)
	events := c.Quarantined()
	if len(events) != 2 {
		t.Fatalf("quarantine events = %+v, want two", events)
	}
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.Database] = true
	}
	if !seen["working"] || !seen["summary"] {
		t.Fatalf("quarantine scopes = %+v", events)
	}
}

func TestQuarantineMovesSidecars(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	writeCorruptFile(t, path, "garbage")
	writeCorruptFile(t, path+"-wal", "stale wal")
	writeCorruptFile(t, path+"-shm", "stale shm")

	event, err := quarantineDatabase(path, "working", "file is not a database")
	if err != nil {
		t.Fatal(err)
	}
	for suffix, want := range map[string]string{"-wal": "stale wal", "-shm": "stale shm"} {
		body, err := os.ReadFile(event.QuarantinedPath + suffix)
		if err != nil {
			t.Fatalf("sidecar %s: %v", suffix, err)
		}
		if string(body) != want {
			t.Fatalf("sidecar %s contents = %q", suffix, body)
		}
		if _, err := os.Stat(path + suffix); !os.IsNotExist(err) {
			t.Fatalf("sidecar %s still next to the live database", suffix)
		}
	}
}

func TestOpenDoesNotQuarantineHealthyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	c, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if events := c.Quarantined(); len(events) != 0 {
		t.Fatalf("unexpected quarantine events: %+v", events)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if events := reopened.Quarantined(); len(events) != 0 {
		t.Fatalf("healthy reopen quarantined: %+v", events)
	}
}

func TestIsCorruptDBError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "not a database", err: errors.New("file is not a database (26)"), want: true},
		{name: "malformed", err: fmt.Errorf("wrapped: %w", errors.New("database disk image is malformed (11)")), want: true},
		{name: "corrupt", err: errors.New("database is corrupt"), want: true},
		{name: "locked", err: errors.New("database is locked (5)"), want: false},
		{name: "readonly", err: errors.New("attempt to write a readonly database"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCorruptDBError(tc.err); got != tc.want {
				t.Fatalf("isCorruptDBError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
