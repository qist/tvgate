import { useCallback, useEffect, useRef, useState } from "react";
import { Play, Plus, RefreshCw, Save, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { AsyncActionButton } from "@/components/config/async-action-button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import * as api from "@/api/sync";
import type { SyncEntry } from "@/api/sync";

function Field({ label, children, className }: { label: string; children: React.ReactNode; className?: string }) {
  return (
    <div className={className}>
      <Label className="mb-1 block text-xs text-muted-foreground">{label}</Label>
      {children}
    </div>
  );
}

function Check({ label, checked, onChange }: { label: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <label className="flex cursor-pointer items-center gap-2 text-sm">
      <input type="checkbox" className="accent-[hsl(var(--primary))]" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      {label}
    </label>
  );
}

export function SyncPage() {
  const [entries, setEntries] = useState<SyncEntry[]>(() => [api.defaultEntry()]);
  const [allowedRoots, setAllowedRoots] = useState<string[]>([]);
  const [note, setNote] = useState<{ type: "ok" | "err"; msg: string } | null>(null);
  const [branches, setBranches] = useState<Record<number, string[]>>({});
  const [branchLoading, setBranchLoading] = useState<Record<number, boolean>>({});
  const [saving, setSaving] = useState(false);
  const timerRef = useRef<number | null>(null);

  const notify = useCallback((type: "ok" | "err", msg: string) => {
    setNote({ type, msg });
    setTimeout(() => setNote(null), 3500);
  }, []);

  const load = useCallback(async () => {
    try {
      const [data, roots] = await Promise.all([
        api.loadConfig(),
        api.loadAllowedRoots().catch(() => [] as string[]),
      ]);
      setAllowedRoots(roots);
      const list = Array.isArray(data) && data.length ? data.map((e) => ({ ...api.defaultEntry(), ...e })) : [api.defaultEntry()];
      setEntries(list);
      list.forEach((e, i) => {
        if (e.repo) doFetchBranches(i, e);
      });
    } catch (e) {
      setEntries([api.defaultEntry()]);
      notify("err", "加载配置失败: " + (e as Error).message);
    }
  }, [notify]);

  useEffect(() => {
    load();
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, [load]);

  const onChange = (i: number, patch: Partial<SyncEntry>) =>
    setEntries((list) => list.map((e, j) => (j === i ? { ...e, ...patch } : e)));

  const doFetchBranches = async (i: number, e: SyncEntry) => {
    if (!e.repo) return;
    setBranchLoading((s) => ({ ...s, [i]: true }));
    try {
      const list = await api.fetchBranches({ type: e.type, host: e.host, repo: e.repo, token: e.token });
      setBranches((s) => ({ ...s, [i]: list }));
      if (list.length && !list.includes(e.branch)) onChange(i, { branch: list[0] });
    } catch {
      /* 拉取失败保留手动值 */
    } finally {
      setBranchLoading((s) => ({ ...s, [i]: false }));
    }
  };

  const scheduleFetch = (i: number) => {
    if (timerRef.current) clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => doFetchBranches(i, entries[i]), 600);
  };

  const addEntry = () => setEntries((list) => [...list, api.defaultEntry()]);
  const removeEntry = (i: number) => setEntries((list) => list.filter((_, j) => j !== i));

  const [pendingDelete, setPendingDelete] = useState<number | null>(null);
  const askDelete = (i: number) => setPendingDelete(i);

  const addProtect = (i: number) => onChange(i, { protect: [...(entries[i].protect || []), ""] });
  const setProtect = (i: number, pi: number, v: string) =>
    onChange(i, { protect: entries[i].protect.map((p, j) => (j === pi ? v : p)) });
  const removeProtect = (i: number, pi: number) =>
    onChange(i, { protect: entries[i].protect.filter((_, j) => j !== pi) });

  const addExclude = (i: number) => onChange(i, { exclude: [...(entries[i].exclude || []), ""] });
  const setExclude = (i: number, pi: number, v: string) =>
    onChange(i, { exclude: entries[i].exclude.map((p, j) => (j === pi ? v : p)) });
  const removeExclude = (i: number, pi: number) =>
    onChange(i, { exclude: entries[i].exclude.filter((_, j) => j !== pi) });

  const runSync = async (i: number, e: SyncEntry) => {
    try {
      const msg = await api.syncNow({ index: i, repo: e.repo.trim(), branch: e.branch.trim() });
      notify("ok", msg);
    } catch (err) {
      notify("err", "同步失败: " + (err as Error).message);
    }
  };

  const save = async () => {
    setSaving(true);
    const clean = entries
      .map((e) => ({
        name: (e.name || "").trim(),
        enabled: !!e.enabled,
        type: (e.type || "github").trim() || "github",
        host: (e.host || "").trim(),
        repo: (e.repo || "").trim(),
        branch: (e.branch || "main").trim() || "main",
        token: e.token || "",
        interval: (e.interval || "60s").trim() || "60s",
        timeout: (e.timeout || "15s").trim() || "15s",
        repo_path: (e.repo_path || ".").trim() || ".",
        local_path: (e.local_path || "tvbox").trim() || "tvbox",
        only_php: !!e.only_php,
        backup: e.backup !== false,
        delete: !!e.delete,
        protect: (e.protect || []).filter((p) => p.trim() !== ""),
        exclude: (e.exclude || []).filter((p) => p.trim() !== ""),
      }))
      .filter((e) => e.repo !== "");
    // 允许保存空列表：删掉最后一个仓库后需要能把 sync: [] 落盘（后端按空列表停止同步）
    try {
      await api.saveConfig(clean);
      notify("ok", "配置保存成功，同步模块将自动重启");
      await load();
    } catch (e) {
      notify("err", "保存失败: " + (e as Error).message);
    } finally {
      setSaving(false);
    }
  };

  const saveAllowedRoots = async () => {
    try {
      const clean = allowedRoots.map((p) => p.trim()).filter((p) => p !== "");
      await api.saveAllowedRoots(clean);
      notify("ok", "放行根目录已保存，同步模块将自动重启");
      await load();
    } catch (e) {
      notify("err", "保存放行根目录失败: " + (e as Error).message);
    }
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h1 className="text-xl font-semibold">仓库同步</h1>
        <div className="flex gap-2">
          <AsyncActionButton variant="outline" size="sm" action={load} busyText="加载中…">
            <RefreshCw className="mr-1 h-4 w-4" /> 重新加载
          </AsyncActionButton>
          <Button size="sm" onClick={addEntry}>
            <Plus className="mr-1 h-4 w-4" /> 添加仓库
          </Button>
          <Button size="sm" variant="outline" onClick={save} disabled={saving}>
            <Save className="mr-1 h-4 w-4" /> {saving ? "保存中..." : "保存全部"}
          </Button>
        </div>
      </div>

      {note && (
        <div className={`rounded-lg border px-3 py-2 text-sm ${note.type === "ok" ? "border-primary/30 bg-primary/10 text-primary" : "border-destructive/30 bg-destructive/10 text-destructive"}`}>
          {note.msg}
        </div>
      )}

      <Card>
        <CardContent className="space-y-2 p-3">
          <div>
            <Label className="text-xs text-muted-foreground">绝对路径放行根目录（sync_allowed_roots）</Label>
            <p className="text-xs text-muted-foreground">
              仅当仓库的 local_path 使用绝对路径且位于 /usr 等系统目录时需要，例如 /usr/share/nginx/html。
              磁盘根 /、/etc、/root、/proc、隐藏目录等仍始终禁止。
            </p>
          </div>
          <div className="space-y-1.5">
            {allowedRoots.map((p, i) => (
              <div key={i} className="flex gap-1.5">
                <Input
                  value={p}
                  onChange={(ev) => setAllowedRoots((list) => list.map((x, j) => (j === i ? ev.target.value : x)))}
                  placeholder="/usr/share/nginx/html"
                />
                <Button
                  size="icon"
                  variant="ghost"
                  className="h-9 w-9 shrink-0"
                  onClick={() => setAllowedRoots((list) => list.filter((_, j) => j !== i))}
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              </div>
            ))}
          </div>
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" onClick={() => setAllowedRoots((list) => [...list, ""])}>
              <Plus className="mr-1 h-4 w-4" /> 添加放行目录
            </Button>
            <AsyncActionButton size="sm" variant="outline" action={saveAllowedRoots} busyText="保存中…">
              <Save className="mr-1 h-4 w-4" /> 保存放行目录
            </AsyncActionButton>
          </div>
        </CardContent>
      </Card>

      {entries.map((e, i) => (
        <Card key={i}>
          <CardContent className="p-0">
            <div className="flex items-center justify-between border-b px-3 py-2">
              <span className="font-semibold">
                仓库 {i + 1}：{e.name || e.repo || "(未命名)"}
              </span>
              <div className="flex items-center gap-1">
                <AsyncActionButton
                  size="sm"
                  variant="outline"
                  busyText="同步中…"
                  disabled={!e.enabled || !e.repo}
                  title={e.enabled ? "使用已保存配置立即同步一次" : "请先启用并保存该仓库"}
                  action={() => runSync(i, e)}
                >
                  <Play className="mr-1 h-4 w-4" /> 立即同步
                </AsyncActionButton>
                <Button size="sm" variant="ghost" onClick={() => askDelete(i)}>
                  <Trash2 className="h-4 w-4" /> 删除
                </Button>
              </div>
            </div>
            <div className="grid grid-cols-1 gap-3 p-3 md:grid-cols-2">
              <Field label="名称（可选标识）">
                <Input value={e.name} onChange={(ev) => onChange(i, { name: ev.target.value })} placeholder="例如: tvbox" />
              </Field>
              <div className="flex items-end gap-6 pb-1">
                <Check label="启用" checked={!!e.enabled} onChange={(v) => onChange(i, { enabled: v })} />
              </div>
              <Field label="仓库类型">
                <select className="h-9 w-full rounded-[var(--radius)] border border-input bg-background px-2 text-sm" value={e.type} onChange={(ev) => { onChange(i, { type: ev.target.value }); scheduleFetch(i); }}>
                  <option value="github">GitHub</option>
                  <option value="gitlab">GitLab</option>
                  <option value="gitee">Gitee</option>
                </select>
              </Field>
              <Field label="仓库标识（owner/repo）">
                <Input value={e.repo} onChange={(ev) => { onChange(i, { repo: ev.target.value }); scheduleFetch(i); }} placeholder="例如: qist/tvbox" />
              </Field>
              <Field label="同步分支">
                <div className="flex gap-1.5">
                  <select
                    className="h-9 w-full rounded-[var(--radius)] border border-input bg-background px-2 text-sm"
                    value={e.branch}
                    onChange={(ev) => onChange(i, { branch: ev.target.value })}
                  >
                    {(branches[i]?.length ? branches[i] : [e.branch])
                      .filter((v, idx, arr) => arr.indexOf(v) === idx)
                      .map((b) => (
                        <option key={b} value={b}>{b}</option>
                      ))}
                  </select>
                  <Button size="icon" variant="outline" className="h-9 w-9 shrink-0" disabled={!e.repo || branchLoading[i]} onClick={() => doFetchBranches(i, e)} title="刷新分支">
                    <RefreshCw className={`h-4 w-4 ${branchLoading[i] ? "animate-spin" : ""}`} />
                  </Button>
                </div>
              </Field>
              <Field label="自建实例地址（host，可选）" className="md:col-span-2">
                <Input value={e.host} onChange={(ev) => { onChange(i, { host: ev.target.value }); scheduleFetch(i); }} placeholder="自建 GitLab: https://git.内网 或 Gitee: https://gitee.com（留空 = 平台默认）" />
              </Field>
              <Field label="访问令牌（PAT，公开仓库可留空）" className="md:col-span-2">
                <Input value={e.token} onChange={(ev) => { onChange(i, { token: ev.target.value }); scheduleFetch(i); }} placeholder="已保存令牌以 ******** 显示，不回显；填写新值保存后生效" />
              </Field>
              <Field label="轮询间隔">
                <Input value={e.interval} onChange={(ev) => onChange(i, { interval: ev.target.value })} placeholder="例如: 60s（最小 10s）" />
              </Field>
              <Field label="请求超时">
                <Input value={e.timeout} onChange={(ev) => onChange(i, { timeout: ev.target.value })} placeholder="例如: 15s" />
              </Field>
              <Field label="仓库内源目录（repo_path）">
                <Input value={e.repo_path} onChange={(ev) => onChange(i, { repo_path: ev.target.value })} placeholder="例如: .（仓库根）" />
              </Field>
              <Field label="本地目标（local_path）">
                <Input value={e.local_path} onChange={(ev) => onChange(i, { local_path: ev.target.value })} placeholder="例如: tvbox（docroot/tvbox）或 /opt/nginx/conf/waf" />
                <p className="mt-1 text-xs text-muted-foreground">相对路径锚定 php docroot；绝对路径需通过安全校验（禁止 /、/etc、/root、隐藏目录等），并解析符号链接。</p>
              </Field>
              <div className="flex flex-wrap items-center gap-x-6 gap-y-2 md:col-span-2">
                <Check label="仅同步 PHP 文件" checked={!!e.only_php} onChange={(v) => onChange(i, { only_php: v })} />
                <Check label="覆盖/删除前备份" checked={e.backup !== false} onChange={(v) => onChange(i, { backup: v })} />
                <Check label="远端删除时本地也删除" checked={!!e.delete} onChange={(v) => onChange(i, { delete: v })} />
              </div>
              <div className="space-y-1 md:col-span-2">
                <Label className="text-xs text-muted-foreground">本地保护清单（protect，永不覆盖/删除）</Label>
                <div className="space-y-1.5">
                  {(e.protect || []).map((p, pi) => (
                    <div key={pi} className="flex gap-1.5">
                      <Input value={p} onChange={(ev) => setProtect(i, pi, ev.target.value)} placeholder="相对 local_path 的路径" />
                      <Button size="icon" variant="ghost" className="h-9 w-9 shrink-0" onClick={() => removeProtect(i, pi)}>
                        <Trash2 className="h-4 w-4" />
                      </Button>
                    </div>
                  ))}
                </div>
                <Button size="sm" variant="outline" onClick={() => addProtect(i)}>
                  <Plus className="mr-1 h-4 w-4" /> 添加保护路径
                </Button>
                <p className="text-xs text-muted-foreground">相对 local_path 的路径列表，支持目录前缀。设备私有文件（如 tv.txt）或整个目录（private/）加入后同步永不覆盖、永不删除。</p>
              </div>
              <div className="space-y-1 md:col-span-2">
                <Label className="text-xs text-muted-foreground">排除清单（exclude，命中项不同步）</Label>
                <div className="space-y-1.5">
                  {(e.exclude || []).map((p, pi) => (
                    <div key={pi} className="flex gap-1.5">
                      <Input value={p} onChange={(ev) => setExclude(i, pi, ev.target.value)} placeholder="例如 vendor/ 或 *.tmp 或 cache/*" />
                      <Button size="icon" variant="ghost" className="h-9 w-9 shrink-0" onClick={() => removeExclude(i, pi)}>
                        <Trash2 className="h-4 w-4" />
                      </Button>
                    </div>
                  ))}
                </div>
                <Button size="sm" variant="outline" onClick={() => addExclude(i)}>
                  <Plus className="mr-1 h-4 w-4" /> 添加排除路径
                </Button>
                <p className="text-xs text-muted-foreground">
                  命中文件/目录不会下载、覆盖或删除，也不写入同步记录。支持目录前缀（vendor/，含子目录）与通配符（*.tmp、cache/*）；路径相对同步内容根（与 local_path 下结构一致）。
                </p>
              </div>
            </div>
          </CardContent>
        </Card>
      ))}

      {pendingDelete !== null && (
        <ConfirmDialog
          title="确认删除仓库"
          description={`确定删除仓库 ${pendingDelete + 1}「${entries[pendingDelete]?.name || entries[pendingDelete]?.repo || "(未命名)"}」吗？删除后需点击保存才会生效。`}
          onConfirm={() => {
            removeEntry(pendingDelete);
            setPendingDelete(null);
          }}
          onClose={() => setPendingDelete(null)}
        />
      )}
    </div>
  );
}