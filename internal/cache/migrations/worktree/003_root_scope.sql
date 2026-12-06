-- Scope working state by canonical root so one pinned database can hold
-- snapshots for several project roots. Rows written before this migration have
-- no root column; backfill them from cache_meta.canonical_root, which Sync has
-- always stored for single-root databases.
ALTER TABLE {{schema}}working_symbols RENAME TO {{schema}}working_symbols_pre_root;

CREATE TABLE {{schema}}working_symbols (
    canonical_root  TEXT NOT NULL DEFAULT '',
    id              TEXT NOT NULL,
    parent_id       TEXT NOT NULL DEFAULT '',
    kind            TEXT NOT NULL CHECK (kind IN ('module','package','file','type','func','method')),
    module_name     TEXT NOT NULL DEFAULT '',
    pkg_path        TEXT NOT NULL DEFAULT '',
    file_path       TEXT NOT NULL DEFAULT '',
    start_line      INTEGER NOT NULL DEFAULT 0,
    end_line        INTEGER NOT NULL DEFAULT 0,
    loc             INTEGER NOT NULL DEFAULT 0,
    complexity      INTEGER NOT NULL DEFAULT 0,
    fan_in          INTEGER NOT NULL DEFAULT 0,
    is_exported     INTEGER NOT NULL DEFAULT 0,
    is_dead         INTEGER NOT NULL DEFAULT 0,
    is_eligible     INTEGER NOT NULL DEFAULT 0,
    sig_hash        TEXT NOT NULL DEFAULT '',
    self_hash       TEXT NOT NULL DEFAULT '',
    dep_hash        TEXT NOT NULL DEFAULT '',
    content_hash    TEXT NOT NULL DEFAULT '',
    updated_gen     INTEGER NOT NULL,
    PRIMARY KEY (canonical_root, id)
);

INSERT INTO {{schema}}working_symbols (
    canonical_root, id, parent_id, kind, module_name, pkg_path, file_path,
    start_line, end_line, loc, complexity, fan_in,
    is_exported, is_dead, is_eligible,
    sig_hash, self_hash, dep_hash, content_hash, updated_gen
)
SELECT COALESCE((SELECT value FROM {{schema}}cache_meta WHERE key = 'canonical_root'), ''),
       id, parent_id, kind, module_name, pkg_path, file_path,
       start_line, end_line, loc, complexity, fan_in,
       is_exported, is_dead, is_eligible,
       sig_hash, self_hash, dep_hash, content_hash, updated_gen
FROM {{schema}}working_symbols_pre_root;

DROP TABLE {{schema}}working_symbols_pre_root;

-- Renaming a table keeps its indexes attached to the renamed copy. Drop the
-- old names before recreating them on the root-scoped table.
DROP INDEX IF EXISTS {{schema}}idx_working_symbols_parent;
DROP INDEX IF EXISTS {{schema}}idx_working_symbols_kind_module;
DROP INDEX IF EXISTS {{schema}}idx_working_symbols_content;
DROP INDEX IF EXISTS {{schema}}idx_working_symbols_gen;

CREATE INDEX IF NOT EXISTS {{schema}}idx_working_symbols_parent ON working_symbols(canonical_root, parent_id);
CREATE INDEX IF NOT EXISTS {{schema}}idx_working_symbols_kind_module ON working_symbols(canonical_root, kind, module_name);
CREATE INDEX IF NOT EXISTS {{schema}}idx_working_symbols_content ON working_symbols(content_hash);
CREATE INDEX IF NOT EXISTS {{schema}}idx_working_symbols_gen ON working_symbols(canonical_root, updated_gen);

ALTER TABLE {{schema}}working_edges RENAME TO {{schema}}working_edges_pre_root;

CREATE TABLE {{schema}}working_edges (
    canonical_root  TEXT NOT NULL DEFAULT '',
    src_id          TEXT NOT NULL,
    dst_id          TEXT NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('calls','implements','embeds','imports')),
    PRIMARY KEY (canonical_root, src_id, dst_id, kind)
);

INSERT INTO {{schema}}working_edges (canonical_root, src_id, dst_id, kind)
SELECT COALESCE((SELECT value FROM {{schema}}cache_meta WHERE key = 'canonical_root'), ''),
       src_id, dst_id, kind
FROM {{schema}}working_edges_pre_root;

DROP TABLE {{schema}}working_edges_pre_root;
