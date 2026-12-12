package cache

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	modernsqlite "modernc.org/sqlite"
)

const lastGCMetaKey = "last_gc"

// GCOptions controls one summary-cache garbage-collection pass. A zero TTL or
// zero Capacity disables that eviction dimension. The zero value therefore
// keeps every row.
type GCOptions struct {
	TTL      time.Duration
	Capacity int
	DryRun   bool
	// Logger receives one info line when rows are removed (or would be removed
	// by a dry run). Nil disables logging.
	Logger *slog.Logger
	// WorktreeDBs lists additional working databases whose working_symbols
	// references protect summaries. Nil discovers the standard goray worktree
	// directory; a non-nil empty slice disables discovery.
	WorktreeDBs []string
	// SkipWorktreeScan disables cross-worktree reference protection entirely.
	SkipWorktreeScan bool
}

// GCEntry describes one summary the collector removed or would remove.
type GCEntry struct {
	ContentHash    string `json:"content_hash"`
	PromptVersion  string `json:"prompt_version"`
	Kind           string `json:"kind"`
	Bytes          int64  `json:"bytes"`
	LastAccessedAt string `json:"last_accessed_at"`
	AgeSeconds     int64  `json:"age_seconds"`
	Reason         string `json:"reason"`
}

// GCResult is the stable report of one garbage-collection pass. It is also
// persisted as summary_meta.last_gc and surfaced by `db info` and
// project_info. RemovedSummaries and RemovedBytes describe what a dry run
// would remove.
type GCResult struct {
	CollectedAt        string    `json:"collected_at"`
	DryRun             bool      `json:"dry_run"`
	TTLSeconds         int64     `json:"ttl_seconds"`
	Capacity           int       `json:"capacity"`
	CandidateSummaries int       `json:"candidate_summaries"`
	ProtectedSummaries int       `json:"protected_cross_worktree"`
	RemovedSummaries   int       `json:"removed_summaries"`
	RemovedHistory     int       `json:"removed_history"`
	RemovedBytes       int64     `json:"removed_bytes"`
	OldestAgeSeconds   int64     `json:"oldest_age_seconds"`
	WorktreeDBsScanned int       `json:"worktree_dbs_scanned"`
	Entries            []GCEntry `json:"entries,omitempty"`
}

type gcParams struct {
	ttl              time.Duration
	ttlEnabled       bool
	capacity         int
	capacityEnabled  bool
	dryRun           bool
	logger           *slog.Logger
	worktreeDBs      []string
	skipWorktreeScan bool
}

type gcRow struct {
	contentHash   string
	promptVersion string
	kind          string
	accessed      time.Time
	bytes         int64
}

// RunGC evicts locally unreferenced cache rows and prunes orphaned history
// pointers using the legacy arguments. A zero ttl or capacity keeps the old
// "delete everything unreferenced" behavior. Summaries referenced by another
// known worktree database are protected. New callers should use
// RunGCWithOptions, which treats zero as "disabled" and reports the pass.
func (c *Cache) RunGC(ctx context.Context, now time.Time, ttl time.Duration, capacity int) error {
	if capacity < 0 {
		capacity = 0
	}
	_, err := c.runGCOptions(ctx, now, gcParams{
		ttl: ttl, ttlEnabled: true,
		capacity: capacity, capacityEnabled: true,
	})
	return err
}

// RunGCWithOptions evicts unreferenced cache rows and prunes orphaned history
// pointers. It writes only summary tables. Summaries referenced by any scanned
// worktree database are treated as live and never evicted by TTL or capacity.
func (c *Cache) RunGCWithOptions(ctx context.Context, now time.Time, opts GCOptions) (GCResult, error) {
	capacity := opts.Capacity
	if capacity < 0 {
		capacity = 0
	}
	return c.runGCOptions(ctx, now, gcParams{
		ttl: opts.TTL, ttlEnabled: opts.TTL > 0,
		capacity: capacity, capacityEnabled: capacity > 0,
		dryRun:           opts.DryRun,
		logger:           opts.Logger,
		worktreeDBs:      opts.WorktreeDBs,
		skipWorktreeScan: opts.SkipWorktreeScan,
	})
}

// SetGCOptions overrides the automatic post-upsert GC configuration. Serve
// uses it to apply --summary-ttl/--summary-capacity and an info logger.
func (c *Cache) SetGCOptions(opts GCOptions) {
	c.gcMu.Lock()
	c.gcOptions = opts
	c.gcConfigured = true
	c.gcMu.Unlock()
}

func (c *Cache) runGCOptions(ctx context.Context, now time.Time, p gcParams) (GCResult, error) {
	result := GCResult{
		CollectedAt: formatTime(now),
		DryRun:      p.dryRun,
		TTLSeconds:  ttlSeconds(p.ttl, p.ttlEnabled),
		Capacity:    p.capacity,
	}
	if !p.capacityEnabled {
		result.Capacity = 0
	}
	err := c.runGC(ctx, now, p, &result)
	return result, err
}

func (c *Cache) runGC(ctx context.Context, now time.Time, p gcParams, result *GCResult) error {
	c.gcMu.Lock()
	defer c.gcMu.Unlock()
	if !p.dryRun {
		c.lastGC = now
	}
	_ = c.FlushTouches(ctx)

	entries, err := c.gcCandidates(ctx)
	if err != nil {
		return err
	}
	result.CandidateSummaries = len(entries)
	entries, err = c.protectGCEntries(ctx, p, entries, result)
	if err != nil {
		return err
	}
	toDelete := c.planGCEvictions(now, p, entries, result)

	if p.dryRun {
		c.logGC(p, result)
		return nil
	}
	if len(toDelete) > 0 {
		if err := c.deleteGCRows(ctx, toDelete, result); err != nil {
			return err
		}
	}
	if err := c.persistGCResult(ctx, *result); err != nil {
		return err
	}
	c.logGC(p, result)
	if len(toDelete) > 0 {
		c.vacuumGC(ctx)
	}
	return nil
}

func (c *Cache) gcCandidates(ctx context.Context) ([]gcRow, error) {
	rows, err := c.db.QueryContext(ctx, `
SELECT c.content_hash, c.prompt_version, c.kind, c.last_accessed_at,
       LENGTH(CAST(c.summary_json AS BLOB))
FROM `+c.summaryTable("summary_cache")+` c
WHERE NOT EXISTS (SELECT 1 FROM working_symbols w WHERE w.content_hash = c.content_hash)
ORDER BY c.last_accessed_at ASC`)
	if err != nil {
		return nil, err
	}
	entries := make([]gcRow, 0)
	for rows.Next() {
		var e gcRow
		var accessed string
		if err := rows.Scan(&e.contentHash, &e.promptVersion, &e.kind, &accessed, &e.bytes); err != nil {
			_ = rows.Close()
			return nil, err
		}
		e.accessed, _ = time.Parse(time.RFC3339Nano, accessed)
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return entries, nil
}

// protectGCEntries removes locally unreferenced rows that another known
// worktree database still references.
func (c *Cache) protectGCEntries(ctx context.Context, p gcParams, entries []gcRow, result *GCResult) ([]gcRow, error) {
	if p.skipWorktreeScan || len(entries) == 0 {
		return entries, nil
	}
	candidates := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		candidates[e.contentHash] = struct{}{}
	}
	protected, scanned, err := c.scanWorktreeReferences(ctx, p.worktreeDBs, candidates)
	if err != nil {
		return nil, err
	}
	result.WorktreeDBsScanned = scanned
	if len(protected) == 0 {
		return entries, nil
	}
	kept := make([]gcRow, 0, len(entries)-len(protected))
	for _, e := range entries {
		if _, ok := protected[e.contentHash]; ok {
			result.ProtectedSummaries++
			continue
		}
		kept = append(kept, e)
	}
	return kept, nil
}

func (c *Cache) planGCEvictions(now time.Time, p gcParams, entries []gcRow, result *GCResult) []gcRow {
	overCap := 0
	if p.capacityEnabled {
		overCap = len(entries) - p.capacity
		if overCap < 0 {
			overCap = 0
		}
	}
	cutoff := now.Add(-p.ttl)
	toDelete := make([]gcRow, 0)
	for i, e := range entries {
		reason := gcEvictionReason(i, overCap, p.ttlEnabled, e.accessed, cutoff)
		if reason == "" {
			continue
		}
		toDelete = append(toDelete, e)
		result.RemovedSummaries++
		result.RemovedBytes += e.bytes
		age := gcAge(now, e.accessed)
		if age > result.OldestAgeSeconds {
			result.OldestAgeSeconds = age
		}
		if p.dryRun {
			result.Entries = append(result.Entries, GCEntry{
				ContentHash:    e.contentHash,
				PromptVersion:  e.promptVersion,
				Kind:           e.kind,
				Bytes:          e.bytes,
				LastAccessedAt: formatTime(e.accessed),
				AgeSeconds:     age,
				Reason:         reason,
			})
		}
	}
	return toDelete
}

func gcEvictionReason(index, overCap int, ttlEnabled bool, accessed, cutoff time.Time) string {
	if index < overCap {
		return "capacity"
	}
	if ttlEnabled && accessed.Before(cutoff) {
		return "ttl"
	}
	return ""
}

func gcAge(now, accessed time.Time) int64 {
	if accessed.IsZero() {
		return 0
	}
	since := now.Sub(accessed)
	if since <= 0 {
		return 0
	}
	return int64(since / time.Second)
}

func (c *Cache) deleteGCRows(ctx context.Context, toDelete []gcRow, result *GCResult) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "DELETE FROM "+c.summaryTable("summary_cache")+" WHERE content_hash = ? AND prompt_version = ?")
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, e := range toDelete {
		if _, err := stmt.ExecContext(ctx, e.contentHash, e.promptVersion); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return err
		}
	}
	_ = stmt.Close()
	res, err := tx.ExecContext(ctx, `
DELETE FROM `+c.summaryTable("symbol_history")+`
WHERE NOT EXISTS (
    SELECT 1 FROM `+c.summaryTable("summary_cache")+` c
    WHERE c.content_hash = `+c.summaryTable("symbol_history")+`.last_content_hash
      AND c.prompt_version = `+c.summaryTable("symbol_history")+`.prompt_version
)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if affected, affectedErr := res.RowsAffected(); affectedErr == nil {
		result.RemovedHistory = int(affected)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.generation.Add(1)
	return nil
}

func (c *Cache) vacuumGC(ctx context.Context) {
	_, _ = c.db.ExecContext(ctx, "PRAGMA main.incremental_vacuum(1000)")
	_, _ = c.db.ExecContext(ctx, "PRAGMA main.optimize")
	if c.split {
		_, _ = c.db.ExecContext(ctx, "PRAGMA summaries.incremental_vacuum(1000)")
		_, _ = c.db.ExecContext(ctx, "PRAGMA summaries.optimize")
	}
}

func (c *Cache) logGC(p gcParams, result *GCResult) {
	if p.logger == nil || result.RemovedSummaries == 0 {
		return
	}
	oldest := time.Duration(result.OldestAgeSeconds) * time.Second
	ttl := "never"
	if p.ttlEnabled {
		ttl = p.ttl.String()
	}
	capacity := any("unlimited")
	if p.capacityEnabled {
		capacity = p.capacity
	}
	if p.dryRun {
		p.logger.Info("summary cache gc dry run",
			"would_remove", result.RemovedSummaries,
			"would_remove_bytes", result.RemovedBytes,
			"oldest_age", oldest,
			"ttl", ttl,
			"capacity", capacity)
		return
	}
	p.logger.Info("summary cache gc removed rows",
		"summaries", result.RemovedSummaries,
		"history", result.RemovedHistory,
		"bytes", result.RemovedBytes,
		"oldest_age", oldest,
		"ttl", ttl,
		"capacity", capacity)
}

func (c *Cache) persistGCResult(ctx context.Context, result GCResult) error {
	stored := result
	stored.Entries = nil
	data, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode last gc result: %w", err)
	}
	if _, err := c.db.ExecContext(ctx, `
INSERT INTO `+c.summaryTable("summary_meta")+` (key, value)
VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		lastGCMetaKey, string(data)); err != nil {
		return fmt.Errorf("persist last gc result: %w", err)
	}
	return nil
}

// LastGC returns the most recent persisted GC result, or nil when GC has not
// run against this summary database.
func (c *Cache) LastGC(ctx context.Context) (*GCResult, error) {
	var raw string
	err := c.db.QueryRowContext(ctx,
		"SELECT value FROM "+c.summaryTable("summary_meta")+" WHERE key = ?",
		lastGCMetaKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result GCResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, fmt.Errorf("decode last gc result: %w", err)
	}
	return &result, nil
}

// scanWorktreeReferences returns candidate content hashes referenced by any
// known worktree database and the number of databases inspected.
func (c *Cache) scanWorktreeReferences(ctx context.Context, explicit []string, candidates map[string]struct{}) (map[string]string, int, error) {
	paths, err := c.worktreeScanPaths(explicit)
	if err != nil {
		return nil, 0, err
	}
	protected := map[string]string{}
	scanned := 0
	for _, path := range paths {
		found, err := scanWorktreeDB(ctx, path, candidates)
		if err != nil {
			return nil, scanned, err
		}
		scanned++
		for hash := range found {
			protected[hash] = path
		}
	}
	return protected, scanned, nil
}

func (c *Cache) worktreeScanPaths(explicit []string) ([]string, error) {
	if explicit != nil {
		return dedupeWorktreePaths(explicit, c.summaryPath), nil
	}
	if !c.split {
		// Single-database mode keeps every root's working rows in the same
		// file, so the NOT EXISTS query already covers them all.
		return nil, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	if filepath.Clean(filepath.Dir(c.summaryPath)) != filepath.Clean(filepath.Join(base, "goray", "summaries")) {
		// Custom summary locations are not paired with the standard worktree
		// directory. Callers that share one can pass WorktreeDBs explicitly.
		return nil, nil
	}
	return worktreeDBPaths()
}

func dedupeWorktreePaths(paths []string, summaryPath string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" || path == ":memory:" {
			continue
		}
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if summaryPath != "" && filepath.Clean(path) == filepath.Clean(summaryPath) {
			continue
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

func scanWorktreeDB(ctx context.Context, path string, candidates map[string]struct{}) (map[string]struct{}, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	connector, err := modernsqlite.NewConnector(dbURL(path, "mode=ro"))
	if err != nil {
		return nil, err
	}
	db := openReadOnly(connector)
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = 500"); err != nil {
		return nil, err
	}
	var hasTable int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'working_symbols'").Scan(&hasTable); err != nil {
		return nil, err
	}
	if hasTable == 0 {
		return nil, nil
	}
	stmt, err := db.PrepareContext(ctx, "SELECT 1 FROM working_symbols WHERE content_hash = ? LIMIT 1")
	if err != nil {
		return nil, err
	}
	defer func() { _ = stmt.Close() }()
	found := map[string]struct{}{}
	for hash := range candidates {
		if strings.TrimSpace(hash) == "" {
			continue
		}
		var exists int
		err := stmt.QueryRowContext(ctx, hash).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found[hash] = struct{}{}
	}
	return found, nil
}

func ttlSeconds(ttl time.Duration, enabled bool) int64 {
	if !enabled || ttl <= 0 {
		return 0
	}
	return int64((ttl + time.Second - 1) / time.Second)
}

func (c *Cache) maybeGC(ctx context.Context) {
	c.gcMu.Lock()
	due := c.lastGC.IsZero() || time.Since(c.lastGC) >= gcInterval
	configured := c.gcConfigured
	opts := c.gcOptions
	c.gcMu.Unlock()
	if !due {
		return
	}
	if !configured {
		retention, err := RetentionFromEnv()
		if err != nil {
			// Serve sets an explicit configuration and reports parse errors.
			// Fall back to the safe defaults for other embedders.
			retention = DefaultRetention()
		}
		opts = GCOptions{TTL: retention.TTL, Capacity: retention.Capacity}
	}
	if _, err := c.RunGCWithOptions(ctx, time.Now().UTC(), opts); err != nil && opts.Logger != nil {
		opts.Logger.Warn("summary cache gc failed", "err", err)
	}
}
