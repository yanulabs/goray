package cache

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func syncPinnedRoot(t *testing.T, dbPath, dir string, files map[string]string) (*index.Index, int) {
	t.Helper()
	writeCacheModule(t, dir, files)
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := OpenForRoot(dbPath, idx.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(context.Background(), idx); err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	stats, err := c.Stats(context.Background())
	if err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	count := stats.Tables["working_symbols"]
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	return idx, count
}

func TestPinnedDatabaseKeepsWorkingSnapshotsPerRoot(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pinned.db")
	dirA := t.TempDir()
	dirB := t.TempDir()

	idxA, countA := syncPinnedRoot(t, dbPath, dirA, map[string]string{
		"a/a.go": "package a\n\nfunc Alpha() int { return 1 }\n",
	})
	idxB, countB := syncPinnedRoot(t, dbPath, dirB, map[string]string{
		"b/b.go": "package b\n\nfunc Beta() int { return 2 }\n",
	})
	if countA == 0 || countB == 0 {
		t.Fatalf("root counts = %d, %d", countA, countB)
	}

	aggregate, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := aggregate.Stats(context.Background())
	closeErr := aggregate.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if got := stats.Tables["working_symbols"]; got != countA+countB {
		t.Fatalf("aggregate working symbols = %d, want %d", got, countA+countB)
	}

	alphaID := "sym:" + testModule + "/a.Alpha"
	betaID := "sym:" + testModule + "/b.Beta"
	for _, test := range []struct {
		root   string
		want   int
		ownID  string
		missID string
	}{
		{idxA.RootDir, countA, alphaID, betaID},
		{idxB.RootDir, countB, betaID, alphaID},
	} {
		c, err := OpenForRoot(dbPath, test.root)
		if err != nil {
			t.Fatal(err)
		}
		stats, err := c.Stats(context.Background())
		if err != nil {
			_ = c.Close()
			t.Fatal(err)
		}
		if got := stats.Tables["working_symbols"]; got != test.want {
			t.Fatalf("root %q working symbols = %d, want %d", test.root, got, test.want)
		}
		if _, err := c.stateOfForTest(context.Background(), test.ownID); err != nil {
			t.Fatalf("root %q missing own symbol: %v", test.root, err)
		}
		if _, err := c.stateOfForTest(context.Background(), test.missID); err == nil {
			t.Fatalf("root %q can see another root's symbol", test.root)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCacheRejectsSyncForDifferentRoot(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pinned.db")
	dirA := t.TempDir()
	dirB := t.TempDir()
	writeCacheModule(t, dirA, map[string]string{"a/a.go": "package a\n"})
	writeCacheModule(t, dirB, map[string]string{"b/b.go": "package b\n"})
	idxA, err := index.BuildWithOptionsContext(context.Background(), dirA, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	idxB, err := index.BuildWithOptionsContext(context.Background(), dirB, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}

	c, err := OpenForRoot(dbPath, idxA.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Sync(context.Background(), idxA); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(context.Background(), idxB); err == nil || !strings.Contains(err.Error(), "cannot sync") {
		t.Fatalf("Sync error = %v", err)
	}
}

func TestLegacyWorkingTablesMigrateToRootScope(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	root := filepath.Join(t.TempDir(), "Legacy Repo")

	db, err := openDB(dbPath, dbPath, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"migrations/worktree/001_init.sql",
		"migrations/worktree/002_meta.sql",
	} {
		body, err := worktreeMigrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(strings.ReplaceAll(string(body), "{{schema}}", "")); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`CREATE TABLE schema_meta (scope TEXT PRIMARY KEY, version INTEGER NOT NULL)`,
		`INSERT INTO schema_meta (scope, version) VALUES ('worktree', 2)`,
		`INSERT INTO working_symbols (
			id, parent_id, kind, module_name, pkg_path, file_path,
			start_line, end_line, loc, complexity, fan_in,
			is_exported, is_dead, is_eligible,
			sig_hash, self_hash, dep_hash, content_hash, updated_gen
		) VALUES ('sym:example.com/legacy.Alpha', '', 'func', 'legacy', 'example.com/legacy', 'legacy.go',
			1, 1, 1, 1, 0, 1, 0, 1, 'sig', 'self', 'dep', 'content', 1)`,
		`INSERT INTO working_edges (src_id, dst_id, kind) VALUES ('sym:example.com/legacy.Alpha', 'sym:example.com/legacy.Beta', 'calls')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO cache_meta (key, value) VALUES ('canonical_root', ?)`, root); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	c, err := OpenForRoot(dbPath, root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var migratedRoot string
	if err := c.db.QueryRow("SELECT canonical_root FROM working_symbols").Scan(&migratedRoot); err != nil {
		t.Fatal(err)
	}
	if migratedRoot != root {
		t.Fatalf("canonical_root = %q, want %q", migratedRoot, root)
	}
	stats, err := c.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tables["working_symbols"] != 1 || stats.Tables["working_edges"] != 1 {
		t.Fatalf("migrated stats = %+v", stats.Tables)
	}
	if stats.SchemaVersion != 4 {
		t.Fatalf("schema version = %d", stats.SchemaVersion)
	}
}
