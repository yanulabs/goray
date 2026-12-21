// Package cache persists the working index and content-addressed LLM summaries.
package cache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// PromptVersion identifies the summary contract used for cache keys. Bump it
	// only when hashing or previously valid semantics change; additive schema
	// evolution (new enum values or optional fields) keeps existing summaries
	// valid and does not require a bump. v2 switched canonical signature hashes
	// to per-type structural digests. v3 adds behavior effect fingerprints to
	// callee dependency hashes and hashes interface dispatch edges by interface
	// method signature instead of expanded implementations.
	PromptVersion = "v3"
	touchInterval = 30 * time.Second
	gcInterval    = time.Hour
)

// Cache owns SQLite working state and the content-addressed summary cache. In
// split mode the working tables live in main and the summary tables live in an
// attached database named summaries.
type Cache struct {
	db            *sql.DB
	path          string
	summaryPath   string
	summarySchema string
	split         bool

	// writeMu serializes write transactions in this process while WAL readers
	// use the connection pool concurrently. SQLite still enforces its single
	// writer lock across processes via busy_timeout and immediate transactions.
	writeMu sync.Mutex

	rootMu sync.RWMutex
	root   string

	touchMu sync.Mutex
	touches map[touchKey]time.Time

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error

	gcMu         sync.Mutex
	lastGC       time.Time
	gcOptions    GCOptions
	gcConfigured bool

	generation atomic.Uint64
	sqlQueries atomic.Uint64

	quarantined []QuarantineEvent
}

// Generation increments whenever stored summaries or working rows change.
// Read-side caches use it to invalidate derived payloads.
func (c *Cache) Generation() uint64 { return c.generation.Load() }

type touchKey struct {
	contentHash   string
	promptVersion string
}

// Open configures a single SQLite database containing every table. Working
// tables are not scoped until the first Sync binds the database to a root.
func Open(path string) (*Cache, error) {
	return open(path, path, false, "")
}

// OpenForRoot configures a single SQLite database containing every table and
// scopes working tables to canonicalRoot. Summary tables are shared across
// roots, and working rows for other roots are preserved.
func OpenForRoot(path, canonicalRoot string) (*Cache, error) {
	return open(path, path, false, canonicalRoot)
}

// OpenSplit configures split storage: working tables in workingPath and summary
// tables in summaryPath. Equal paths fall back to single-database mode.
func OpenSplit(workingPath, summaryPath string) (*Cache, error) {
	if workingPath == summaryPath {
		return Open(workingPath)
	}
	return open(workingPath, summaryPath, true, "")
}

// OpenSplitForRoot is OpenSplit with working state scoped to canonicalRoot.
// Equal paths fall back to single-database mode, where the pinned file keeps a
// separate working snapshot per canonical root.
func OpenSplitForRoot(workingPath, summaryPath, canonicalRoot string) (*Cache, error) {
	if workingPath == summaryPath {
		return OpenForRoot(workingPath, canonicalRoot)
	}
	return open(workingPath, summaryPath, true, canonicalRoot)
}

func open(workingPath, summaryPath string, split bool, root string) (*Cache, error) {
	for _, path := range []string{workingPath, summaryPath} {
		if path != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return nil, err
			}
		}
	}

	var quarantined []QuarantineEvent
	for attempt := 0; attempt < 3; attempt++ {
		db, err := openDB(workingPath, summaryPath, split)
		if err != nil {
			return nil, openFailure("working", workingPath, err)
		}
		if err := migrateDatabases(db, workingPath, summaryPath, split); err != nil {
			_ = db.Close()
			var scoped *databaseError
			if isCorruptDBError(err) && errors.As(err, &scoped) && attempt < 2 {
				event, quarantineErr := quarantineDatabase(scoped.Path, scoped.Database, err.Error())
				if quarantineErr != nil {
					return nil, fmt.Errorf("recover %s database: %w", scoped.Database, quarantineErr)
				}
				quarantined = append(quarantined, event)
				continue
			}
			database, path := "working", workingPath
			if errors.As(err, &scoped) {
				database, path = scoped.Database, scoped.Path
			}
			return nil, openFailure(database, path, err)
		}

		c := &Cache{
			db:            db,
			path:          workingPath,
			summaryPath:   summaryPath,
			summarySchema: summarySchemaFor(split),
			split:         split,
			root:          root,
			touches:       map[touchKey]time.Time{},
			stop:          make(chan struct{}),
			done:          make(chan struct{}),
			gcOptions: GCOptions{
				TTL:      DefaultSummaryTTL,
				Capacity: DefaultSummaryCapacity,
			},
			quarantined: quarantined,
		}
		go c.touchLoop()
		return c, nil
	}
	return nil, openFailure("working", workingPath, errors.New("cache database could not be recovered"))
}

// migrateDatabases applies both schema scopes in order. Errors carry the
// physical database so corrupt-file recovery can quarantine the right file.
func migrateDatabases(db *sql.DB, workingPath, summaryPath string, split bool) error {
	if err := migrate(db, worktreeMigrations, "migrations/worktree", worktreeScope, ""); err != nil {
		return scopeDatabaseError(err, "working", workingPath)
	}
	summaryDatabase := "summary"
	if !split {
		// Single-database mode keeps working and summary tables in one file.
		summaryDatabase = "working"
	}
	if err := migrate(db, summaryMigrations, "migrations/summary", summaryScope, summarySchemaFor(split)); err != nil {
		return scopeDatabaseError(err, summaryDatabase, summaryPath)
	}
	return nil
}

// scopeDatabaseError preserves the database scope attached by the connection
// pragmas; those run before a migration phase and identify the true culprit.
func scopeDatabaseError(err error, database, path string) error {
	var scoped *databaseError
	if errors.As(err, &scoped) {
		return err
	}
	return &databaseError{Database: database, Path: path, Err: err}
}

func summarySchemaFor(split bool) string {
	if split {
		return "summaries."
	}
	return ""
}

// Quarantined returns the corrupt database files moved aside while opening.
// Callers surface these as warnings; the cache is fully usable after recovery.
func (c *Cache) Quarantined() []QuarantineEvent {
	if len(c.quarantined) == 0 {
		return nil
	}
	return append([]QuarantineEvent{}, c.quarantined...)
}

// RepoSlug turns a module directory name into a filesystem-friendly label.
func RepoSlug(root string) string {
	base := strings.ToLower(filepath.Base(root))
	var b strings.Builder
	dashed := false
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			dashed = false
			continue
		}
		if !dashed {
			b.WriteByte('-')
			dashed = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 32 {
		slug = slug[:32]
	}
	slug = strings.Trim(slug, "-")
	if slug == "" {
		return "module"
	}
	return slug
}

// Path is the working SQLite database location.
func (c *Cache) Path() string { return c.path }

// SummaryPath is the shared summary SQLite database location. It equals Path
// in single-database mode.
func (c *Cache) SummaryPath() string { return c.summaryPath }

// Root reports the canonical root bound to this cache's working view. An empty
// value means no Sync has run yet: reads cover every working row and writes use
// the empty root scope. Aggregating readers such as `goray db info` rely on the
// empty value to inspect all roots in a pinned database.
func (c *Cache) Root() string {
	c.rootMu.RLock()
	defer c.rootMu.RUnlock()
	return c.root
}

// bindRoot associates the cache with the root of an index build. A cache that
// was already opened for a different root refuses to rewrite its working
// snapshot; callers must use one Cache handle per root.
func (c *Cache) bindRoot(root string) error {
	if root == "" {
		return nil
	}
	c.rootMu.Lock()
	defer c.rootMu.Unlock()
	if c.root == "" {
		c.root = root
		return nil
	}
	if c.root != root {
		return fmt.Errorf("cache is scoped to %s and cannot sync %s", c.root, root)
	}
	return nil
}

// rootCondition returns the SQL predicate scoping working rows to the cache's
// root. The second result carries the predicate's placeholder arguments. A
// cache without a bound root returns an empty predicate so aggregate readers
// see every root's working state.
func (c *Cache) rootCondition(alias string) (string, []any) {
	root := c.Root()
	if root == "" {
		return "", nil
	}
	if alias != "" {
		return alias + ".canonical_root = ?", []any{root}
	}
	return "canonical_root = ?", []any{root}
}

func (c *Cache) summaryTable(name string) string { return c.summarySchema + name }

// stateExpr classifies working symbols, consulting summary tables through the
// store's schema qualifier.
func (c *Cache) stateExpr() string {
	return `CASE
    WHEN w.is_eligible = 0 THEN 'not_eligible'
    WHEN EXISTS (SELECT 1 FROM ` + c.summaryTable("summary_cache") + ` c WHERE c.content_hash = w.content_hash AND c.prompt_version = ?) THEN 'synced'
    WHEN EXISTS (
        SELECT 1 FROM ` + c.summaryTable("symbol_history") + ` h
        JOIN ` + c.summaryTable("summary_cache") + ` c ON c.content_hash = h.last_content_hash AND c.prompt_version = h.prompt_version
        WHERE h.symbol_id = w.id AND h.prompt_version = ? AND c.self_hash = w.self_hash
    ) THEN 'soft_stale'
    WHEN w.self_hash <> '' AND w.kind IN ('func','method','type') AND EXISTS (
        SELECT 1 FROM ` + c.summaryTable("summary_cache") + ` c
        WHERE c.self_hash = w.self_hash AND c.prompt_version = ? AND c.kind = w.kind
    ) THEN 'soft_stale'
    WHEN EXISTS (
        SELECT 1 FROM ` + c.summaryTable("symbol_history") + ` h
        JOIN ` + c.summaryTable("summary_cache") + ` c ON c.content_hash = h.last_content_hash AND c.prompt_version = h.prompt_version
        WHERE h.symbol_id = w.id AND h.prompt_version = ?
    ) THEN 'hard_stale'
    ELSE 'missing'
END`
}

// Close flushes pending LRU touches and closes SQLite.
func (c *Cache) Close() error {
	c.closeOnce.Do(func() {
		close(c.stop)
		<-c.done
		if flushErr := c.FlushTouches(context.Background()); flushErr != nil {
			c.closeErr = flushErr
		}
		c.writeMu.Lock()
		if c.path != ":memory:" {
			if checkpointErr := checkpoint(context.Background(), c.db, "main"); checkpointErr != nil && c.closeErr == nil {
				c.closeErr = checkpointErr
			}
		}
		if c.split && c.summaryPath != ":memory:" {
			if checkpointErr := checkpoint(context.Background(), c.db, "summaries"); checkpointErr != nil && c.closeErr == nil {
				c.closeErr = checkpointErr
			}
		}
		if closeErr := c.db.Close(); closeErr != nil && c.closeErr == nil {
			c.closeErr = closeErr
		}
		c.writeMu.Unlock()
	})
	return c.closeErr
}

func (c *Cache) touchLoop() {
	defer close(c.done)
	ticker := time.NewTicker(touchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			_ = c.FlushTouches(context.Background())
		case <-c.stop:
			return
		}
	}
}

// FlushTouches persists batched last_accessed_at updates. It writes only to
// summary_cache.
func (c *Cache) FlushTouches(ctx context.Context) error {
	c.touchMu.Lock()
	pending := c.touches
	c.touches = map[touchKey]time.Time{}
	c.touchMu.Unlock()
	if len(pending) == 0 {
		return nil
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, "UPDATE "+c.summaryTable("summary_cache")+
		" SET last_accessed_at = ? WHERE content_hash = ? AND prompt_version = ?")
	if err != nil {
		return err
	}
	for key, accessed := range pending {
		if _, err := stmt.ExecContext(ctx, formatTime(accessed), key.contentHash, key.promptVersion); err != nil {
			_ = stmt.Close()
			return err
		}
	}
	_ = stmt.Close()
	return tx.Commit()
}

func (c *Cache) touch(contentHash string) {
	if contentHash == "" {
		return
	}
	c.touchMu.Lock()
	c.touches[touchKey{contentHash: contentHash, promptVersion: PromptVersion}] = time.Now().UTC()
	c.touchMu.Unlock()
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func nowString() string { return formatTime(time.Now()) }
