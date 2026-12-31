import { useCallback, useEffect, useState } from "react";
import { Link2, Tv, Save } from "lucide-react";
import { AsyncActionButton } from "@/components/config/async-action-button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { getPlayer, savePlayer, type PlayerConfig } from "@/api/player";
import { appendGlobalToken, getGlobalAuth, type AuthConfig } from "@/api/globalauth";

function Field({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <Label>{label}</Label>
      {children}
      {hint && <p className="text-xs text-muted-foreground">{hint}</p>}
    </div>
  );
}

/** 多订阅源文本框 ↔ 列表：一行一个源；空行与首尾空白忽略。 */
function parseSources(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line !== "");
}

export function PlayerPage() {
  const [cfg, setCfg] = useState<PlayerConfig | null>(null);
  /** 多订阅源用多行文本框编辑（一行一个），保存时转成数组提交 */
  const [subsText, setSubsText] = useState("");
  /** 多 EPG 来源同上（一行一个） */
  const [epgsText, setEpgsText] = useState("");
  /** 多台标来源同上（一行一个） */
  const [logosText, setLogosText] = useState("");
  const [notice, setNotice] = useState<{ type: "ok" | "err"; msg: string } | null>(null);
  const [copied, setCopied] = useState(false);
  // 全局授权配置：启用 global_auth 后，/pp 与 /api/player/* 都要带令牌，
  // 分享出去的外链不带令牌就是 403，所以这里按配置的参数名补签。
  const [globalAuth, setGlobalAuth] = useState<AuthConfig | null>(null);
  useEffect(() => {
    let alive = true;
    getGlobalAuth()
      .then((c) => {
        if (alive) setGlobalAuth(c);
      })
      .catch(() => {
        // 读不到就按未启用处理：此时服务端也不校验令牌
      });
    return () => {
      alive = false;
    };
  }, []);
  // 独立播放入口外链（跟随当前访问的 host:port）。只展示 /pp——
  // 它是不暴露后台路径的公开地址，可直接分享给电视/手机/其他播放器。
  const externalLink = appendGlobalToken(`${window.location.origin}/pp`, globalAuth);
  // 对外 EPG 接口地址：可原样填到别的播放器当 EPG 源（{name} 由对方按频道名填充）
  const epgEndpoint = appendGlobalToken(`${window.location.origin}/api/player/epg?ch={name}&date={date}`, globalAuth);
  // 对外 XMLTV 接口（整份/单频道 XML/XML.gz）
  const epgXmlEndpoint = appendGlobalToken(`${window.location.origin}/api/player/epg.xml.gz`, globalAuth);
  // 对外台标接口（按频道名查询）
  const logoEndpoint = appendGlobalToken(`${window.location.origin}/api/player/logo?ch={name}`, globalAuth);

  const copyExternal = async () => {
    // HTTP 局域网环境无 navigator.clipboard（非安全上下文），退化为 execCommand
    try {
      if (navigator.clipboard) {
        await navigator.clipboard.writeText(externalLink);
      } else {
        const ta = document.createElement("textarea");
        ta.value = externalLink;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        document.execCommand("copy");
        document.body.removeChild(ta);
      }
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch {
      setNotice({ type: "err", msg: `复制失败，请手动复制：${externalLink}` });
      setTimeout(() => setNotice(null), 6000);
    }
  };

  const refresh = useCallback(async () => {
    const next = await getPlayer();
    setCfg(next);
    setSubsText(next.subscriptions.join("\n"));
    setEpgsText(next.epgs.join("\n"));
    setLogosText(next.logos.join("\n"));
  }, []);
  useEffect(() => {
    refresh();
  }, [refresh]);

  if (!cfg) return <div className="text-sm text-muted-foreground">加载中…</div>;

  const save = async () => {
    const subscriptions = parseSources(subsText);
    if (cfg.enabled && !cfg.subscription.trim() && subscriptions.length === 0) {
      setNotice({ type: "err", msg: "启用时至少要有一个订阅源（单源或多订阅源任填一处）" });
      setTimeout(() => setNotice(null), 4000);
      return;
    }
    try {
      await savePlayer({ ...cfg, subscriptions, epgs: parseSources(epgsText), logos: parseSources(logosText), subscription: cfg.subscription.trim(), epg: cfg.epg.trim(), logo: cfg.logo.trim(), logo_dir: cfg.logo_dir.trim(), update_interval: cfg.update_interval.trim(), ua: cfg.ua.trim() });
      setNotice({ type: "ok", msg: "配置保存成功，热加载将自动刷新" });
      setTimeout(refresh, 6500);
    } catch (e) {
      setNotice({ type: "err", msg: (e as Error).message });
    }
    setTimeout(() => setNotice(null), 4000);
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h1 className="text-xl font-semibold">H5 播放器配置</h1>
        <div className="flex flex-wrap items-center gap-2">
          <AsyncActionButton variant="secondary" action={refresh} busyText="加载中…">重新加载</AsyncActionButton>
          <AsyncActionButton action={save} busyText="保存中…"><Save className="mr-1 h-4 w-4" />保存配置</AsyncActionButton>
          <button
            type="button"
            onClick={copyExternal}
            className="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-sm transition-colors"
            title="复制独立播放入口外链（可分享给电视/手机，不含后台路径）"
          >
            <Link2 className="h-4 w-4" aria-hidden="true" />
            {copied ? "已复制" : "复制外链"}
          </button>
          <a
            href={appendGlobalToken("player", globalAuth)}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex items-center gap-1.5 rounded-lg border border-violet-500/30 bg-violet-500/10 px-3 py-1.5 text-violet-700 text-sm transition-colors hover:bg-violet-500/20 dark:border-violet-300/30 dark:bg-violet-300/10 dark:text-violet-200 dark:hover:bg-violet-300/20"
            title="在新标签页打开 H5 播放页"
          >
            <Tv className="h-4 w-4" aria-hidden="true" />
            打开播放页观看
          </a>
        </div>
      </div>
      {cfg.enabled && (
        <div className="flex flex-wrap items-center gap-2 rounded-lg border border-violet-500/15 bg-violet-500/5 px-3 py-2 text-xs dark:border-violet-300/15 dark:bg-violet-300/5">
          <span className="text-muted-foreground">外链（分享给电视/手机，不含后台路径）：</span>
          <code className="font-mono text-violet-700 dark:text-violet-200">{externalLink}</code>
          <code className="text-muted-foreground">/pp/&lt;频道key&gt;</code>
        </div>
      )}
      {notice && (
        <div className={`rounded-lg border px-3 py-2 text-sm ${notice.type === "ok" ? "border-primary/30 bg-primary/10 text-primary" : "border-destructive/30 bg-destructive/10 text-destructive"}`}>
          {notice.msg}
        </div>
      )}
      <Card>
        <CardHeader><CardTitle className="text-base">基本配置</CardTitle></CardHeader>
        <CardContent className="space-y-4">
          <div className="flex items-center gap-2">
            <Switch checked={cfg.enabled} onCheckedChange={(v) => setCfg({ ...cfg, enabled: v })} />
            <span className="text-sm">启用播放器模块</span>
          </div>
          <div className="flex items-center gap-2">
            <Switch checked={cfg.android_autoplay} onCheckedChange={(v) => setCfg({ ...cfg, android_autoplay: v })} />
            <span className="text-sm">安卓设备启动进入播放页</span>
          </div>
          <p className="text-xs text-muted-foreground">YAML 标记位（player.android_autoplay）：安卓客户端 App 读取该标记自行控制启动是否进入播放页；未配置默认不进入，显式开启后才自动进入。本服务不做任何行为控制。</p>
          <p className="text-xs text-muted-foreground">开启后挂载 /api/player/channels、/player/&lt;key&gt;、/api/player/epg、/api/player/epg.xml(.gz)、/api/player/logo 与播放页 /web/player；/pp/ 为独立播放页入口（不跳转、不暴露后台路径）</p>
          <Field label="订阅源" hint="M3U 或 逗号TXT；此地址 = 允许拉取的源白名单，真实流地址不外露。本栏也可直接写多个源（换行/逗号/分号分隔），更多源建议填下方「多订阅源」">
            <Input
              className="font-mono"
              value={cfg.subscription}
              onChange={(e) => setCfg({ ...cfg, subscription: e.target.value })}
              placeholder="https://&lt;your-domain&gt;/sub.m3u 或本地文件路径"
            />
            <div className="mt-2 space-y-1.5 rounded-lg border border-violet-900/10 bg-violet-50/40 p-3 text-xs leading-5 text-muted-foreground dark:border-violet-100/10 dark:bg-violet-300/5">
              <p className="font-medium text-foreground">支持的订阅源地址写法：</p>
              <ul className="list-inside list-disc space-y-0.5">
                <li><code className="font-mono text-violet-700 dark:text-violet-200">https://… / http://…</code> — 远程订阅 URL</li>
                <li><code className="font-mono text-violet-700 dark:text-violet-200">/opt/tvgate/tv.txt</code> — 本地绝对路径</li>
                <li><code className="font-mono text-violet-700 dark:text-violet-200">file:///opt/tvgate/tv.txt</code> — file:// 前缀本地路径</li>
                <li><code className="font-mono text-violet-700 dark:text-violet-200">php://sub/tv.txt</code> — 相对 PHP docroot（也可 http://&lt;host&gt;/php/sub.php?id=x）</li>
                <li>
                  <code className="font-mono text-violet-700 dark:text-violet-200">php://xxx.php?id=all</code> /{" "}
                  <code className="font-mono text-violet-700 dark:text-violet-200">php://php/xxx.php?id=all</code>
                  {" "}— <b className="text-foreground">脚本源</b>：由内嵌 phpgo 直接执行该脚本（不走 HTTP 回环），脚本输出即订阅内容；脚本返回 302 到 http(s) 地址时自动跟随一次
                </li>
                <li><code className="font-mono text-violet-700 dark:text-violet-200">tv.txt</code> / <code className="font-mono text-violet-700 dark:text-violet-200">sub</code> — 裸相对路径，基准为 docroot</li>
              </ul>
              <p className="pt-1">
                以上写法均可指向<b className="text-foreground">目录</b>（如 <code className="font-mono">/www/tv/</code>、<code className="font-mono">php://tv/</code>）：
                递归收集其中 <code className="font-mono">.txt</code> / <code className="font-mono">.m3u</code> / <code className="font-mono">.m3u8</code>
                （跳过隐藏文件），按路径名排序逐文件解析后合并，同 URL 自动去重，单文件上限 64MB。
                内容以 <code className="font-mono">#EXTM3U</code> 开头按 M3U 解析，否则按逗号 TXT 解析（详见 <code className="font-mono">doc/PLAYER.md</code>）。
              </p>
            </div>
          </Field>
          <Field
            label="多订阅源（可选，一行一个）"
            hint="与上方「订阅源」合并解析：先解析订阅源，再按顺序解析这里的每一项（同一地址只解析一次）。写法与订阅源完全相同（URL / 绝对路径 / file:// / php:// / docroot 相对路径，也可指向目录）。单个源拉取失败只跳过它自己，其余源照常加载；全部失败时保留上一次的频道表。保存后热加载自动生效，无需重启。"
          >
            <textarea
              className="flex min-h-[5.5rem] w-full rounded-[var(--radius)] border border-input bg-background px-3 py-2 font-mono text-sm text-foreground placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              value={subsText}
              onChange={(e) => setSubsText(e.target.value)}
              spellCheck={false}
              placeholder={"php://xxx.php?id=all\n/opt/tvgate/tv2.txt\n/www/tv/"}
            />
          </Field>
          <Field label="txt 订阅的 EPG 模板（可选）" hint="含 {name}=频道名、{date}=日期（按 YYYY-MM-DD 填充，如 epg.112114.xyz 只认这种）；也可填固定 XMLTV URL（如 xxx.xml.gz，整份节目单按频道名匹配、gzip 自动识别、301/302 自动跟随）；多项用换行/分号/逗号分隔或填下方「多 EPG 来源」；M3U 订阅用 x-tvg-url 的 XMLTV，无需填此项">
            <Input
              className="font-mono"
              value={cfg.epg}
              onChange={(e) => setCfg({ ...cfg, epg: e.target.value })}
              placeholder="https://epg.&lt;your-domain&gt;/?ch={name}&date={date}"
            />
          </Field>
          <Field
            label="多 EPG 来源（可选，一行一个）"
            hint="与上方 EPG 来源合并使用：整份 XMLTV（xml/xml.gz）全部下载解析后按频道合并节目单，模板（含 {name}/{date}）按序逐频道请求后合并；同档节目取靠前来源，某来源失效只少它那份数据。两类来源互补——xml 里没有的频道会用模板源补，反之亦然。保存后热加载自动生效（订阅刷新时一并重拉）。"
          >
            <textarea
              className="flex min-h-[5.5rem] w-full rounded-[var(--radius)] border border-input bg-background px-3 py-2 font-mono text-sm text-foreground placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              value={epgsText}
              onChange={(e) => setEpgsText(e.target.value)}
              spellCheck={false}
              placeholder={"http://epg.51zmt.top:8000/e1.xml.gz\nhttps://epg.example.com/e.xml.gz\nhttps://epg.example.com/?ch={name}&date={date}"}
            />
          </Field>
          <Field
            label="对外 EPG 接口（可填到其它播放器当 EPG 源）"
            hint={`本机同时提供标准查询接口：${epgEndpoint}（key= 为播放器内部用法；ch= 可填频道名或 tvg-id，第三方无需知道订阅格式）。响应为 112114 兼容形态（channel_name/epg_data，时间为 HH:MM）。另提供 XMLTV 直出接口：${epgXmlEndpoint}（支持 ch/name 单频道与 date 过滤，把 .gz 去掉即未压缩 XML）。接口受全局 token 保护（与其它 /api 一致）。`}
          >
            <Input className="font-mono" readOnly value={epgEndpoint} onFocus={(e) => e.currentTarget.select()} />
            <Input className="mt-1.5 font-mono" readOnly value={epgXmlEndpoint} onFocus={(e) => e.currentTarget.select()} />
          </Field>
          <Field label="台标模板（可选，M3U/txt 无 tvg-logo 时兜底）" hint="含 {name}=频道名、{id}=tvg-id；M3U 自带 tvg-logo 优先">
            <Input
              className="font-mono"
              value={cfg.logo}
              onChange={(e) => setCfg({ ...cfg, logo: e.target.value })}
              placeholder="https://logo.&lt;your-domain&gt;/{name}.png"
            />
          </Field>
          <Field
            label="其他台标来源（可选，一行一个）"
            hint="与上方台标模板组成多源台标：对外 /api/player/logo 按序探测，当前来源没有（404/410）自动回退下一个；本地 logo_dir 优先于模板。"
          >
            <textarea
              className="flex min-h-[4.5rem] w-full rounded-[var(--radius)] border border-input bg-background px-3 py-2 font-mono text-sm text-foreground placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              value={logosText}
              onChange={(e) => setLogosText(e.target.value)}
              spellCheck={false}
            />
          </Field>
          <Field
            label="对外台标接口（可填到其它播放器/系统）"
            hint={`${logoEndpoint}（ch/name 可填频道名或 tvg-id，key= 为播放器内部用法；追加 &format=json 返回 JSON）。路径式等价地址：${window.location.origin}/api/player/logo/{name}；批量清单：${window.location.origin}/api/player/logos。本地台标直接输出图片，外链 302 跳转；多来源时自动回退到有台标的来源。接口受全局 token 保护（与其它 /api 一致）。`}
          >
            <Input className="font-mono" readOnly value={logoEndpoint} onFocus={(e) => e.currentTarget.select()} />
          </Field>
          <Field label="本地台标目录（可选）" hint="填此目录则频道 logo 取 &lt;频道名&gt;.png（经 /player/logo/ 服务），优先于上方模板">
            <Input
              className="font-mono"
              value={cfg.logo_dir}
              onChange={(e) => setCfg({ ...cfg, logo_dir: e.target.value })}
              placeholder="/opt/TVLogo"
            />
          </Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="订阅刷新间隔" hint="如 2h / 30m，留空用默认 2h；整份 XMLTV EPG（epg 填固定 xml/xml.gz URL）与此共用同一时钟，同步刷新">
              <Input value={cfg.update_interval} onChange={(e) => setCfg({ ...cfg, update_interval: e.target.value })} placeholder="2h" />
            </Field>
            <Field label="默认 User-Agent（可选）" hint="请求上游（m3u8/分片）用；频道在 txt 里带 ua=xxx 则优先生效，否则用此默认。留空用内置浏览器 UA">
              <Input className="font-mono" value={cfg.ua} onChange={(e) => setCfg({ ...cfg, ua: e.target.value })} placeholder="okhttp/3.8.1" />
            </Field>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}