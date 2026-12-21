-- Record the canonical dependency-component manifest for each working symbol
-- so get_summary_context can explain which dependency changed.
ALTER TABLE {{schema}}working_symbols ADD COLUMN dep_manifest TEXT NOT NULL DEFAULT '';
