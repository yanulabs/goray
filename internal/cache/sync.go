package cache

import (
	"context"
	"errors"

	"github.com/yanulabs/goray/internal/index"
)

// Sync atomically replaces the working-tree snapshot for the index's canonical
// root. Rows belonging to other roots in the same pinned database are left
// untouched, while summary tables stay shared.
func (c *Cache) Sync(ctx context.Context, idx *index.Index) error {
	if idx == nil || idx.Summary == nil {
		return errors.New("index has no summary metadata")
	}
	if err := c.bindRoot(idx.RootDir); err != nil {
		return err
	}
	root := c.Root()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (key, value) VALUES ('canonical_root', ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, idx.RootDir); err != nil {
		return err
	}

	var generation int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(updated_gen), 0) + 1 FROM working_symbols WHERE canonical_root = ?", root).Scan(&generation); err != nil {
		return err
	}

	stmt, err := tx.PrepareContext(ctx, `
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
    updated_gen = excluded.updated_gen`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()

	for _, sym := range idx.Summary.Symbols {
		if _, err := stmt.ExecContext(ctx,
			root, sym.ID, sym.ParentID, sym.Kind, sym.ModuleName, sym.PkgPath, sym.FilePath,
			sym.StartLine, sym.EndLine, sym.LOC, sym.Complexity, sym.FanIn,
			boolInt(sym.Exported), boolInt(sym.Dead), boolInt(sym.Eligible),
			sym.SigHash, sym.SelfHash, sym.DepHash, sym.ContentHash, sym.DepManifest, generation,
		); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM working_symbols WHERE canonical_root = ? AND updated_gen != ?", root, generation); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM working_edges WHERE canonical_root = ?", root); err != nil {
		return err
	}
	edgeStmt, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO working_edges (canonical_root, src_id, dst_id, kind) VALUES (?, ?, ?, ?)")
	if err != nil {
		return err
	}
	defer func() { _ = edgeStmt.Close() }()
	for _, edge := range idx.Summary.Edges {
		if _, err := edgeStmt.ExecContext(ctx, root, edge.SrcID, edge.DstID, edge.Kind); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.generation.Add(1)
	return nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
