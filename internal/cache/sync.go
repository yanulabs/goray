package cache

import (
	"context"
	"database/sql"
	"errors"
	"sort"

	"github.com/yanulabs/goray/internal/index"
)

const upsertWorkingSymbolSQL = `
INSERT INTO working_symbols (
    canonical_root, id, parent_id, kind, module_name, pkg_path, file_path,
    start_line, end_line, loc, complexity, fan_in,
    is_exported, is_dead, is_eligible,
    sig_hash, self_hash, dep_hash, content_hash, dep_manifest, updated_gen
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(canonical_root, id) DO UPDATE SET
    parent_id = excluded.parent_id,
    kind = excluded.kind,
    module_name = excluded.module_name,
    pkg_path = excluded.pkg_path,
    file_path = excluded.file_path,
    start_line = excluded.start_line,
    end_line = excluded.end_line,
    loc = excluded.loc,
    complexity = excluded.complexity,
    fan_in = excluded.fan_in,
    is_exported = excluded.is_exported,
    is_dead = excluded.is_dead,
    is_eligible = excluded.is_eligible,
    sig_hash = excluded.sig_hash,
    self_hash = excluded.self_hash,
    dep_hash = excluded.dep_hash,
    content_hash = excluded.content_hash,
    dep_manifest = excluded.dep_manifest,
    updated_gen = excluded.updated_gen`

const selectWorkingSymbolColumns = `id, parent_id, kind, module_name, pkg_path, file_path,
    start_line, end_line, loc, complexity, fan_in,
    is_exported, is_dead, is_eligible,
    sig_hash, self_hash, dep_hash, content_hash, dep_manifest, updated_gen`

const workingSnapshotIDPrefix = "working_snapshot_id:"

func workingSnapshotIDKey(root string) string {
	return workingSnapshotIDPrefix + root
}

// syncWriteStats counts working-table row mutations made by one Sync.
type syncWriteStats struct {
	Full          bool
	SymbolWrites  int
	SymbolDeletes int
	EdgeWrites    int
	EdgeDeletes   int
}

// syncWriteHook observes working-table writes after a Sync commits. Tests use
// it to assert that incremental syncs only rewrite affected package rows.
var syncWriteHook func(syncWriteStats)

// syncBeforeCommitHook pauses inside Sync's write transaction. Tests use it to
// verify concurrent readers are served while the writer holds its transaction.
var syncBeforeCommitHook func()

// Sync atomically updates the working-tree snapshot for the index's canonical
// root. Incremental snapshots update only the packages reloaded by the build
// (plus their module rollups and incident edges); full snapshots replace the
// whole root. Rows belonging to other roots in the same pinned database are
// left untouched, while summary tables stay shared.
func (c *Cache) Sync(ctx context.Context, idx *index.Index) error {
	if idx == nil || idx.Summary == nil {
		return errors.New("index has no summary metadata")
	}
	if err := c.bindRoot(idx.RootDir); err != nil {
		return err
	}
	root := c.Root()
	affected := idx.IncrementalPackages()
	snapshotID := idx.SnapshotID()
	baseID := idx.IncrementalBaseID()

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	storedSnapshotID, err := storedWorkingSnapshotID(ctx, tx, root)
	if err != nil {
		return err
	}
	if snapshotID != "" && storedSnapshotID == snapshotID {
		// The database already holds this exact snapshot. Preserve the existing
		// generation-bump behavior without rewriting any working rows.
		_ = tx.Rollback()
		c.generation.Add(1)
		if syncWriteHook != nil {
			syncWriteHook(syncWriteStats{})
		}
		return nil
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (key, value) VALUES ('canonical_root', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, idx.RootDir); err != nil {
		return err
	}

	var generation int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(updated_gen), 0) + 1 FROM working_symbols WHERE canonical_root = ?", root).Scan(&generation); err != nil {
		return err
	}

	// An incremental delta is only valid against the exact working snapshot it
	// was computed from. If the previous sync was skipped, failed, or another
	// process replaced the root's working state, fall back to a full snapshot.
	incremental := len(affected) > 0 && baseID != "" && storedSnapshotID == baseID
	if incremental {
		hasSnapshot, err := workingSnapshotExists(ctx, tx, root)
		if err != nil {
			return err
		}
		incremental = hasSnapshot
	}

	var stats syncWriteStats
	if incremental {
		stats, err = syncIncrementalTx(ctx, tx, root, idx, generation)
	} else {
		stats, err = syncFullTx(ctx, tx, root, idx, generation)
	}
	if err != nil {
		return err
	}
	if err := storeWorkingSnapshotID(ctx, tx, root, snapshotID); err != nil {
		return err
	}

	if syncBeforeCommitHook != nil {
		syncBeforeCommitHook()
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.generation.Add(1)
	if syncWriteHook != nil {
		syncWriteHook(stats)
	}
	return nil
}

func storedWorkingSnapshotID(ctx context.Context, tx *sql.Tx, root string) (string, error) {
	var value string
	err := tx.QueryRowContext(ctx, "SELECT value FROM cache_meta WHERE key = ?", workingSnapshotIDKey(root)).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

func storeWorkingSnapshotID(ctx context.Context, tx *sql.Tx, root, snapshotID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, workingSnapshotIDKey(root), snapshotID)
	return err
}

func workingSnapshotExists(ctx context.Context, tx *sql.Tx, root string) (bool, error) {
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM working_symbols WHERE canonical_root = ?)", root).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists != 0, nil
}

func syncFullTx(ctx context.Context, tx *sql.Tx, root string, idx *index.Index, generation int64) (syncWriteStats, error) {
	stats := syncWriteStats{Full: true}
	stmt, err := tx.PrepareContext(ctx, upsertWorkingSymbolSQL)
	if err != nil {
		return stats, err
	}
	defer func() { _ = stmt.Close() }()

	for _, sym := range idx.Summary.Symbols {
		if _, err := stmt.ExecContext(ctx,
			root, sym.ID, sym.ParentID, sym.Kind, sym.ModuleName, sym.PkgPath, sym.FilePath,
			sym.StartLine, sym.EndLine, sym.LOC, sym.Complexity, sym.FanIn,
			boolInt(sym.Exported), boolInt(sym.Dead), boolInt(sym.Eligible),
			sym.SigHash, sym.SelfHash, sym.DepHash, sym.ContentHash, sym.DepManifest, generation,
		); err != nil {
			return stats, err
		}
		stats.SymbolWrites++
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM working_symbols WHERE canonical_root = ? AND updated_gen != ?", root, generation)
	if err != nil {
		return stats, err
	}
	if deleted, err := res.RowsAffected(); err == nil {
		stats.SymbolDeletes += int(deleted)
	}

	res, err = tx.ExecContext(ctx, "DELETE FROM working_edges WHERE canonical_root = ?", root)
	if err != nil {
		return stats, err
	}
	if deleted, err := res.RowsAffected(); err == nil {
		stats.EdgeDeletes += int(deleted)
	}
	edgeStmt, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO working_edges (canonical_root, src_id, dst_id, kind) VALUES (?, ?, ?, ?)")
	if err != nil {
		return stats, err
	}
	defer func() { _ = edgeStmt.Close() }()
	for _, edge := range idx.Summary.Edges {
		res, err := edgeStmt.ExecContext(ctx, root, edge.SrcID, edge.DstID, edge.Kind)
		if err != nil {
			return stats, err
		}
		if inserted, err := res.RowsAffected(); err == nil {
			stats.EdgeWrites += int(inserted)
		}
	}
	return stats, nil
}

type workingSymbolRow struct {
	ID          string
	ParentID    string
	Kind        string
	ModuleName  string
	PkgPath     string
	FilePath    string
	StartLine   int
	EndLine     int
	LOC         int
	Complexity  int
	FanIn       int
	Exported    int
	Dead        int
	Eligible    int
	SigHash     string
	SelfHash    string
	DepHash     string
	ContentHash string
	DepManifest string
	UpdatedGen  int64
}

func (r workingSymbolRow) matches(sym *index.SummarySymbol) bool {
	return r.ID == sym.ID &&
		r.ParentID == sym.ParentID &&
		r.Kind == sym.Kind &&
		r.ModuleName == sym.ModuleName &&
		r.PkgPath == sym.PkgPath &&
		r.FilePath == sym.FilePath &&
		r.StartLine == sym.StartLine &&
		r.EndLine == sym.EndLine &&
		r.LOC == sym.LOC &&
		r.Complexity == sym.Complexity &&
		r.FanIn == sym.FanIn &&
		r.Exported == boolInt(sym.Exported) &&
		r.Dead == boolInt(sym.Dead) &&
		r.Eligible == boolInt(sym.Eligible) &&
		r.SigHash == sym.SigHash &&
		r.SelfHash == sym.SelfHash &&
		r.DepHash == sym.DepHash &&
		r.ContentHash == sym.ContentHash &&
		r.DepManifest == sym.DepManifest
}

func syncIncrementalTx(ctx context.Context, tx *sql.Tx, root string, idx *index.Index, generation int64) (syncWriteStats, error) {
	scopeIDs := idx.IncrementalScopeSymbols()
	addedEdges, removedEdges, edgeDelta := idx.IncrementalEdgeChanges()
	if !edgeDelta {
		// Defensive fallback for an index built without incremental metadata:
		// replace the root snapshot rather than leaving stale rows behind.
		return syncFullTx(ctx, tx, root, idx, generation)
	}
	return syncIncrementalDeltaTx(ctx, tx, root, idx, scopeIDs, addedEdges, removedEdges, generation)
}

// syncIncrementalDeltaTx applies the exact summary symbol and edge changes
// recorded by an incremental index build. It reads and writes only changed
// rows (plus affected-package scope symbols), so Sync cost tracks the change
// rather than repository size.
func syncIncrementalDeltaTx(ctx context.Context, tx *sql.Tx, root string, idx *index.Index, scopeIDs []string, addedEdges, removedEdges []index.SummaryEdge, generation int64) (syncWriteStats, error) {
	var stats syncWriteStats
	for _, statement := range []string{
		"DROP TABLE IF EXISTS temp.goray_sync_ids",
		"CREATE TEMP TABLE goray_sync_ids (id TEXT PRIMARY KEY) WITHOUT ROWID",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return stats, err
		}
	}
	defer func() { _, _ = tx.Exec(`DROP TABLE IF EXISTS temp.goray_sync_ids`) }()

	summaryByID := idx.Summary.ByID
	if summaryByID == nil {
		summaryByID = make(map[string]*index.SummarySymbol, len(idx.Summary.Symbols))
		for _, sym := range idx.Summary.Symbols {
			if sym != nil {
				summaryByID[sym.ID] = sym
			}
		}
	}
	changedIDs := idx.IncrementalChangedSymbols()
	current := make(map[string]*index.SummarySymbol, len(scopeIDs)+len(changedIDs))
	for _, id := range scopeIDs {
		if sym := summaryByID[id]; sym != nil {
			current[id] = sym
		}
	}
	for _, id := range changedIDs {
		if sym := summaryByID[id]; sym != nil {
			current[id] = sym
		}
	}

	oldFetch := make(map[string]struct{}, len(current)+len(changedIDs))
	for id := range current {
		oldFetch[id] = struct{}{}
	}
	for _, id := range changedIDs {
		if id != "" {
			oldFetch[id] = struct{}{}
		}
	}
	oldFetchIDs := make([]string, 0, len(oldFetch))
	for id := range oldFetch {
		oldFetchIDs = append(oldFetchIDs, id)
	}
	sort.Strings(oldFetchIDs)
	if err := insertTempStrings(ctx, tx, "INSERT OR IGNORE INTO temp.goray_sync_ids (id) VALUES (?)", oldFetchIDs); err != nil {
		return stats, err
	}
	oldByID, err := queryWorkingSymbols(ctx, tx,
		"SELECT "+selectWorkingSymbolColumns+" FROM working_symbols WHERE canonical_root = ? AND id IN (SELECT id FROM temp.goray_sync_ids)",
		root)
	if err != nil {
		return stats, err
	}

	symbolStats, err := applyIncrementalSymbolDiff(ctx, tx, root, current, oldByID, generation)
	if err != nil {
		return stats, err
	}
	stats.SymbolWrites += symbolStats.SymbolWrites
	stats.SymbolDeletes += symbolStats.SymbolDeletes

	if len(removedEdges) > 0 {
		deleteEdge, err := tx.PrepareContext(ctx, "DELETE FROM working_edges WHERE canonical_root = ? AND src_id = ? AND dst_id = ? AND kind = ?")
		if err != nil {
			return stats, err
		}
		defer func() { _ = deleteEdge.Close() }()
		for _, edge := range removedEdges {
			res, err := deleteEdge.ExecContext(ctx, root, edge.SrcID, edge.DstID, edge.Kind)
			if err != nil {
				return stats, err
			}
			if deleted, err := res.RowsAffected(); err == nil {
				stats.EdgeDeletes += int(deleted)
			}
		}
	}
	if len(addedEdges) > 0 {
		insertEdge, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO working_edges (canonical_root, src_id, dst_id, kind) VALUES (?, ?, ?, ?)")
		if err != nil {
			return stats, err
		}
		defer func() { _ = insertEdge.Close() }()
		for _, edge := range addedEdges {
			res, err := insertEdge.ExecContext(ctx, root, edge.SrcID, edge.DstID, edge.Kind)
			if err != nil {
				return stats, err
			}
			if inserted, err := res.RowsAffected(); err == nil {
				stats.EdgeWrites += int(inserted)
			}
		}
	}
	return stats, nil
}

func applyIncrementalSymbolDiff(ctx context.Context, tx *sql.Tx, root string, current map[string]*index.SummarySymbol, oldByID map[string]workingSymbolRow, generation int64) (syncWriteStats, error) {
	var stats syncWriteStats
	currentIDs := make([]string, 0, len(current))
	for id := range current {
		currentIDs = append(currentIDs, id)
	}
	sort.Strings(currentIDs)

	deleteSymbol, err := tx.PrepareContext(ctx, "DELETE FROM working_symbols WHERE canonical_root = ? AND id = ?")
	if err != nil {
		return stats, err
	}
	defer func() { _ = deleteSymbol.Close() }()
	for id := range oldByID {
		if current[id] != nil {
			continue
		}
		res, err := deleteSymbol.ExecContext(ctx, root, id)
		if err != nil {
			return stats, err
		}
		if deleted, err := res.RowsAffected(); err == nil {
			stats.SymbolDeletes += int(deleted)
		}
	}

	upsertSymbol, err := tx.PrepareContext(ctx, upsertWorkingSymbolSQL)
	if err != nil {
		return stats, err
	}
	defer func() { _ = upsertSymbol.Close() }()
	for _, id := range currentIDs {
		sym := current[id]
		if old, ok := oldByID[id]; ok && old.matches(sym) {
			continue
		}
		if _, err := upsertSymbol.ExecContext(ctx,
			root, sym.ID, sym.ParentID, sym.Kind, sym.ModuleName, sym.PkgPath, sym.FilePath,
			sym.StartLine, sym.EndLine, sym.LOC, sym.Complexity, sym.FanIn,
			boolInt(sym.Exported), boolInt(sym.Dead), boolInt(sym.Eligible),
			sym.SigHash, sym.SelfHash, sym.DepHash, sym.ContentHash, sym.DepManifest, generation,
		); err != nil {
			return stats, err
		}
		stats.SymbolWrites++
	}
	return stats, nil
}

func insertTempStrings(ctx context.Context, tx *sql.Tx, query string, values []string) error {
	if len(values) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, value := range values {
		if _, err := stmt.ExecContext(ctx, value); err != nil {
			return err
		}
	}
	return nil
}

func queryWorkingSymbols(ctx context.Context, tx *sql.Tx, query string, args ...any) (map[string]workingSymbolRow, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]workingSymbolRow{}
	for rows.Next() {
		var row workingSymbolRow
		if err := rows.Scan(
			&row.ID, &row.ParentID, &row.Kind, &row.ModuleName, &row.PkgPath, &row.FilePath,
			&row.StartLine, &row.EndLine, &row.LOC, &row.Complexity, &row.FanIn,
			&row.Exported, &row.Dead, &row.Eligible,
			&row.SigHash, &row.SelfHash, &row.DepHash, &row.ContentHash, &row.DepManifest, &row.UpdatedGen,
		); err != nil {
			return nil, err
		}
		out[row.ID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
