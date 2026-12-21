-- Preserve the dependency manifest captured when a summary was written so
-- staleness reasons can distinguish signature, behavior, and implementation
-- set changes. Legacy rows keep an empty manifest and fall back to generic
-- deps_changed reasons.
ALTER TABLE {{schema}}symbol_history ADD COLUMN last_dep_manifest TEXT NOT NULL DEFAULT '';
