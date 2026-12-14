import { resolveBase } from "./base";
import { ApiError } from "./http";

export interface BackupItem {
  name: string;
  original: string;
  time: string;
  size: number;
}

/** 备份中心可扫描的根目录：docroot、php.allowed_roots、已配置的同步目标目录 */
export interface BackupRoot {
  index: number;
  label: string;
  path: string;
  source: string; // docroot | php_allowed | sync
}

const base = () => resolveBase() + "api/backup";

// 当前选中的扫描根目录：所有接口都带上 root，后端只接受已配置的索引
let rootIndex = 0;
export function setRootIndex(i: number) {
  rootIndex = Number.isFinite(i) && i >= 0 ? i : 0;
}
export function getRootIndex(): number {
  return rootIndex;
}

const rq = (params = "") => (params ? `root=${rootIndex}&${params}` : `root=${rootIndex}`);

async function parseJson(r: Response): Promise<any> {
  const text = await r.text();
  try {
    return JSON.parse(text);
  } catch {
    return { status: "error", message: text };
  }
}

/** 读取可扫描的根目录列表（同步失败时退回空数组，由后端默认 docroot 兜底） */
export async function roots(): Promise<BackupRoot[]> {
  try {
    const r = await fetch(`${base()}/roots`, { credentials: "same-origin" });
    if (!r.ok) return [];
    const d = await r.json();
    return Array.isArray(d?.roots) ? (d.roots as BackupRoot[]) : [];
  } catch {
    return [];
  }
}

export async function list(): Promise<BackupItem[]> {
  const r = await fetch(`${base()}/list?${rq()}`, { credentials: "same-origin" });
  if (!r.ok) throw new Error(await r.text());
  const d = await r.json();
  if (d.status !== "success") throw new Error(d.message || "加载失败");
  return d.items || [];
}

export async function restore(path: string): Promise<string> {
  const r = await fetch(`${base()}/restore?${rq(`path=${encodeURIComponent(path)}`)}`, { method: "POST", credentials: "same-origin" });
  if (!r.ok) throw await ApiError.from(r);
  const d = await parseJson(r);
  if (d.status !== "success") throw new Error(d.message || "回滚失败");
  return d.message;
}

export async function remove(path: string): Promise<string> {
  const r = await fetch(`${base()}/delete?${rq(`path=${encodeURIComponent(path)}`)}`, { method: "POST", credentials: "same-origin" });
  const d = await parseJson(r);
  if (d.status !== "success") throw new Error(d.message || "删除失败");
  return d.message;
}

export async function batchDelete(paths: string[]): Promise<string> {
  const r = await fetch(`${base()}/batch-delete?${rq()}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    credentials: "same-origin",
    body: JSON.stringify({ paths }),
  });
  const d = await parseJson(r);
  if (d.status !== "success") throw new Error(d.message || "批量删除失败");
  return d.message;
}

export async function cleanup(keep: number): Promise<string> {
  const r = await fetch(`${base()}/cleanup?${rq()}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    credentials: "same-origin",
    body: JSON.stringify({ keep }),
  });
  const d = await parseJson(r);
  if (d.status !== "success") throw new Error(d.message || "清理失败");
  return d.message;
}

export function downloadUrl(path: string): string {
  return `${base()}/download?${rq(`path=${encodeURIComponent(path)}`)}`;
}
