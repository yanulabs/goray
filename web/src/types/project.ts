// This file mirrors the JSON returned by GET /api/project and
// POST /api/project/switch on the local goray report server.

export type IndexState =
  | "initializing"
  | "ready"
  | "dirty"
  | "rebuilding"
  | "error"
  | string;

export interface RecentProject {
  root_dir: string;
  workspace: boolean;
}

export interface CacheQuarantineEvent {
  database: string;
  path: string;
  quarantined_path: string;
  reason: string;
}

export interface ProjectInfo {
  root_dir: string;
  workspace: boolean;
  index_state: IndexState;
  indexing: boolean;
  ready: boolean;
  module_path?: string;
  last_error?: string;
  cache_error?: string;
  cache_failures?: number;
  cache_quarantined?: CacheQuarantineEvent[];
  watching?: boolean;
  watch_directories?: number;
  watch_error?: string;
  watch_skipped?: string[];
  // RFC3339 UTC timestamp of the last successful index build.
  last_rebuild_at?: string;
  switch_enabled: boolean;
  previous_root_dir?: string;
  recent: RecentProject[];
}

export function isIndexingState(state: IndexState | null | undefined): boolean {
  return state === "initializing" || state === "rebuilding" || state === "dirty";
}
