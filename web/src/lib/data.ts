import type { Report } from "../types/report";
import type { ProjectInfo } from "../types/project";

const DATA_SCRIPT_ID = "goray-data";

export interface ReportSource {
  report: Report;
  live: boolean;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function parseReport(value: unknown): Report | null {
  if (!isRecord(value)) {
    return null;
  }
  if (
    typeof value.repo !== "string" ||
    typeof value.module_path !== "string" ||
    typeof value.generated_at !== "string"
  ) {
    return null;
  }
  if (!isRecord(value.metrics) || !isRecord(value.coverage) || !isRecord(value.graphs)) {
    return null;
  }
  if (
    !Array.isArray(value.hotspots) ||
    !Array.isArray(value.modules) ||
    !Array.isArray(value.packages) ||
    !Array.isArray(value.symbols) ||
    !Array.isArray(value.interfaces) ||
    !Array.isArray(value.tree) ||
    !Array.isArray(value.module_cycles)
  ) {
    return null;
  }
  const graphs = value.graphs;
  if (!isRecord(graphs.modules) || !isRecord(graphs.packages)) {
    return null;
  }
  return value as unknown as Report;
}

export function readEmbeddedReport(): ReportSource | null {
  const element = document.getElementById(DATA_SCRIPT_ID);
  if (!(element instanceof HTMLScriptElement)) {
    return null;
  }
  const raw = (element.textContent ?? "").trim();
  if (raw === "") {
    return null;
  }
  try {
    const report = parseReport(JSON.parse(raw) as unknown);
    if (!report) {
      return null;
    }
    return { report, live: element.dataset.gorayLive === "true" };
  } catch {
    return null;
  }
}

export interface LiveReportResult {
  report: Report;
  etag: string | null;
}

export interface LiveReportOptions {
  etag?: string | null;
  signal?: AbortSignal;
}

export async function fetchLiveReport(options: LiveReportOptions = {}): Promise<LiveReportResult | null> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (options.etag) {
    headers["If-None-Match"] = options.etag;
  }
  const response = await fetch("/api/report", {
    cache: "no-store",
    headers,
    signal: options.signal,
  });
  if (response.status === 304) {
    return null;
  }
  if (!response.ok) {
    throw new Error(`report endpoint returned HTTP ${response.status}`);
  }
  const report = parseReport((await response.json()) as unknown);
  if (!report) {
    throw new Error("report endpoint returned an invalid payload");
  }
  return { report, etag: response.headers.get("ETag") };
}

function parseProjectInfo(value: unknown): ProjectInfo | null {
  if (!isRecord(value)) {
    return null;
  }
  if (
    typeof value.root_dir !== "string" ||
    typeof value.index_state !== "string" ||
    typeof value.switch_enabled !== "boolean" ||
    !Array.isArray(value.recent)
  ) {
    return null;
  }
  return value as unknown as ProjectInfo;
}

export interface ProjectInfoOptions {
  signal?: AbortSignal;
}

export async function fetchProjectInfo(options: ProjectInfoOptions = {}): Promise<ProjectInfo | null> {
  const response = await fetch("/api/project", {
    cache: "no-store",
    headers: { Accept: "application/json" },
    signal: options.signal,
  });
  if (!response.ok) {
    throw new Error(`project endpoint returned HTTP ${response.status}`);
  }
  const info = parseProjectInfo((await response.json()) as unknown);
  if (!info) {
    throw new Error("project endpoint returned an invalid payload");
  }
  return info;
}

export async function switchProject(
  rootDir: string,
  workspace: boolean,
  options: ProjectInfoOptions = {},
): Promise<ProjectInfo> {
  const response = await fetch("/api/project/switch", {
    method: "POST",
    cache: "no-store",
    headers: {
      Accept: "application/json",
      "Content-Type": "application/json",
    },
    body: JSON.stringify({ root_dir: rootDir, workspace }),
    signal: options.signal,
  });
  const body = (await response.json().catch(() => null)) as unknown;
  if (!response.ok) {
    const message =
      isRecord(body) && typeof body.error === "string"
        ? body.error
        : `switch endpoint returned HTTP ${response.status}`;
    throw new Error(message);
  }
  const info = parseProjectInfo(body);
  if (!info) {
    throw new Error("switch endpoint returned an invalid payload");
  }
  return info;
}
