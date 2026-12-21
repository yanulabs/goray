package cache

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"

	modernsqlite "modernc.org/sqlite"
)

//go:embed migrations/worktree/*.sql
var worktreeMigrations embed.FS

//go:embed migrations/summary/*.sql
var summaryMigrations embed.FS

const (
	worktreeScope = "worktree"
	summaryScope  = "summary"

	// maxPoolConns bounds the shared database pool for file-backed caches.
	// WAL lets readers proceed while one writer transaction is active; SQLite
	// still allows only one writer, serialized by Cache.writeMu and SQLite's
	// immediate transaction lock.
	maxPoolConns = 4
)

// databaseError identifies the physical database behind an open or migration
// failure. Split mode attaches the summary database before any migration runs,
// so callers need this scope to quarantine the right file.
type databaseError struct {
	Database string
	Path     string
	Err      error
}

func (e *databaseError) Error() string { return e.Err.Error() }

func (e *databaseError) Unwrap() error { return e.Err }

// attachedConnector applies connection-scoped pragmas and the summaries
// attachment on every physical SQLite connection the pool opens. ATTACH is not
// inherited from one pooled connection to the next, so it must live here.
// Database-persistent settings (auto_vacuum and WAL mode) are applied once on
// the first connection so opening an additional reader while a writer holds
// its transaction never tries to take a write lock during connect.
type attachedConnector struct {
	base        driver.Connector
	workingPath string
	summaryPath string
	split       bool

	mu          sync.Mutex
	initialized bool
}

func (c *attachedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, &databaseError{Database: "working", Path: c.workingPath, Err: err}
	}
	for _, pragma := range []string{
		"PRAGMA main.busy_timeout = 5000",
		"PRAGMA main.foreign_keys = ON",
		"PRAGMA main.synchronous = NORMAL",
	} {
		if err := c.execScoped(ctx, conn, pragma, "working", c.workingPath); err != nil {
			return nil, err
		}
	}
	if c.split {
		if err := execConn(ctx, conn, "ATTACH DATABASE ? AS summaries",
			[]driver.NamedValue{{Ordinal: 1, Value: c.summaryPath}}); err != nil {
			_ = conn.Close()
			return nil, &databaseError{
				Database: "summary", Path: c.summaryPath,
				Err: fmt.Errorf("attach summary database: %w", err),
			}
		}
		for _, pragma := range []string{
			"PRAGMA summaries.busy_timeout = 5000",
			"PRAGMA summaries.foreign_keys = ON",
			"PRAGMA summaries.synchronous = NORMAL",
		} {
			if err := c.execScoped(ctx, conn, pragma, "summary", c.summaryPath); err != nil {
				return nil, err
			}
		}
	}
	if err := c.applyPersistentPragmas(ctx, conn); err != nil {
		return nil, err
	}
	return conn, nil
}

func (c *attachedConnector) execScoped(ctx context.Context, conn driver.Conn, pragma, database, path string) error {
	if err := execConn(ctx, conn, pragma, nil); err != nil {
		_ = conn.Close()
		return &databaseError{
			Database: database, Path: path,
			Err: fmt.Errorf("%s: %w", pragma, err),
		}
	}
	return nil
}

func (c *attachedConnector) applyPersistentPragmas(ctx context.Context, conn driver.Conn) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.initialized {
		return nil
	}
	for _, pragma := range []string{
		"PRAGMA main.auto_vacuum = INCREMENTAL",
		"PRAGMA main.journal_mode = WAL",
	} {
		if err := c.execScoped(ctx, conn, pragma, "working", c.workingPath); err != nil {
			return err
		}
	}
	if c.split {
		for _, pragma := range []string{
			"PRAGMA summaries.auto_vacuum = INCREMENTAL",
			"PRAGMA summaries.journal_mode = WAL",
		} {
			if err := c.execScoped(ctx, conn, pragma, "summary", c.summaryPath); err != nil {
				return err
			}
		}
	}
	c.initialized = true
	return nil
}

func (c *attachedConnector) Driver() driver.Driver { return c.base.Driver() }

func execConn(ctx context.Context, conn driver.Conn, query string, args []driver.NamedValue) error {
	if execer, ok := conn.(driver.ExecerContext); ok {
		_, err := execer.ExecContext(ctx, query, args)
		return err
	}
	stmt, err := conn.Prepare(query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	execer, ok := stmt.(driver.StmtExecContext)
	if !ok {
		return errors.New("sqlite connection does not support context-aware execution")
	}
	_, err = execer.ExecContext(ctx, args)
	return err
}

func openDB(workingPath, summaryPath string, split bool) (*sql.DB, error) {
	base, err := modernsqlite.NewConnector(sqliteConnectorDSN(workingPath))
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(&attachedConnector{
		base:        base,
		workingPath: workingPath,
		summaryPath: summaryPath,
		split:       split,
	})
	maxConns := maxPoolConns
	if isMemoryDBPath(workingPath) || (split && isMemoryDBPath(summaryPath)) {
		// In-memory databases are per connection; they must keep exactly one
		// connection so every statement sees the same database.
		maxConns = 1
	}
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxIdleTime(0)
	db.SetConnMaxLifetime(0)
	return db, nil
}

// sqliteConnectorDSN keeps the historical raw path for in-memory handles and
// selects immediate transactions for file-backed handles so concurrent
// writers wait on busy_timeout instead of failing a deferred read-to-write
// upgrade with SQLITE_BUSY_SNAPSHOT.
func sqliteConnectorDSN(path string) string {
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return path
	}
	return dbURL(path, "_txlock=immediate")
}

func isMemoryDBPath(path string) bool {
	return path == ":memory:" ||
		strings.HasPrefix(path, "file::memory:") ||
		strings.Contains(path, "mode=memory")
}

// migrate applies embedded migrations to one schema scope. Every object name
// is schema-qualified through the {{schema}} placeholder: "" for main in
// single-database mode and "summaries." for the attached summary database.
func migrate(db *sql.DB, migrations fs.FS, dir, scope, schema string) error {
	metaTable := schema + "schema_meta"
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS " + metaTable + ` (
    scope   TEXT PRIMARY KEY,
    version INTEGER NOT NULL
)`); err != nil {
		return fmt.Errorf("create %s: %w", metaTable, err)
	}

	var version int
	err := db.QueryRow("SELECT version FROM "+metaTable+" WHERE scope = ?", scope).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		version = 0
	} else if err != nil {
		return fmt.Errorf("read %s: %w", metaTable, err)
	}

	names, err := fs.Glob(migrations, dir+"/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		base := path.Base(name)
		prefix, _, ok := strings.Cut(base, "_")
		if !ok {
			continue
		}
		next, err := strconv.Atoi(prefix)
		if err != nil || next <= version {
			continue
		}
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return err
		}
		sqlText := strings.ReplaceAll(string(body), "{{schema}}", schema)
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(sqlText); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", base, err)
		}
		if _, err := tx.Exec("INSERT INTO "+metaTable+` (scope, version) VALUES (?, ?)
ON CONFLICT(scope) DO UPDATE SET version = excluded.version`, scope, next); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		version = next
	}
	return nil
}

func checkpoint(ctx context.Context, db *sql.DB, schema string) error {
	if schema == "" {
		schema = "main"
	}
	var busy, logFrames, checkpointed int
	query := "PRAGMA " + schema + ".wal_checkpoint(TRUNCATE)"
	if err := db.QueryRowContext(ctx, query).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 {
		return fmt.Errorf("sqlite %s WAL checkpoint is busy", schema)
	}
	return nil
}
