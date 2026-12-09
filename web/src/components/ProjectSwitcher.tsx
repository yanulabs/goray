import { ChevronDown, Folder, Loader2 } from "lucide-react";
import { useEffect, useRef, useState } from "react";

import { isIndexingState, type ProjectInfo } from "../types/project";

export interface ProjectSwitcherProps {
  project: ProjectInfo | null;
  busy: boolean;
  error: string | null;
  onSwitch: (rootDir: string, workspace: boolean) => Promise<void>;
}

function rootLabel(path: string): string {
  const trimmed = path.replace(/[\\/]+$/, "");
  const cut = Math.max(trimmed.lastIndexOf("/"), trimmed.lastIndexOf("\\"));
  return cut >= 0 ? trimmed.slice(cut + 1) : trimmed;
}

function stateTone(project: ProjectInfo): string {
  if (project.index_state === "error") {
    return "bg-red-500";
  }
  if (isIndexingState(project.index_state)) {
    return "animate-pulse bg-amber-500";
  }
  return "bg-emerald-500";
}

export function ProjectSwitcher({ project, busy, error, onSwitch }: ProjectSwitcherProps) {
  const [open, setOpen] = useState(false);
  const [rootDir, setRootDir] = useState(project?.root_dir ?? "");
  const [workspace, setWorkspace] = useState(project?.workspace ?? false);
  const [localError, setLocalError] = useState<string | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) {
      setRootDir(project?.root_dir ?? "");
      setWorkspace(project?.workspace ?? false);
      setLocalError(null);
    }
  }, [open, project?.root_dir, project?.workspace]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const onPointerDown = (event: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  if (project === null) {
    return null;
  }

  const switchEnabled = project.switch_enabled;
  const recent = project.recent.filter(
    (entry) => entry.root_dir !== project.root_dir || entry.workspace !== project.workspace,
  );
  const shownError = localError ?? error;

  const submit = async (target: string, targetWorkspace: boolean) => {
    if (!switchEnabled || busy) {
      return;
    }
    setLocalError(null);
    try {
      await onSwitch(target, targetWorkspace);
      setOpen(false);
    } catch (switchError) {
      setLocalError(switchError instanceof Error ? switchError.message : String(switchError));
    }
  };

  return (
    <div ref={containerRef} className="relative">
      <button
        type="button"
        onClick={() => setOpen((current) => !current)}
        aria-haspopup="dialog"
        aria-expanded={open}
        title={`${project.root_dir} (${project.index_state})`}
        className="inline-flex h-7 max-w-[15rem] items-center gap-1.5 rounded border border-zinc-200 bg-white px-2 font-mono text-[10px] text-zinc-600 hover:border-zinc-300 hover:bg-zinc-50 dark:border-zinc-800 dark:bg-zinc-950 dark:text-zinc-300 dark:hover:border-zinc-700 dark:hover:bg-zinc-900"
      >
        <Folder size={12} className="shrink-0" />
        <span className="truncate">{rootLabel(project.root_dir) || project.root_dir}</span>
        {isIndexingState(project.index_state) ? (
          <Loader2 size={11} className="shrink-0 animate-spin text-amber-500" />
        ) : (
          <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${stateTone(project)}`} />
        )}
        <ChevronDown size={11} className="shrink-0" />
      </button>

      {open ? (
        <div
          role="dialog"
          aria-label="Switch project"
          className="absolute right-0 top-full z-50 mt-1 w-80 rounded border border-zinc-200 bg-white p-3 shadow-xl dark:border-zinc-700 dark:bg-zinc-950"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="font-mono text-[10px] font-semibold uppercase tracking-wide text-zinc-500 dark:text-zinc-400">
              Active project
            </span>
            <span className="font-mono text-[9px] uppercase tracking-wide text-zinc-500 dark:text-zinc-400">
              {project.index_state}
              {project.workspace ? " · workspace" : ""}
            </span>
          </div>
          <p className="mt-1 break-all font-mono text-[10px] leading-4 text-zinc-700 dark:text-zinc-300">
            {project.root_dir || "(unknown)"}
          </p>
          {project.module_path ? (
            <p className="mt-0.5 truncate font-mono text-[9px] text-zinc-500 dark:text-zinc-500">
              {project.module_path}
            </p>
          ) : null}
          {project.last_error ? (
            <p className="mt-1 rounded border border-red-200 bg-red-50 px-2 py-1 font-mono text-[9px] text-red-700 dark:border-red-900 dark:bg-red-950 dark:text-red-300">
              {project.last_error}
            </p>
          ) : null}

          {recent.length > 0 ? (
            <div className="mt-3">
              <p className="font-mono text-[9px] uppercase tracking-wide text-zinc-500 dark:text-zinc-500">
                Recent
              </p>
              <div className="mt-1 space-y-0.5">
                {recent.map((entry) => (
                  <button
                    key={`${entry.root_dir}:${entry.workspace}`}
                    type="button"
                    disabled={!switchEnabled || busy}
                    onClick={() => void submit(entry.root_dir, entry.workspace)}
                    title={entry.root_dir}
                    className="flex w-full items-center gap-1.5 rounded px-1.5 py-1 text-left font-mono text-[10px] text-zinc-600 hover:bg-zinc-100 disabled:cursor-not-allowed disabled:opacity-50 dark:text-zinc-300 dark:hover:bg-zinc-900"
                  >
                    <Folder size={11} className="shrink-0" />
                    <span className="truncate">{rootLabel(entry.root_dir)}</span>
                    {entry.workspace ? (
                      <span className="ml-auto shrink-0 text-[8px] uppercase text-zinc-400">ws</span>
                    ) : null}
                  </button>
                ))}
              </div>
            </div>
          ) : null}

          <form
            className="mt-3 border-t border-zinc-200 pt-3 dark:border-zinc-800"
            onSubmit={(event) => {
              event.preventDefault();
              const target = rootDir.trim();
              if (target === "") {
                setLocalError("root_dir is required");
                return;
              }
              void submit(target, workspace);
            }}
          >
            <label
              htmlFor="goray-project-root"
              className="font-mono text-[9px] uppercase tracking-wide text-zinc-500 dark:text-zinc-500"
            >
              Switch to path
            </label>
            <input
              id="goray-project-root"
              value={rootDir}
              onChange={(event) => setRootDir(event.target.value)}
              placeholder="/absolute/path/to/repo"
              disabled={!switchEnabled || busy}
              className="mt-1 h-7 w-full rounded border border-zinc-200 bg-white px-2 font-mono text-[10px] text-zinc-700 outline-none placeholder:text-zinc-400 focus:border-zinc-400 disabled:cursor-not-allowed disabled:opacity-50 dark:border-zinc-800 dark:bg-zinc-950 dark:text-zinc-200 dark:focus:border-zinc-600"
            />
            <div className="mt-2 flex items-center justify-between gap-2">
              <label className="flex items-center gap-1.5 font-mono text-[10px] text-zinc-600 dark:text-zinc-400">
                <input
                  type="checkbox"
                  checked={workspace}
                  onChange={(event) => setWorkspace(event.target.checked)}
                  disabled={!switchEnabled || busy}
                  className="h-3 w-3"
                />
                go.work workspace
              </label>
              <button
                type="submit"
                disabled={!switchEnabled || busy}
                className="inline-flex h-6 items-center gap-1.5 rounded border border-zinc-300 bg-zinc-900 px-2 font-mono text-[10px] text-white hover:bg-zinc-700 disabled:cursor-not-allowed disabled:opacity-50 dark:border-zinc-600 dark:bg-zinc-100 dark:text-zinc-900 dark:hover:bg-zinc-300"
              >
                {busy ? <Loader2 size={10} className="animate-spin" /> : null}
                switch
              </button>
            </div>
          </form>

          {!switchEnabled ? (
            <p className="mt-2 font-mono text-[9px] leading-4 text-amber-700 dark:text-amber-400">
              Switching is disabled for this bind. Restart with --report-switch to enable it.
            </p>
          ) : null}
          {shownError ? (
            <p className="mt-2 break-words rounded border border-red-200 bg-red-50 px-2 py-1 font-mono text-[9px] text-red-700 dark:border-red-900 dark:bg-red-950 dark:text-red-300">
              {shownError}
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
