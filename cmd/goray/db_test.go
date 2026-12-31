package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	modernsqlite "modernc.org/sqlite"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
)

func TestMain(m *testing.M) {
	if path := os.Getenv("GORAY_CMD_LOCK_DB"); path != "" {
		holdCmdLock(path)
		return
	}
	os.Exit(m.Run())
}

func holdCmdLock(path string) {
	ctx := context.Background()
	// A Windows drive path needs a leading slash in a file URL:
	// C:/cache.db becomes file:///C:/cache.db.
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	dsn := (&url.URL{Scheme: "file", Path: slash, RawQuery: "mode=rw"}).String()
	connector, err := modernsqlite.NewConnector(dsn)
	if err != nil {
		os.Exit(3)
	}
	conn, err := connector.Connect(ctx)
	if err != nil {
		os.Exit(3)
	}
	defer func() { _ = conn.Close() }()
	stmt, err := conn.Prepare("BEGIN EXCLUSIVE")
	if err != nil {
		os.Exit(3)
	}
	defer func() { _ = stmt.Close() }()
	execer, ok := stmt.(driver.StmtExecContext)
	if !ok {
		os.Exit(3)
	}
	if _, err := execer.ExecContext(ctx, nil); err != nil {
		os.Exit(3)
	}
	fmt.Println("LOCKED")
	_, _ = io.ReadAll(os.Stdin)
}

func startCmdLockHolder(t *testing.T, path string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestCmdLockHelper")
	cmd.Env = append(os.Environ(), "GORAY_CMD_LOCK_DB="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		_ = cmd.Process.Kill()
		t.Fatalf("lock holder did not report LOCKED: %q (%v)", line, err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
}

func setupDBModule(t *testing.T, module string) (string, string, string) {
	t.Helper()
	isolateCLIEnv(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+module+"\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	working, summary, err := cache.ResolvePathsWithOptions(root, "", cache.PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := cache.OpenSplit(working, summary)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(context.Background(), &index.Index{RootDir: root, Summary: &index.SummaryData{}}); err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	return root, working, summary
}

func addSidecars(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.WriteFile(path+suffix, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func mustNotExist(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists: %v", path, err)
		}
	}
}

func mustExist(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s missing: %v", path, err)
		}
	}
}

func runDBCli(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runCLI(args, &stdout, &stderr, nil)
	return code, stdout.String(), stderr.String()
}

func TestDBRmTargets(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		root, working, summary := setupDBModule(t, "example.com/rmdefault")
		addSidecars(t, working, summary)
		code, out, errOut := runDBCli(t, "db", "rm", root)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		if !strings.Contains(out, "removed") || strings.Contains(out, "nothing to remove") {
			t.Fatalf("output = %q", out)
		}
		mustNotExist(t, working, working+"-wal", working+"-shm")
		mustExist(t, summary, summary+"-wal", summary+"-shm")
	})

	t.Run("summaries", func(t *testing.T) {
		root, working, summary := setupDBModule(t, "example.com/rmsummaries")
		addSidecars(t, working, summary)
		code, _, errOut := runDBCli(t, "db", "rm", "--summaries", root)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		mustNotExist(t, summary, summary+"-wal", summary+"-shm")
		mustExist(t, working, working+"-wal", working+"-shm")
	})

	t.Run("all", func(t *testing.T) {
		root, working, summary := setupDBModule(t, "example.com/rmall")
		addSidecars(t, working, summary)
		code, _, errOut := runDBCli(t, "db", "rm", "--all", root)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		mustNotExist(t, working, working+"-wal", working+"-shm", summary, summary+"-wal", summary+"-shm")
	})

	t.Run("dry-run", func(t *testing.T) {
		root, working, summary := setupDBModule(t, "example.com/rmdry")
		addSidecars(t, working)
		code, out, errOut := runDBCli(t, "db", "rm", "--dry-run", root)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		for _, part := range []string{"would remove", working, "bytes"} {
			if !strings.Contains(out, part) {
				t.Fatalf("dry-run output %q missing %q", out, part)
			}
		}
		mustExist(t, working, working+"-wal", working+"-shm", summary)
	})

	t.Run("idempotent", func(t *testing.T) {
		root, working, _ := setupDBModule(t, "example.com/rmmissing")
		if err := os.Remove(working); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := runDBCli(t, "db", "rm", root)
		if code != 0 || !strings.Contains(out, "nothing to remove") {
			t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
		}
	})

	t.Run("memory", func(t *testing.T) {
		_, _, _ = setupDBModule(t, "example.com/rmmemory")
		code, _, errOut := runDBCli(t, "db", "rm", "--db", ":memory:")
		if code != 2 || !strings.Contains(errOut, ":memory:") {
			t.Fatalf("exit %d, err %q", code, errOut)
		}
	})

	t.Run("explicit-db", func(t *testing.T) {
		root, working, summary := setupDBModule(t, "example.com/rmexplicit")
		addSidecars(t, working)
		code, out, errOut := runDBCli(t, "db", "rm", "--db", working, root)
		if code != 0 || !strings.Contains(out, "removed") {
			t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
		}
		mustNotExist(t, working, working+"-wal", working+"-shm")
		mustExist(t, summary)
	})
}

func TestDBRmExplicitWithoutModule(t *testing.T) {
	isolateCLIEnv(t)
	noModule := t.TempDir()

	dbPath := filepath.Join(t.TempDir(), "explicit.db")
	if err := os.WriteFile(dbPath, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runDBCli(t, "db", "rm", "--db", dbPath, noModule)
	if code != 0 {
		t.Fatalf("explicit DB outside a module: exit %d: %s", code, errOut)
	}
	mustNotExist(t, dbPath)

	code, _, errOut = runDBCli(t, "db", "rm", "--db", ":memory:", noModule)
	if code != 2 || !strings.Contains(errOut, ":memory:") {
		t.Fatalf(":memory: outside a module: exit %d, err %q", code, errOut)
	}
}

func TestDBRmLockProtection(t *testing.T) {
	root, working, _ := setupDBModule(t, "example.com/rmlocked")
	startCmdLockHolder(t, working)

	code, _, errOut := runDBCli(t, "db", "rm", root)
	if code != 1 || !strings.Contains(errOut, "in use by another process") {
		t.Fatalf("exit %d, err %q", code, errOut)
	}
	mustExist(t, working)

	t.Run("forced removal", func(t *testing.T) {
		code, _, errOut := runDBCli(t, "db", "rm", "--force", root)
		if runtime.GOOS == "windows" {
			// Windows refuses to unlink a file another process has open, even
			// with --force. The removal must still report a clear in-use
			// error instead of a raw sharing violation.
			if code != 1 || !strings.Contains(errOut, "in use by another process") {
				t.Fatalf("forced exit %d, err %q", code, errOut)
			}
			mustExist(t, working)
			t.Skip("Windows cannot unlink an open SQLite database")
		}
		if code != 0 {
			t.Fatalf("forced exit %d: %s", code, errOut)
		}
		mustNotExist(t, working)
	})
}

func TestDBPruneCLI(t *testing.T) {
	isolateCLIEnv(t)

	makeModule := func(module string) (root, working string) {
		root = t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+module+"\n\ngo 1.23\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		working, summary, err := cache.ResolvePathsWithOptions(root, "", cache.PathOptions{})
		if err != nil {
			t.Fatal(err)
		}
		c, err := cache.OpenSplit(working, summary)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Sync(context.Background(), &index.Index{RootDir: root, Summary: &index.SummaryData{}}); err != nil {
			_ = c.Close()
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		return root, working
	}

	_, aliveDB := makeModule("example.com/prunealive")
	orphanRoot, orphanDB := makeModule("example.com/pruneorphan")
	summaryRoot, _ := makeModule("example.com/prunesummary")
	_, summaryDB, err := cache.ResolvePathsWithOptions(summaryRoot, "", cache.PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(orphanRoot); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runDBCli(t, "db", "prune", "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "would remove") || !strings.Contains(out, orphanDB) {
		t.Fatalf("prune dry-run output = %q", out)
	}
	mustExist(t, orphanDB, aliveDB)

	code, out, errOut = runDBCli(t, "db", "prune")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, orphanDB) || !strings.Contains(out, "reclaimed bytes:") {
		t.Fatalf("prune output = %q", out)
	}
	mustNotExist(t, orphanDB)
	mustExist(t, aliveDB, summaryDB)
}

func seedSummaryRow(t *testing.T, path, hash string, accessed time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	stamp := accessed.UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`
INSERT INTO summary_cache
    (content_hash, prompt_version, self_hash, dep_hash, kind, model_id, summary_json, created_at, last_accessed_at)
VALUES (?, ?, '', '', 'func', 'test', '{"intent":"cli"}', ?, ?)`,
		hash, cache.PromptVersion, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func countSummaryRows(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM summary_cache").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

const cliTransferModule = "example.com/clitransfer"

func writeCLITransferModule(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+cliTransferModule+"\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := `package a

func Work() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`
	if err := os.WriteFile(filepath.Join(root, "a", "a.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func seedCLITransferSummary(t *testing.T, root string) {
	t.Helper()
	working, summary, err := cache.ResolvePathsWithOptions(root, "", cache.PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.OpenSplit(working, summary)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := "sym:" + cliTransferModule + "/a.Work"
	ctx := context.Background()
	sc, err := store.SummaryContext(ctx, id, idx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"intent": "cli transfer", "side_effects": []string{"none"}, "invariants": []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	results, err := store.UpsertSummaries(ctx, []cache.SummaryInput{{
		SymbolID: id, Summary: raw,
		ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
		ModelID: "cli-test",
	}})
	if err != nil || len(results) != 1 || results[0].Status != "updated" {
		t.Fatalf("seed summary = %+v (%v)", results, err)
	}
}

func decodeImportSummary(t *testing.T, out string) (cache.ImportSummary, bool) {
	t.Helper()
	var payload struct {
		cache.ImportSummary
		File string `json:"file"`
		All  bool   `json:"all"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("decode import output: %v\n%s", err, out)
	}
	return payload.ImportSummary, payload.All
}

func TestDBExportImportSummariesCLI(t *testing.T) {
	isolateCLIEnv(t)
	root := writeCLITransferModule(t)
	if code, _, errOut := runDBCli(t, "index", root); code != 0 {
		t.Fatalf("index exit %d: %s", code, errOut)
	}
	seedCLITransferSummary(t, root)

	exportPath := filepath.Join(t.TempDir(), "summaries.jsonl")
	code, out, errOut := runDBCli(t, "db", "export-summaries", root, "-o", exportPath)
	if code != 0 {
		t.Fatalf("export exit %d: %s", code, errOut)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("export -o wrote to stdout: %q", out)
	}
	data, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"symbol_id":"sym:`+cliTransferModule+`/a.Work"`) {
		t.Fatalf("export missing canonical ID:\n%s", data)
	}
	for _, key := range []string{`"content_hash"`, `"self_hash"`, `"dep_hash"`, `"kind"`, `"prompt_version"`, `"model_id"`, `"summary"`} {
		if !strings.Contains(string(data), key) {
			t.Fatalf("export missing %s:\n%s", key, data)
		}
	}
	if strings.Contains(string(data), "created_at") || strings.Contains(string(data), "last_accessed_at") {
		t.Fatalf("export contains timestamps:\n%s", data)
	}
	code, stdout, errOut := runDBCli(t, "db", "export-summaries", root)
	if code != 0 {
		t.Fatalf("stdout export exit %d: %s", code, errOut)
	}
	if !bytes.Equal([]byte(stdout), data) {
		t.Fatalf("stdout export differs from -o export:\n-- stdout --\n%s\n-- file --\n%s", stdout, data)
	}

	// Move to a clean cache root, rebuild the working tree, then import.
	isolateCLIEnv(t)
	if code, _, errOut := runDBCli(t, "index", root); code != 0 {
		t.Fatalf("reindex exit %d: %s", code, errOut)
	}
	t.Chdir(root)
	code, out, errOut = runDBCli(t, "db", "import-summaries", exportPath)
	if code != 0 {
		t.Fatalf("import exit %d: %s\n%s", code, errOut, out)
	}
	summary, _ := decodeImportSummary(t, out)
	if summary.Total != 1 || summary.Inserted != 1 || summary.Failed != 0 || summary.Skipped != 0 {
		t.Fatalf("import summary = %+v", summary)
	}

	code, out, errOut = runDBCli(t, "db", "info", root)
	if code != 0 {
		t.Fatalf("info exit %d: %s", code, errOut)
	}
	var stats cache.Stats
	if err := json.Unmarshal([]byte(out), &stats); err != nil {
		t.Fatalf("decode info: %v\n%s", err, out)
	}
	if stats.CachedSummaries != 1 || stats.SummaryStates["synced"] != 1 {
		t.Fatalf("info after import = cached %d states %+v", stats.CachedSummaries, stats.SummaryStates)
	}

	working, summaryPath, err := cache.ResolvePathsWithOptions(root, "", cache.PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.OpenSplit(working, summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	allCached, err := store.LookupAll(context.Background())
	cached := allCached["sym:"+cliTransferModule+"/a.Work"]
	_ = store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if cached.State != cache.StateSynced || cached.ModelID != "cli-test" || !strings.Contains(string(cached.Summary), "cli transfer") {
		t.Fatalf("imported lookup = %+v", cached)
	}

	code, out, errOut = runDBCli(t, "db", "import-summaries", exportPath)
	if code != 0 {
		t.Fatalf("repeat import exit %d: %s", code, errOut)
	}
	again, _ := decodeImportSummary(t, out)
	if again.Inserted != 0 || again.Unchanged != 1 {
		t.Fatalf("repeat import summary = %+v", again)
	}
}

func TestDBImportSummariesReportsInvalidLinesCLI(t *testing.T) {
	isolateCLIEnv(t)
	root := writeCLITransferModule(t)
	if code, _, errOut := runDBCli(t, "index", root); code != 0 {
		t.Fatalf("index exit %d: %s", code, errOut)
	}
	seedCLITransferSummary(t, root)
	exportPath := filepath.Join(t.TempDir(), "summaries.jsonl")
	if code, _, errOut := runDBCli(t, "db", "export-summaries", root, "-o", exportPath); code != 0 {
		t.Fatalf("export exit %d: %s", code, errOut)
	}
	data, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.TrimSpace(string(data))

	isolateCLIEnv(t)
	if code, _, errOut := runDBCli(t, "index", root); code != 0 {
		t.Fatalf("reindex exit %d: %s", code, errOut)
	}
	t.Chdir(root)
	mixedPath := filepath.Join(t.TempDir(), "mixed.jsonl")
	if err := os.WriteFile(mixedPath, []byte(valid+"\nnot-json\n{\"symbol_id\":\"missing\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runDBCli(t, "db", "import-summaries", mixedPath)
	if code != 0 {
		t.Fatalf("mixed import exit %d: %s", code, errOut)
	}
	summary, _ := decodeImportSummary(t, out)
	if summary.Total != 3 || summary.Inserted != 1 || summary.Failed != 2 || summary.Skipped != 0 {
		t.Fatalf("mixed import summary = %+v", summary)
	}

	badPath := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(badPath, []byte("not-json\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runDBCli(t, "db", "import-summaries", badPath)
	if code != 1 || !strings.Contains(errOut, "all 2 summary records failed validation") {
		t.Fatalf("all-invalid import exit %d, out %q, err %q", code, out, errOut)
	}

	emptyPath := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runDBCli(t, "db", "import-summaries", emptyPath)
	if code != 1 || !strings.Contains(errOut, "no summary records found") {
		t.Fatalf("empty import exit %d, err %q", code, errOut)
	}

	code, _, errOut = runDBCli(t, "db", "import-summaries", filepath.Join(t.TempDir(), "missing.jsonl"))
	if code != 1 || !strings.Contains(errOut, "open summary import") {
		t.Fatalf("missing file import exit %d, err %q", code, errOut)
	}
}

func TestDBSummaryTransferExplicitDB(t *testing.T) {
	isolateCLIEnv(t)
	root := writeCLITransferModule(t)
	dbPath := filepath.Join(t.TempDir(), "explicit.db")
	if code, _, errOut := runDBCli(t, "index", root, "--db", dbPath); code != 0 {
		t.Fatalf("index exit %d: %s", code, errOut)
	}
	store, err := cache.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	id := "sym:" + cliTransferModule + "/a.Work"
	ctx := context.Background()
	sc, err := store.SummaryContext(ctx, id, idx)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"intent": "explicit db", "side_effects": []string{"none"}, "invariants": []string{},
	})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	results, err := store.UpsertSummaries(ctx, []cache.SummaryInput{{
		SymbolID: id, Summary: raw,
		ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
	}})
	if err != nil || results[0].Status != "updated" {
		_ = store.Close()
		t.Fatalf("explicit upsert = %+v (%v)", results, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	exportPath := filepath.Join(t.TempDir(), "explicit.jsonl")
	code, _, errOut := runDBCli(t, "db", "export-summaries", "--db", dbPath, "-o", exportPath)
	if code != 0 {
		t.Fatalf("explicit export exit %d: %s", code, errOut)
	}
	data, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"model_id":""`) || !strings.Contains(string(data), "explicit db") {
		t.Fatalf("explicit export = %s", data)
	}

	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	if code, _, errOut := runDBCli(t, "index", root, "--db", freshPath); code != 0 {
		t.Fatalf("fresh index exit %d: %s", code, errOut)
	}
	code, out, errOut := runDBCli(t, "db", "import-summaries", exportPath, "--db", freshPath)
	if code != 0 {
		t.Fatalf("explicit import exit %d: %s\n%s", code, errOut, out)
	}
	summary, _ := decodeImportSummary(t, out)
	if summary.Inserted != 1 || summary.Failed != 0 {
		t.Fatalf("explicit import summary = %+v", summary)
	}

	code, _, errOut = runDBCli(t, "db", "export-summaries", "--db", ":memory:", "-o", exportPath)
	if code != 2 || !strings.Contains(errOut, ":memory:") {
		t.Fatalf(":memory: export exit %d, err %q", code, errOut)
	}
}

func TestDBSubcommandFlagApplicability(t *testing.T) {
	isolateCLIEnv(t)
	rejected := []struct {
		name string
		args []string
	}{
		{"prune rejects summaries", []string{"db", "prune", "--summaries"}},
		{"prune rejects ttl", []string{"db", "prune", "--ttl", "1h"}},
		{"prune rejects db", []string{"db", "prune", "--db", "/tmp/x.db"}},
		{"path rejects dry-run", []string{"db", "path", "--dry-run"}},
		{"path rejects force", []string{"db", "path", "--force"}},
		{"info rejects summaries", []string{"db", "info", "--summaries"}},
		{"info rejects ttl", []string{"db", "info", "--ttl", "1h"}},
		{"gc rejects out", []string{"db", "gc", "--out", "x.jsonl"}},
		{"rm rejects ttl", []string{"db", "rm", "--ttl", "1h"}},
		{"export rejects all", []string{"db", "export-summaries", "--all"}},
		{"import rejects force", []string{"db", "import-summaries", "file.jsonl", "--force"}},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runDBCli(t, tc.args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, "unknown flag") {
				t.Fatalf("%v: code=%d stdout=%q stderr=%q", tc.args, code, stdout, stderr)
			}
		})
	}

	applicable := [][]string{
		{"info", ".", "--db", "x.db", "--tags", "integration", "--goos", "linux", "--goarch", "amd64", "--workspace"},
		{"path", ".", "--summaries", "--goos", "linux"},
		{"rm", ".", "--summaries", "--all", "--dry-run", "--force", "--workspace"},
		{"prune", "--dry-run", "--force"},
		{"gc", ".", "--dry-run", "--ttl", "1h", "--capacity", "10", "--db", "x.db"},
		{"export-summaries", ".", "-o", "out.jsonl", "--out", "out.jsonl", "--tags", "integration"},
		{"import-summaries", "file.jsonl", ".", "--all", "--goos", "linux"},
	}
	for _, args := range applicable {
		if _, err := parseDBArgs(args); err != nil {
			t.Fatalf("parseDBArgs(%v): %v", args, err)
		}
	}
}

func TestDBImportSummariesOptionalPath(t *testing.T) {
	isolateCLIEnv(t)
	root := writeCLITransferModule(t)
	if code, _, errOut := runDBCli(t, "index", root); code != 0 {
		t.Fatalf("index exit %d: %s", code, errOut)
	}
	seedCLITransferSummary(t, root)

	exportPath := filepath.Join(t.TempDir(), "summaries.jsonl")
	if code, _, errOut := runDBCli(t, "db", "export-summaries", root, "-o", exportPath); code != 0 {
		t.Fatalf("export exit %d: %s", code, errOut)
	}

	isolateCLIEnv(t)
	if code, _, errOut := runDBCli(t, "index", root); code != 0 {
		t.Fatalf("reindex exit %d: %s", code, errOut)
	}
	outside := t.TempDir()
	t.Chdir(outside)
	code, out, errOut := runDBCli(t, "db", "import-summaries", exportPath, root)
	if code != 0 {
		t.Fatalf("import with path from outside repo exit %d: %s\n%s", code, errOut, out)
	}
	summary, _ := decodeImportSummary(t, out)
	if summary.Total != 1 || summary.Inserted != 1 || summary.Failed != 0 || summary.Skipped != 0 {
		t.Fatalf("import summary = %+v", summary)
	}

	if code, _, _ := runDBCli(t, "db", "import-summaries", exportPath, root, "extra"); code != 2 {
		t.Fatalf("import with extra positional exit = %d, want 2", code)
	}
}

func TestDBGCCLI(t *testing.T) {
	t.Setenv("GORAY_SUMMARY_TTL", "")
	t.Setenv("GORAY_SUMMARY_CAPACITY", "")
	root, _, summary := setupDBModule(t, "example.com/gccli")
	seedSummaryRow(t, summary, "hash-old", time.Now().Add(-48*time.Hour))
	seedSummaryRow(t, summary, "hash-new", time.Now())

	code, out, errOut := runDBCli(t, "db", "gc", "--dry-run", "--ttl", "1h", root)
	if code != 0 {
		t.Fatalf("gc dry-run exit %d: %s", code, errOut)
	}
	var dry struct {
		DryRun           bool            `json:"dry_run"`
		TTLSeconds       int64           `json:"ttl_seconds"`
		RemovedSummaries int             `json:"removed_summaries"`
		DBPath           string          `json:"db_path"`
		SummaryDBPath    string          `json:"summary_db_path"`
		Entries          []cache.GCEntry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(out), &dry); err != nil {
		t.Fatalf("decode gc output: %v\n%s", err, out)
	}
	if !dry.DryRun || dry.TTLSeconds != 3600 || dry.RemovedSummaries != 1 || len(dry.Entries) != 1 {
		t.Fatalf("gc dry-run payload = %+v", dry)
	}
	if dry.Entries[0].ContentHash != "hash-old" || dry.SummaryDBPath != summary {
		t.Fatalf("gc dry-run entry = %+v (summary path %q)", dry.Entries[0], dry.SummaryDBPath)
	}
	if count := countSummaryRows(t, summary); count != 2 {
		t.Fatalf("dry run changed summary rows: %d", count)
	}

	code, out, errOut = runDBCli(t, "db", "gc", "--ttl", "1h", root)
	if code != 0 {
		t.Fatalf("gc exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, `"removed_summaries": 1`) {
		t.Fatalf("gc output = %q", out)
	}
	if count := countSummaryRows(t, summary); count != 1 {
		t.Fatalf("summary rows after gc = %d", count)
	}

	code, out, errOut = runDBCli(t, "db", "info", root)
	if code != 0 {
		t.Fatalf("db info exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, `"last_gc"`) || !strings.Contains(out, `"removed_summaries": 1`) {
		t.Fatalf("db info missing last_gc: %s", out)
	}

	// "never" disables TTL eviction even for old unreferenced rows.
	seedSummaryRow(t, summary, "hash-older", time.Now().Add(-365*24*time.Hour))
	code, out, errOut = runDBCli(t, "db", "gc", "--ttl", "never", root)
	if code != 0 {
		t.Fatalf("gc never exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, `"ttl_seconds": 0`) || !strings.Contains(out, `"removed_summaries": 0`) {
		t.Fatalf("gc never output = %q", out)
	}
	if count := countSummaryRows(t, summary); count != 2 {
		t.Fatalf("ttl=never removed rows: %d", count)
	}

	// The environment variable has the same effect when no flag is present.
	t.Setenv("GORAY_SUMMARY_TTL", "never")
	code, out, errOut = runDBCli(t, "db", "gc", root)
	if code != 0 || !strings.Contains(out, `"ttl_seconds": 0`) {
		t.Fatalf("gc env never exit %d: %s\n%s", code, errOut, out)
	}
	t.Setenv("GORAY_SUMMARY_TTL", "")

	code, _, errOut = runDBCli(t, "db", "gc", "--ttl", "bogus", root)
	if code != 2 || !strings.Contains(errOut, "invalid summary TTL") {
		t.Fatalf("invalid ttl exit %d: %s", code, errOut)
	}
	code, _, errOut = runDBCli(t, "db", "gc", "--capacity", "-1", root)
	if code != 2 || !strings.Contains(errOut, "invalid summary capacity") {
		t.Fatalf("invalid capacity exit %d: %s", code, errOut)
	}
}
