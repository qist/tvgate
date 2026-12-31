package player

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qist/tvgate/auth"
	"github.com/qist/tvgate/config"
	"github.com/qist/tvgate/handler"
	"github.com/qist/tvgate/logger"
	"github.com/qist/tvgate/monitor"
	"github.com/qist/tvgate/php"
	"github.com/qist/tvgate/stream"
	httpclient "github.com/qist/tvgate/utils/http"
)

// Handler 提供播放器相关 HTTP 端点。
type Handler struct {
	mgr        *Manager
	httpClient *http.Client // 订阅/EPG/JSON 用（不跟随重定向）
	stream     *http.Client // 播放器上游用：服务端跟随重定向，避免 302 Location 回流到浏览器泄露源地址
	// segOrigins: 每个频道的分片 CDN origin（scheme://host），由 m3u8 重写时学到，供 /player/<key>/<rel> 回拉。
	segOrigins sync.Map // key -> *segOrigin
	// segGroups: 每个频道最近一次成功使用的代理组。分片 CDN 常是规则覆盖不到的 IP/内网
	// 地址，需沿用与播放列表相同的代理出口（会话/CDN 亲和）。
	segGroups sync.Map // key -> *segGroup
	// resources: 每个频道的「短 token -> 真实上游 URL」（m3u8 重写时登记），前端只见短令牌。
	resources sync.Map // key -> *resMap
	// redirects: 每个频道 302 解析型源（如 gdlt.php）的最终地址缓存。m3u8 刷新
	// 直接访问真实源，不再每次重复执行解析脚本；失效时回退重新解析。
	redirects sync.Map // key -> *redirectCache
	// failures: 每个频道上游地址的连续失败计数（跨请求），用于失败熔断：
	// 同一地址连续失败到上限后进入冷却期，冷却期内直接返回错误、不再打上游。
	// 客户端反复重拉同一个坏分片时（14s 一轮、永不放弃），这层是唯一的止停点。
	failures sync.Map // "key|地址" -> *failStreak
	// epgXMLCache: 完整 XMLTV 导出缓存（按 host/date/gzip 缓存 2 分钟），避免公共
	// 接口被高频请求反复做全量遍历 + 序列化 + gzip 造成 CPU/内存放大。
	epgXMLCacheMu sync.Mutex
	epgXMLCache   map[string]epgXMLCacheEntry
}

// failStreak 记录同一「频道 + 上游地址」的连续失败次数与冷却截止时刻。
// 任何一次成功都会立即清零（整条记录删除）；冷却期内只读不写（避免心跳式刷新续期）。
type failStreak struct {
	mu     sync.Mutex
	count  int           // 本轮连续失败次数（冷却到期后清零重计）
	cool   time.Duration // 上次熔断使用的冷却时长（再次熔断时翻倍）
	until  time.Time     // 冷却截止时刻
	lastAt time.Time     // 最近一次失败时刻（清扫用）
}

// 上游失败熔断参数：
//
//	upstreamFailThreshold：同一地址连续失败达到该次数即熔断（1 = 首次失败就熔断）。
//	upstreamFailCooldown：首次熔断的冷却时长。
//	upstreamFailCooldownMax：冷却时长翻倍的上限。
//
// 分片类地址（含 token 的解析后地址）本身可能只是一次性失效，取「1 次 + 短冷却」：
// 前端刷新播放列表就会换到新 token，不会因此被长期挡住。频道原始地址（解析型源）
// 允许重试，取「3 次 + 长冷却」。
//
// 冷却必须长于客户端的重拉节奏（播放器按播放列表 targetDuration 轮询，实测约 14s），
// 否则每次重拉刚好落在冷却之外 → 熔断形同虚设。因此熔断后每再触发一次冷却就翻倍，
// 直到上限：持续坏的地址最终变成几分钟才打一次上游，恢复时靠半开探测自动放行。
const (
	// maxUpstreamAttempts：单次请求内对「解析型源」的上游重试上限。
	maxUpstreamAttempts = 3
	// 解析型源（频道原始地址，每次失败会重跑 302 解析链）：连败 3 次熔断 30s。
	upstreamFailThreshold = 3
	upstreamFailCooldown  = 30 * time.Second
	// 分片/解析后地址：一次性失效居多，首次失败即熔断 30s（前端刷新播放列表换新 token 即恢复）。
	upstreamFailThresholdOnce = 1
	upstreamFailCooldownOnce  = 30 * time.Second
	// 冷却翻倍上限：持续坏的地址最多每 5 分钟才穿透一次上游。
	upstreamFailCooldownMax = 5 * time.Minute
	// 失败表条目超过该数量时顺带清扫已过期项，常态零开销。
	upstreamFailSweepThreshold = 512
)

// redirectCache 记录某频道解析型源的最终拉流地址与最近使用时刻。
// 仅活跃会话（连续轮询间隔内）复用：换台/回看/返回直播等间隔较久的访问重新解析。
//
// storedAt 是**绝对有效期**的起点：lastUsed 只回答"频道还在不在播"，但直播直链
// 本身（签名/CDN 边缘）会过期——过期后 CDN 会不断截断连接，播放器表现为
// "播几秒断一次、一直重连同一个坏地址"。所以除活跃窗口外还要有绝对有效期。
type redirectCache struct {
	finalURL string
	lastUsed time.Time
	storedAt time.Time
}

// segGroup 记录某频道的代理组，带过期时间（超时后重新按域名规则匹配，跟进配置变更）。
type segGroup struct {
	pg    *config.ProxyGroupConfig
	until time.Time
}

// segOrigin 记录某频道的分片源，带过期时间。
type segOrigin struct {
	origin string
	until  time.Time
}

// resMap 记录某频道的 token->上游URL 映射，带过期时间。
// 同一频道（key）会被多个并发请求读写（多个观众/切台/分片+清单并发），
// 必须用 mu 保护 m，否则并发 map 写会触发 runtime "fatal error: concurrent map writes" 直接崩溃进程。
type resMap struct {
	mu    sync.Mutex
	m     map[string]string
	until time.Time
}

// m3u8URIRe 匹配 m3u8 标签行中的内嵌 URI 属性（EXT-X-MEDIA / EXT-X-KEY / EXT-X-MAP 等）。
var m3u8URIRe = regexp.MustCompile(`URI="([^"]+)"`)

func NewHandler(mgr *Manager) *Handler {
	sc := httpclient.NewHTTPClient(&config.Cfg, nil)
	// 播放器上游：服务端跟随重定向（最多 10 次），避免 302 Location 回流到浏览器泄露源地址；
	// 且不设整体超时（流媒体长连接）
	sc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many redirects")
		}
		// 剥离 Go 自动带上的 Referer（等于上一跳 URL）：带 Referer 访问部分 CDN
		// （如腾讯云直播防盗链）会 403，且泄露中间解析链。
		// 订阅内显式配置的 Referer（referer=）不在此列，按原样透传保留。
		prev := ""
		if n := len(via); n > 0 && via[n-1].URL != nil {
			prev = via[n-1].URL.String()
		}
		if ref := req.Header.Get("Referer"); ref == "" || ref == prev {
			req.Header.Del("Referer")
		}
		return nil
	}
	sc.Timeout = 0
	return &Handler{
		mgr:        mgr,
		httpClient: httpclient.NewHTTPClient(&config.Cfg, nil),
		stream:     sc,
	}
}

// registerClient 登记活跃连接（与其它流媒体入口一致），返回 connID。
func (h *Handler) registerClient(r *http.Request, typ string) (string, func()) {
	clientIP := monitor.GetClientIP(r)
	connID := clientIP + "_" + fmt.Sprintf("%d", time.Now().UnixNano())
	monitor.ActiveClients.Register(connID, &monitor.ClientConnection{
		IP:             clientIP,
		URL:            r.URL.Path,
		UserAgent:      r.UserAgent(),
		ConnectionType: typ,
		ConnectedAt:    time.Now(),
		LastActive:     time.Now(),
	})
	return connID, func() { monitor.ActiveClients.Unregister(connID, typ) }
}

// requireToken 校验全局 token（与 /jx、/udp、/rtsp 一致）。
func (h *Handler) requireToken(w http.ResponseWriter, r *http.Request) bool {
	gt := auth.GetGlobalTokenManager()
	if gt == nil {
		return true
	}
	// auth.ExtractToken：按配置的 token_param_name 取，取不到回落 my_token。
	// 直接 Get(gt.TokenParamName) 在参数名没配时会永远取到空串 → 所有请求恒 403。
	token := auth.ExtractToken(r, gt)
	clientIP := monitor.GetClientIP(r)
	connID := clientIP + "_" + md5sum(r.URL.Path)
	if !gt.ValidateToken(token, r.URL.Path, connID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return false
	}
	gt.KeepAlive(token, connID, clientIP, r.URL.Path)
	return true
}

func md5sum(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// signPlayerPath 给服务端签发的 /player/ 站内地址补授权参数（未启用授权时原样返回）。
// m3u8 分片行、EXT-X-KEY/EXT-X-MAP 的 URI、回看 play 地址都由客户端直接取，
// 不会经过页面的 withAccessToken，不签就 403。auth.TokenManager 为 nil 时直接透传。
func signPlayerPath(p string) string {
	return auth.GetGlobalTokenManager().SignURL(p)
}

// ServeChannels GET /api/player/channels → 频道列表（含 key/tvg 属性）。
func (h *Handler) ServeChannels(w http.ResponseWriter, r *http.Request) {
	if !h.requireToken(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	chans := h.mgr.Channels()
	if chans == nil {
		chans = []*Channel{}
	}
	writeJSON(w, map[string]interface{}{
		"list":      chans,
		"epgSource": h.mgr.EPGSource(),
	})
}

// ServeEPG GET /api/player/epg → 节目单。两种定位方式：
//
//	key=<不透明频道key>  播放器内部用法：与 /player/<key> 同源，服务端内部换算出
//	                     tvg-id 与显示名再查 EPG，前端/第三方无需知道订阅格式；未登记 → 403。
//	ch=<频道名或tvg-id>  对外标准用法（如其它播放器把本机当 EPG 源：
//	                     epg=http://<本机>/api/player/epg?ch={name}&date={date}）；
//	                     name= 为同义参数。按名字查，**不要求**是本机订阅里的频道。
//
// date 可省略（默认今天），容忍 YYYY-MM-DD / YYYY/MM/DD / YYYYMMDD 三种写法。
// 响应分两套：key= 回本机内部格式 {"programs":[{from,to,title}],"name":..,"date":YYYYMMDD}；
// ch=/name= 回 112114 形态 {"date":"YYYY-MM-DD","channel_name":..,"url":..,"epg_data":[...]}。
//
// 数据来源见 serveEPGQuery：xml 型来源合并查询本地 EPGBank；template 型来源由服务端
// 填 {name}/{date} 后拉取（规避前端跨域 CORS）；两类互为补齐。
func (h *Handler) ServeEPG(w http.ResponseWriter, r *http.Request) {
	if !h.requireToken(w, r) {
		return
	}
	q := r.URL.Query()
	key := strings.TrimSpace(q.Get("key"))
	name := strings.TrimSpace(q.Get("ch"))
	if name == "" {
		name = strings.TrimSpace(q.Get("name"))
	}
	if key == "" && name == "" {
		http.Error(w, "key or ch required", http.StatusBadRequest)
		return
	}
	// key 优先：能被 /player/<key> 播放的频道，其 tvg-id/名称由服务端换算
	var tvgID, chanName string
	if key != "" {
		ch := h.mgr.GetByKey(key)
		if ch == nil {
			http.Error(w, "channel not found", http.StatusForbidden)
			return
		}
		tvgID, chanName = ch.TVGID, ch.Name
	} else {
		chanName = name
	}
	date := normalizeEPGDate(q.Get("date"))
	progs := h.serveEPGQuery(r.Context(), tvgID, chanName, date)
	if progs == nil {
		progs = []Program{}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// key= 播放器内部用法：回本机内部格式（XMLTV 原样时间串），前端按此解析。
	resp := map[string]interface{}{"programs": progs, "name": chanName, "date": date}
	// ch=/name= 对外标准查询：只给 112114 形态（业界播放器通用——频道名在 channel_name、
	// 节目在 epg_data、时间为当天本地 "HH:MM"、date 为 YYYY-MM-DD），不带本机内部格式。
	if key == "" {
		resp = map[string]interface{}{
			"date":         epgStandardDate(date),
			"channel_name": chanName,
			"url":          r.Host,
			"epg_data":     epgStandardData(progs),
		}
	}
	writeJSON(w, resp)
}

// epgStandardEntry 对外标准（112114 兼容）节目条目：时间为当天本地时刻 "HH:MM"。
type epgStandardEntry struct {
	Title string `json:"title"`
	Start string `json:"start"`
	End   string `json:"end"`
	Desc  string `json:"desc"`
}

// epgStandardDate YYYYMMDD → YYYY-MM-DD（112114 的 date 形态）。
func epgStandardDate(date string) string {
	if len(date) != 8 {
		return date
	}
	return date[:4] + "-" + date[4:6] + "-" + date[6:8]
}

// epgStandardData 内部节目 → 标准条目；时间无法识别时原样保留，避免整条丢失。
func epgStandardData(progs []Program) []epgStandardEntry {
	out := make([]epgStandardEntry, 0, len(progs))
	for _, p := range progs {
		out = append(out, epgStandardEntry{
			Title: p.Title,
			Start: epgClock(p.Start),
			End:   epgClock(p.Stop),
			Desc:  p.Desc,
		})
	}
	return out
}

// epgClock 任意 EPG 时间串 → 当天本地时刻 "HH:MM"：
//   - 已是 "HH:MM" 原样返回（JSON 模板源如 112114 直出就是这种）；
//   - XMLTV 数字串 YYYYMMDD[HH[MM[SS]]]（可带 " +0800" 等后缀：后缀忽略、按本地时区
//     解释，与前端 parseEpgTime 同一约定）；
//   - ISO / 空格或斜杠分隔的日期时间。
//
// 全部失败时原样返回：宁可把原始串交给调用方容错，也不丢条目。
func epgClock(v string) string {
	s := strings.TrimSpace(v)
	if s == "" {
		return ""
	}
	if len(s) == 5 && s[2] == ':' {
		return s
	}
	digits := s
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			digits = s[:i]
			break
		}
	}
	if len(digits) >= 8 && len(digits) <= 14 {
		for len(digits) < 14 {
			digits += "0"
		}
		if t, err := time.ParseInLocation("20060102150405", digits, time.Local); err == nil {
			return t.Format("15:04")
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006/01/02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.In(time.Local).Format("15:04")
		}
	}
	return s
}

// normalizeEPGDate 归一日期：容忍 YYYY-MM-DD / YYYY/MM/DD / YYYYMMDD，空则取今天（本地时区）。
func normalizeEPGDate(date string) string {
	d := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, date)
	if len(d) == 8 {
		return d
	}
	return time.Now().Format("20060102")
}

// isPlaceholderSchedule 判断节目单是否为「占位节目单」——EPG 源表示「我这儿没有这个台」
// 的一种常见手法：结果非空，但整份只有一个标题、且从 00:00 一路铺到当天末尾。
// 例：epg.112114.xyz 查未收录的「凤凰中文」返回 12 段同名「精彩节目」，覆盖
// 00:00–23:59（段长 1–2 小时不等，中间还可能有洞）。真实节目单不会全天同名同起讫，
// 据此把这类假数据当「该源没有这个台」，让另一类型来源的互补查询得以进行。
// 判据刻意收紧（≥4 条 + 单一非空标题 + 00:00 起 + 末段 ≥23:50 收），避免误伤正常节目单。
func isPlaceholderSchedule(progs []Program) bool {
	if len(progs) < 4 {
		return false
	}
	title := progs[0].Title
	if title == "" {
		return false
	}
	for _, p := range progs[1:] {
		if p.Title != title {
			return false
		}
	}
	return epgClock(progs[0].Start) == "00:00" && epgClock(progs[len(progs)-1].Stop) >= "23:50"
}

// serveEPGQuery 查某频道某天的节目单（多来源合并）：
// 主来源类型决定首选路径，另一类型（若配了）在首选**没查到该频道节目**时补齐——
// 不同 EPG 服务覆盖的频道往往不同，互补比"整体切换"实用。
//
//   - 主来源为 template：先把全部模板来源按序请求合并（{name}/{date} 填充），
//     结果为空*或只是占位*时再用整份 XMLTV 库（EPGBank）补齐；
//   - 主来源为 xml：先查 EPGBank（内部已合并全部 xml 来源），该频道为空时再用
//     模板来源补齐（xml 从未加载成功 / 该频道不在 xml 里，都走这条）。
func (h *Handler) serveEPGQuery(ctx context.Context, ch, name, date string) []Program {
	es := h.mgr.EPGSource()
	tpls := h.mgr.EPGTemplates()
	if es.Type == "template" && len(tpls) > 0 && name != "" {
		progs := h.mergeTemplateEPGs(ctx, tpls, name, date)
		// 模板源对未收录频道常回占位而非空，若直接采信就会短路掉 XMLTV 互补查询
		// （另一个源明明有这个台却查不出来）。占位按无数据处理；XMLTV 也没有时
		// 仍回原占位结果，至少不比修复前差。
		if len(progs) > 0 && !isPlaceholderSchedule(progs) {
			return progs
		}
		if bank := h.bankPrograms(ch, name, date); len(bank) > 0 {
			return bank
		}
		return progs
	}
	progs := h.bankPrograms(ch, name, date)
	if len(progs) == 0 && name != "" && len(tpls) > 0 {
		// 模板补齐同样不采信占位：宁可回空，也不放假节目单。
		if tpl := h.mergeTemplateEPGs(ctx, tpls, name, date); !isPlaceholderSchedule(tpl) {
			progs = tpl
		}
	}
	return progs
}

// bankPrograms 查本地 EPGBank（整份 XMLTV 来源，已按频道合并多份数据）。
func (h *Handler) bankPrograms(ch, name, date string) []Program {
	q := ch
	if q == "" {
		q = name
	}
	if q == "" {
		return nil
	}
	return h.mgr.EPG().Programs(q, date)
}

// mergeTemplateEPGs 按优先级逐个查询模板来源并合并结果：同一开始时间（from）已由
// 靠前来源提供则忽略后面的（避免同一时段重影），不同时间追加；最终按开始时间排序。
// 单个来源失败（拉取/解析失败返回空）只跳过自身，其余来源照常。
//
// 查询名先剥画质后缀（"CCTV1-4K"→"CCTV1"）：外源 EPG 服务对未收录的名字常做
// 模糊匹配，会把画质变体错配到别的台（实测 api.erw.cc 把 CCTV1-4K 错配成 CCTV14
// 少儿）；剥后无结果再回落原始名（源只收录变体全名的情况）。
func (h *Handler) mergeTemplateEPGs(ctx context.Context, tpls []string, name, date string) []Program {
	var out []Program
	seen := make(map[string]bool, 16)
	qName := stripQualitySuffix(name)
	for _, tpl := range tpls {
		progs := h.fetchTemplateEPG(ctx, fillEpgURL(tpl, qName, date))
		if len(progs) == 0 && qName != name {
			progs = h.fetchTemplateEPG(ctx, fillEpgURL(tpl, name, date))
		}
		for _, p := range progs {
			if seen[p.Start] {
				continue
			}
			seen[p.Start] = true
			out = append(out, p)
		}
	}
	if len(out) > 1 {
		sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	}
	return out
}

// fillEpgURL 把 EPG 模板里的 {name}/{date} 占位符填充为实际值（name 用 URL 转义）。
// {date} 填 YYYY-MM-DD（业内标准形态）：epg.112114.xyz 只认这种——填 20260927 会返回
// 一整份通用占位「精彩节目」而非真实节目单；epg.cdn.loc.cc 与本机 /api/player/epg 两种都认。
func fillEpgURL(tpl, name, date string) string {
	u := strings.ReplaceAll(tpl, "{name}", url.PathEscape(name))
	return strings.ReplaceAll(u, "{date}", epgStandardDate(date))
}

// fetchTemplateEPG 服务端拉取 txt 模板 EPG（规避 CORS），尽量解析 XMLTV <programme> 或 JSON。
// 跟随 3xx 重定向（getEPG）；绑定请求 context + 超时：客户端断开或源半挂时不会无限阻塞
// （否则每次查询泄漏一个挂死 goroutine）。
func (h *Handler) fetchTemplateEPG(ctx context.Context, u string) []Program {
	ctx, cancel := context.WithTimeout(ctx, subscriptionFetchTimeout)
	defer cancel()
	resp, err := getFollowRedirects(ctx, h.stream, u)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	// gzip 魔数识别：模板源常以 .xml.gz 提供整份/单频道 XMLTV，解压后复用同一解析链
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil
		}
		body, err = io.ReadAll(zr)
		zr.Close()
		if err != nil {
			return nil
		}
	}
	return parseEPGContent(body)
}

// parseEPGContent 解析 EPG 模板返回内容，兼容三种形态：
//
//	① JSON 对象 {epg_data:[{start,end,title,...}]}（epg.cdn.loc.cc 等）
//	② XMLTV <programme>
//	③ 纯 JSON 数组 [{title,start,stop}]
func parseEPGContent(body []byte) []Program {
	// ① 对象 {epg_data:[...]}
	var epgObj struct {
		EpgData []struct {
			Start string `json:"start"`
			End   string `json:"end"`
			Title string `json:"title"`
			Desc  string `json:"desc"`
		} `json:"epg_data"`
	}
	if err := json.Unmarshal(body, &epgObj); err == nil && len(epgObj.EpgData) > 0 {
		out := make([]Program, 0, len(epgObj.EpgData))
		for _, e := range epgObj.EpgData {
			out = append(out, Program{Start: e.Start, Stop: e.End, Title: e.Title, Desc: e.Desc})
		}
		return out
	}
	// ② XMLTV
	var x struct {
		Programmes []xmltvProgramme `xml:"programme"`
	}
	if err := xml.Unmarshal(body, &x); err == nil && len(x.Programmes) > 0 {
		out := make([]Program, 0, len(x.Programmes))
		for _, p := range x.Programmes {
			out = append(out, Program{Start: p.Start, Stop: p.Stop, Title: firstXMLTVText(p.Title), Desc: firstXMLTVText(p.Desc)})
		}
		return out
	}
	// ③ 纯 JSON 数组
	var j []struct {
		Title string `json:"title"`
		Start string `json:"start"`
		Stop  string `json:"stop"`
		Desc  string `json:"desc"`
	}
	if json.Unmarshal(body, &j) == nil && len(j) > 0 {
		out := make([]Program, 0, len(j))
		for _, p := range j {
			out = append(out, Program{Start: p.Start, Stop: p.Stop, Title: p.Title, Desc: p.Desc})
		}
		return out
	}
	return nil
}

// ServeCatchup GET /api/player/catchup?key=<频道key>&from=<unix秒>&to=<unix秒>
// 基于 EPG 回看：时间参数用 Unix 秒（无时区歧义），服务端换算成源侧 playseek 所需的
// YmdHis 本地时间串（源侧减8h转UTC），在频道源地址拼 playseek=<start>-<end>，
// 登记短 token 返回 /player/<key>/<token>。
func (h *Handler) ServeCatchup(w http.ResponseWriter, r *http.Request) {
	if !h.requireToken(w, r) {
		return
	}
	key := r.URL.Query().Get("key")
	fromN, errFrom := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	toN, errTo := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64)
	if key == "" || errFrom != nil || errTo != nil || toN <= fromN {
		http.Error(w, "key/from/to required (unix seconds, to > from)", http.StatusBadRequest)
		return
	}
	ch := h.mgr.GetByKey(key)
	if ch == nil {
		http.Error(w, "channel not found", http.StatusForbidden)
		return
	}
	// http(s)/php/rtsp 源支持回看：拼接 playseek 后仍走各自播放链路
	// （php 解析脚本如 xxx 自行处理 playseek；rtsp 由源侧时移服务处理）。
	switch ch.Scheme {
	case "http", "https", "php", "rtsp":
	default:
		http.Error(w, "catchup not supported for this source", http.StatusBadRequest)
		return
	}
	// 回看启动即失效该频道的直播解析缓存（会话切换，返回直播时重新解析）
	h.clearRedirect(key)

	start := time.Unix(fromN, 0).Format("20060102150405")
	end := time.Unix(toN, 0).Format("20060102150405")
	u := catchupURL(ch.RawURL, start, end)
	tok := shortHash(u)
	h.storeResources(key, map[string]string{tok: u})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// play 地址自带授权：调用方（含第三方）拿到 JSON 直接请求，不会像页面那样补令牌
	writeJSON(w, map[string]interface{}{"play": signPlayerPath("/player/" + key + "/" + tok)})
}

// catchupURL 在源地址上拼 playseek=<start>-<end>（回看参数，源侧处理时差）。
// 中国移动 OTT 源（路径含 /PLTV/ 段）回看需将 PLTV 替换为 TVOD（时移服务器路径），
// 如 ott.fj.chinamobile.com/PLTV/.../index.m3u8 → ott.fj.chinamobile.com/TVOD/.../index.m3u8。
func catchupURL(raw, start, end string) string {
	raw = strings.Replace(raw, "/PLTV/", "/TVOD/", 1)
	sep := "?"
	if strings.Contains(raw, "?") {
		sep = "&"
	}
	return raw + sep + "playseek=" + start + "-" + end
}

// ServePull GET /player/<key>[/<子路径>] → 受控拉流。
// key 无记录即 403；HLS 子分片仅允许同源相对路径。
func (h *Handler) ServePull(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/player/")
	parts := strings.SplitN(rest, "/", 2)
	key := parts[0]
	sub := ""
	if len(parts) == 2 {
		sub = parts[1]
	}
	ch := h.mgr.GetByKey(key)
	if ch == nil {
		http.Error(w, "channel not found", http.StatusForbidden)
		return
	}
	if !h.requireToken(w, r) {
		return
	}
	defer h.registerClient(r, "player")

	// 子路径：优先按「短 token」查真实上游 URL（m3u8 重写时登记），否则回退同源/来源解析。
	if sub != "" {
		if ch.Scheme != "http" && ch.Scheme != "https" && ch.Scheme != "php" && ch.Scheme != "rtsp" {
			http.Error(w, "sub resource not allowed", http.StatusForbidden)
			return
		}
		if strings.Contains(sub, "://") {
			http.Error(w, "sub resource not allowed", http.StatusForbidden)
			return
		}
		abs := h.resolveToken(key, sub)
		if abs == "" {
			if origin := h.getSegOrigin(key); origin != "" {
				abs = origin + "/" + strings.TrimPrefix(sub, "/")
			} else if a, ok := resolveSub(ch.RawURL, sub); ok {
				abs = a
			}
		}
		if abs == "" {
			http.Error(w, "sub resource not allowed", http.StatusForbidden)
			return
		}
		// 回看签发的 token 可能解析出 php://（脚本含 playseek 参数）或
		// rtsp://（源侧时移）地址，需按协议分派，不能直接进 http 拉流。
		switch {
		case strings.HasPrefix(abs, "php://"):
			h.servePHPRaw(w, r, ch, abs)
			return
		case strings.HasPrefix(abs, "rtsp://"):
			addr := strings.TrimPrefix(abs, "rtsp://")
			r2 := r.Clone(r.Context())
			r2.URL = &url.URL{Path: "/rtsp/" + addr, RawQuery: r.URL.RawQuery}
			handler.RtspToHTTPHandler(w, r2)
			return
		}
		h.serveHTTP(w, r, ch, abs)
		return
	}

	switch ch.Scheme {
	case "udp", "rtp":
		prefix := "/" + ch.Scheme + "/"
		addr := strings.TrimPrefix(ch.RawURL, ch.Scheme+"://")
		if i := strings.Index(addr, "?"); i >= 0 {
			addr = addr[:i]
		}
		r2 := r.Clone(r.Context())
		r2.URL = &url.URL{Path: prefix + addr, RawQuery: r.URL.RawQuery}
		handler.UdpRtpHandler(w, r2, prefix)
	case "rtsp":
		addr := strings.TrimPrefix(ch.RawURL, "rtsp://")
		r2 := r.Clone(r.Context())
		r2.URL = &url.URL{Path: "/rtsp/" + addr, RawQuery: r.URL.RawQuery}
		handler.RtspToHTTPHandler(w, r2)
	case "php":
		h.servePHP(w, r, ch)
	case "http", "https":
		h.serveHTTP(w, r, ch, ch.RawURL)
	default:
		http.Error(w, "unsupported scheme", http.StatusBadRequest)
	}
}

// servePHP 内部执行 php:// 频道源脚本（如 php://php/xxx.php?id=cctv1）：
// 不走 HTTP 回环、无 IP 依赖，直接由内嵌 phpgo 解释器执行并捕获输出。
// 输出处理：
//   - 302/Location（xxx 类解析脚本）→ 以解析出的真实源地址走 http 拉流链路
//     （代理组 + 重定向跟随 + m3u8 分片重写）
//   - 输出体为 m3u8 → 同 http 源：分片重写为受控短地址
//   - 其他输出（TS 连流等）→ 原样透传
func (h *Handler) servePHP(w http.ResponseWriter, r *http.Request, ch *Channel) {
	h.servePHPRaw(w, r, ch, ch.RawURL)
}

// servePHPRaw 执行 php:// 脚本地址（raw 可为频道源地址或回看等场景拼好
// playseek 参数后的地址），输出处理同上。
func (h *Handler) servePHPRaw(w http.ResponseWriter, r *http.Request, ch *Channel, rawURL string) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	raw := strings.TrimPrefix(rawURL, "php://")
	rel := raw
	query := url.Values{}
	if i := strings.Index(raw, "?"); i >= 0 {
		rel = raw[:i]
		if q, err := url.ParseQuery(raw[i+1:]); err == nil {
			query = q
		}
	}
	// 剔除 token 参数，避免进入脚本 $_GET（配置名与默认名都剥，两个名字都可能被携带）
	if gt := auth.GetGlobalTokenManager(); gt != nil {
		query.Del(gt.EffectiveParamName())
		if gt.EffectiveParamName() != auth.DefaultTokenParamName {
			query.Del(auth.DefaultTokenParamName)
		}
	}

	status, hdr, body, err := php.Capture(rel, query)
	if err != nil {
		logger.LogPrintf("[player] php 源执行失败 key=%s src=%s err=%v", ch.Key, rawURL, err)
		http.Error(w, "php source failed: "+err.Error(), http.StatusBadGateway)
		return
	}

	// 脚本输出 Location：解析出的真实源地址 → 按 http 源继续拉流
	if loc := strings.TrimSpace(hdr.Get("Location")); loc != "" {
		if strings.HasPrefix(loc, "http://") || strings.HasPrefix(loc, "https://") {
			logger.LogPrintf("[player] php 源解析成功 key=%s loc=%s", ch.Key, func() string {
				if u, err := url.Parse(loc); err == nil {
					return u.Host
				}
				return "(parse failed)"
			}())
			h.serveHTTP(w, r, ch, loc)
			return
		}
		logger.LogPrintf("[player] php 源 Location 不支持 key=%s loc=%s", ch.Key, loc)
		http.Error(w, "php source redirect unsupported", http.StatusBadGateway)
		return
	}

	// 输出体：合成响应，复用 m3u8 重写/透传管线
	ct := hdr.Get("Content-Type")
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if ct == "" && len(trimmed) > 0 {
		if bytes.HasPrefix(trimmed, []byte("#EXTM3U")) {
			ct = "application/vnd.apple.mpegurl"
		} else if len(trimmed) >= 188 && trimmed[0] == 0x47 {
			ct = "video/mp2t"
		}
	}
	base := "php://" + rel
	hdr.Set("Content-Type", ct)
	synth := &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     hdr,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
	if isM3U8(ct, base) {
		rewritten, origin, tokens, werr := rewrittenM3U8(synth.Body, base, ch.Key)
		if werr != nil && len(rewritten) == 0 {
			http.Error(w, "read m3u8 failed", http.StatusBadGateway)
			return
		}
		if origin != "" {
			h.segOrigins.Store(ch.Key, &segOrigin{origin: origin, until: time.Now().Add(segOriginTTL)})
		}
		h.storeResources(ch.Key, tokens)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rewritten)
		return
	}
	stream.HandleProxyResponse(ctx, w, r, base, synth, func() {})
}

// serveHTTP 代理拉取远程 http(s) 源到受控端点。
// 服务端跟随重定向（最多 10 次），m3u8 基址用「重定向后的最终 URL」，并把分片重写为短路径，
// 避免 302 Location / 最终源地址回流到浏览器，确保源站地址不外露。
func (h *Handler) serveHTTP(w http.ResponseWriter, r *http.Request, ch *Channel, abs string) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// 频道订阅里的 ua= 优先，否则用 player.ua 默认（缺省内置浏览器 UA）
	ua := ch.UA
	if ua == "" {
		ua = h.mgr.DefaultUA()
	}
	hdr := http.Header{}
	hdr.Set("User-Agent", ua)
	// 订阅内 referer=/origin=：按原样透传给源站；未配置即忽略（不修改默认行为）。
	if ch.Referer != "" {
		hdr.Set("Referer", ch.Referer)
	}
	if ch.Origin != "" {
		hdr.Set("Origin", ch.Origin)
	}

	// 302 解析型源（abs 为频道原始地址，如 gdlt.php）：优先用缓存的最终地址，
	// m3u8 刷新不再每次重复执行解析脚本；缓存地址失效时回退重新解析。
	origin := abs
	if abs == ch.RawURL {
		if cu := h.getRedirect(ch.Key); cu != "" {
			abs = cu
		}
	}

	doFetch := func(u string) (*http.Response, error) {
		// 优先走代理组拉流（与 /https:// 原生转发同一机制）：
		//   0) 订阅内 proxy= 指定的内联代理组（多节点按 fastest 选最快）——优先于域名规则
		//   1) 该频道此前成功用过的代理组（分片 CDN 是 IP/内网地址时规则匹配不上，需沿用同一出口）
		//   2) 否则按域名规则匹配代理组
		// 都未命中或屡次选不到节点（返回 nil resp）→ 直连兜底（h.stream 服务端跟随重定向）。
		preferred := h.getSegGroup(ch.Key)
		// 频道原始入口（解析脚本 / 首个播放列表地址）不强制沿用分片出口：
		// 入口常是内网/本机地址，经运营商代理反而不可达，还会把该组测速打成失败。
		// 入口交给域名规则或直连；缓存后的解析结果与分片地址才沿用同一代理出口。
		if u == ch.RawURL {
			preferred = nil
		}
		inline := inlineProxyGroup(ch.Proxies)
		if inline != nil {
			preferred = inline
		}
		resp, usedPg, perr := handler.FetchViaProxyGroup(ctx, u, hdr, true, preferred)
		if perr != nil {
			if !errors.Is(perr, context.Canceled) {
				logger.LogPrintf("[player] proxy fetch error key=%s abs=%s err=%v", ch.Key, u, perr)
			}
			return nil, perr
		}
		// 内联代理组自身即频道级缓存，无需写入 segGroups；否则订阅里删掉 proxy=
		// 后旧组会在 segGroups 的 TTL 内继续生效。
		if resp != nil && usedPg != nil && inline == nil {
			h.storeSegGroup(ch.Key, usedPg)
		}
		if resp == nil {
			// 入口未命中代理组（如内网/本机 php 解析脚本），先不跟随重定向：
			// 解析脚本本身直连即可，但 302 指向的播放地址可能只允许运营商/属地 IP
			// 访问（如小果 CDN），此时必须把跳转目标交给代理组重新拉取，否则直连
			// 跟随会拿到 403。跳转目标无代理组时保持原有直连跟随行为。
			noFollow := *h.stream
			noFollow.CheckRedirect = func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				return nil, err
			}
			req.Header = hdr.Clone()
			resp, err := noFollow.Do(req)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				if loc := resp.Header.Get("Location"); loc != "" {
					if base, perr := url.Parse(u); perr == nil {
						if target, terr := base.Parse(loc); terr == nil {
							io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
							resp.Body.Close()
							targetURL := target.String()
							// 跳转目标沿用入口的内联 proxy= / 已缓存的代理组：
							// 否则会退回域名规则或直连，目标域名在本地解析，
							// socks5 的 resolve: remote 也就失效了。
							pResp, usedPg, ferr := handler.FetchViaProxyGroup(ctx, targetURL, hdr, true, preferred)
							if ferr == nil && pResp != nil {
								if usedPg != nil && inline == nil {
									h.storeSegGroup(ch.Key, usedPg)
								}
								logger.LogPrintf("[player] 解析跳转改走代理 key=%s target=%s", ch.Key, target.Host)
								return pResp, nil
							}
							// 跳转目标未命中代理组或代理失败 → 直连跟随跳转目标。
							// 重新请求原始地址会二次执行解析脚本，这里直接请求已解析出的目标。
							req2, err2 := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
							if err2 != nil {
								return nil, err2
							}
							req2.Header = hdr.Clone()
							return h.stream.Do(req2)
						}
					}
				}
			}
			return resp, nil
		}
		return resp, nil
	}

	// 上游解析型源（第三方 php 302）不稳定：偶发分流到失效备用链接（返回
	// favicon/HTML 等非媒体内容）或 CDN 风控 403。先判定响应可用性，无效则
	// 重新解析重试（最多 3 次），避免把垃圾内容透传给播放器报"格式不支持"。
	usable := func(resp *http.Response) (bool, int, string, string) {
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return false, resp.StatusCode, "", ""
		}
		// 探测响应头 16 字节判定媒体类型。必须「真实消费」这 16 字节：
		// bufio.Peek 只窥视不消费，若之后仍用同一个 bufio.Reader 回放，
		// 会从缓冲区位置 0 重放（大响应=整个 bufio 缓冲），相当于在响应
		// 开头重复插入 16 字节——m3u8 出现垃圾前缀行，TS 分片起始失步
		// （解复用器每个分段都要重新同步，视频卡顿、音频 PTS 锚点错乱）。
		br := bufio.NewReader(resp.Body)
		head := make([]byte, 16)
		n, _ := io.ReadFull(br, head)
		head = head[:n]
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head), br))
		trimmed := bytes.TrimLeft(head, " \t\r\n")
		final := ""
		if resp.Request != nil && resp.Request.URL != nil {
			final = resp.Request.URL.String()
		}
		switch {
		case bytes.HasPrefix(trimmed, []byte("#EXT")):
			return true, resp.StatusCode, string(head), final
		case len(head) > 0 && head[0] == 0x47:
			return true, resp.StatusCode, "TS", final
		case len(head) >= 12 && string(head[4:8]) == "ftyp":
			return true, resp.StatusCode, "MP4", final
		case bytes.HasPrefix(head, []byte("FLV")):
			return true, resp.StatusCode, "FLV", final
		default:
			// 兜底：最终 URL 带常见媒体扩展名也视为可用
			p := ""
			if resp.Request != nil && resp.Request.URL != nil {
				p = strings.ToLower(resp.Request.URL.Path)
			}
			ok := strings.HasSuffix(p, ".ts") || strings.HasSuffix(p, ".flv") ||
				strings.HasSuffix(p, ".mp4") || strings.HasSuffix(p, ".m3u8") ||
				strings.HasSuffix(p, ".aac") || strings.HasSuffix(p, ".mp3")
			return ok, resp.StatusCode, string(head), final
		}
	}
	// 重试仅对解析型源（origin == ch.RawURL）有意义：会丢弃缓存地址、回到频道原始地址
	// 重跑 302 解析链。非解析型（HLS 分片、解析后的最终地址）重试只是重复请求同一地址：
	// 分片在整点切换时上游要数十秒才产出可用分片，本地重试毫无帮助，且把日志成倍放大——
	// 改由前端「丢批次 + 刷新播放列表取新分片」消化（见 media-engine 分段源恢复）。
	attemptLimit := maxUpstreamAttempts
	// 熔断参数：解析型源（会重跑 302 解析链）允许连败 3 次；分片/解析后地址
	// 一次性失效居多，首次失败即熔断，避免为一条死分片反复穿透上游。
	failThreshold := upstreamFailThreshold
	failCooldown := upstreamFailCooldown
	if origin != ch.RawURL {
		attemptLimit = 1
		failThreshold = upstreamFailThresholdOnce
		failCooldown = upstreamFailCooldownOnce
	}
	// 熔断冷却期内直接失败：不打上游、不打日志。客户端（播放器按播放列表节奏
	// 反复重拉）会持续收到 502，但服务端与上游都安静下来，冷却到期自动放行一次探测。
	if left := h.upstreamBlocked(ch.Key, origin); left > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(left.Seconds())+1))
		http.Error(w, "upstream stream unavailable", http.StatusBadGateway)
		return
	}
	var resp *http.Response
	for attempt := 0; attempt < attemptLimit; attempt++ {
		if attempt > 0 {
			// 无效响应：解析型源丢弃缓存地址、回到频道原始地址重跑 302 解析链。
			// 非解析型（分片等）没有解析缓存可清——redirects 是频道级共用，误清会把
			// 正在使用的直播解析结果一起丢掉（分片 404 重试时尤其明显）。
			if origin == ch.RawURL {
				h.clearRedirect(ch.Key)
			}
			abs = origin
			time.Sleep(time.Duration(attempt) * 200 * time.Millisecond)
		}
		var err error
		resp, err = doFetch(abs)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return // 客户端断开
			}
			logger.LogPrintf("[player] upstream fetch error key=%s abs=%s err=%v", ch.Key, abs, err)
			if h.noteUpstreamFailure(ch.Key, origin, failThreshold, failCooldown) {
				logger.LogPrintf("[player] upstream 连续失败达上限，熔断 %s key=%s origin=%s",
					failCooldown, ch.Key, origin)
			}
			http.Error(w, "upstream fetch failed: "+err.Error(), http.StatusBadGateway)
			return
		}
		if ok, code, head, final := usable(resp); ok {
			h.noteUpstreamSuccess(ch.Key, origin)
			break
		} else {
			logger.LogPrintf("[player] upstream invalid key=%s 状态=%d 内容=%q 最终=%s", ch.Key, code, head, final)
			// 整点跨小时目录纠偏：源站 m3u8 在整点时刻会把「内容属于上一小时」的分片目录
			// 写成当前小时（实测 13:00 的 178962117 在 13 点目录 404、12 点目录 200；
			// 11:59:2x~5x 同理在 11 点目录），于是整点后约 50 秒内的分片请求全部 404。
			// 回退尝试上一小时目录——内容本身没丢，命中即正常返回：前端零感知、时间轴连续。
			if code == http.StatusNotFound {
				if alt, shifted := shiftSegmentHourDir(abs, -1); shifted {
					altResp, altErr := doFetch(alt)
					if altErr == nil {
						if ok2, _, _, _ := usable(altResp); ok2 {
							logger.LogPrintf("[player] 分片跨小时目录回退命中 key=%s alt=%s", ch.Key, alt)
							h.noteUpstreamSuccess(ch.Key, origin)
							resp = altResp
							abs = alt
							break
						}
						io.Copy(io.Discard, io.LimitReader(altResp.Body, 4<<20))
						altResp.Body.Close()
					} else if !errors.Is(altErr, context.Canceled) {
						logger.LogPrintf("[player] 分片目录回退失败 key=%s alt=%s err=%v", ch.Key, alt, altErr)
					}
				}
			}
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		resp = nil
		// 累计连续失败；达到阈值只记一条熔断日志，之后的请求在冷却期内静默返回。
		if h.noteUpstreamFailure(ch.Key, origin, failThreshold, failCooldown) {
			h.sweepUpstreamFailures()
			logger.LogPrintf("[player] upstream 连续失败达上限，熔断 %s key=%s origin=%s",
				failCooldown, ch.Key, origin)
		}
	}
	if resp == nil {
		http.Error(w, "upstream stream unavailable", http.StatusBadGateway)
		return
	}
	// 成功且最终地址与原始地址不同（发生解析重定向）→ 记住并滚动续期。
	// 仅缓存"从频道原始地址（直播）解析"的结果：回看等场景传入的 abs 是
	// 带 playseek 的会话地址，写入会把回看地址混入直播缓存，导致返回直播
	// 时命中回看缓存。
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Request != nil && resp.Request.URL != nil {
		if final := resp.Request.URL.String(); final != origin && origin == ch.RawURL {
			h.storeRedirect(ch.Key, final)
		}
	}

	// m3u8 基址：若发生重定向，用最终响应 URL（否则相对分片解析会错、且 Location 会暴露源站）
	base := abs
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL.String()
	}

	// 记录上游响应状态（首次即可），便于区分 500 来自源站还是本地
	if resp.StatusCode != http.StatusOK {
		logger.LogPrintf("[player] upstream status key=%s code=%d from=%s path=%s", ch.Key, resp.StatusCode, base, r.URL.Path)
	}

	ct := resp.Header.Get("Content-Type")
	if isM3U8(ct, base) {
		rewritten, origin, tokens, werr := rewrittenM3U8(resp.Body, base, ch.Key)
		resp.Body.Close()
		if werr != nil && len(rewritten) == 0 {
			http.Error(w, "read m3u8 failed", http.StatusBadGateway)
			return
		}
		// 记住该频道分片所在 CDN origin + 登记短 token->真实URL，供 /player/<key>/<token> 回拉
		if origin != "" {
			h.segOrigins.Store(ch.Key, &segOrigin{origin: origin, until: time.Now().Add(segOriginTTL)})
		}
		h.storeResources(ch.Key, tokens)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rewritten)
		return
	}

	// 直播直链过早结束 → 说明缓存里那条地址已经不可用（签名/边缘过期），
	// 清掉解析缓存让下一次请求重新解析；否则播放器会一直重连同一个坏地址，
	// 在上游看来就是"持续断开重连"。
	streamStarted := time.Now()
	stream.HandleProxyResponse(ctx, w, r, base, resp, func() {})
	if isLiveFLVPath(base) && time.Since(streamStarted) < liveStreamTooShort {
		h.clearRedirect(ch.Key)
		logger.LogPrintf("[player] 直播直链过早结束(%s)，已清除解析缓存待重解析 key=%s",
			time.Since(streamStarted).Truncate(time.Second), ch.Key)
	}
}

// shiftSegmentHourDir 把分片 URL 中的「小时目录」前移/后移 deltaHours（-1 = 上一小时）。
// 只处理形如 .../<10位目录>/<数字序号>.<ts|m4s|mp4|aac|mp3> 的分片 URL，其余返回 false。
// 用途：源站 m3u8 在整点时刻可能把跨小时分片的目录写成当前小时，而文件实际在上一小时
// 目录（内容时间所属小时）里——回退尝试即可拿到本应存在的内容。
func shiftSegmentHourDir(rawURL string, deltaHours int) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	p := u.Path
	slash := strings.LastIndex(p, "/")
	if slash <= 0 {
		return "", false
	}
	file := p[slash+1:]
	slash2 := strings.LastIndex(p[:slash], "/")
	if slash2 < 0 {
		return "", false
	}
	dir := p[slash2+1 : slash]
	if len(dir) != 10 || !isAllDigits(dir) {
		return "", false
	}
	dot := strings.LastIndex(file, ".")
	if dot <= 0 || !isAllDigits(file[:dot]) {
		return "", false
	}
	switch strings.ToLower(file[dot+1:]) {
	case "ts", "m4s", "mp4", "aac", "mp3":
	default:
		return "", false
	}
	t, err := time.ParseInLocation("2006010215", dir, time.Local)
	if err != nil {
		return "", false
	}
	newDir := t.Add(time.Duration(deltaHours) * time.Hour).Format("2006010215")
	u.Path = p[:slash2+1] + newDir + p[slash:]
	return u.String(), true
}

// isAllDigits 判断字符串是否非空且全为数字。
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

const segOriginTTL = 30 * time.Minute
const tokenTTL = 30 * time.Minute
const segGroupTTL = 30 * time.Minute

// 解析结果仅在同一活跃会话内复用：连续轮询间隔（≈ targetDuration）远小于该窗口，
// 而换台/回看/返回直播等场景的间隔必然更久 → 重新请求上游获取播放地址。
const (
	redirectActiveWindow = 45 * time.Second
	// redirectResolveTTL：解析出的直播直链的绝对有效期。到点即使频道一直在播也重新解析，
	// 避免长期复用已过期的签名地址（实测过期直链会被 CDN 每几秒截断一次）。
	redirectResolveTTL = 90 * time.Second
	// liveStreamTooShort：直播流短于该时长就结束，判定为"缓存里的直链已不可用"，
	// 清掉解析缓存让下次请求重新解析，而不是一直重连同一个坏地址。
	liveStreamTooShort = 20 * time.Second
)

// isLiveFLVPath 判断是否为 FLV 直播直链（只看路径，忽略查询串）。
func isLiveFLVPath(raw string) bool {
	if u, err := url.Parse(raw); err == nil {
		return strings.HasSuffix(strings.ToLower(u.Path), ".flv")
	}
	return strings.HasSuffix(strings.ToLower(raw), ".flv")
}

// getRedirect 返回某频道解析型源的缓存最终地址（未学/会话窗口超时则为空）。
func (h *Handler) getRedirect(key string) string {
	v, ok := h.redirects.Load(key)
	if !ok {
		return ""
	}
	rc := v.(*redirectCache)
	now := time.Now()
	// 活跃窗口判断"频道还在不在播"；storedAt 判断"这条直链本身有没有过期"。
	// 两者缺一不可：只看活跃窗口时，一直播的频道会永远复用第一次解析的地址。
	if now.Sub(rc.lastUsed) > redirectActiveWindow || now.Sub(rc.storedAt) > redirectResolveTTL {
		h.redirects.Delete(key)
		return ""
	}
	rc.lastUsed = now
	return rc.finalURL
}

// storeRedirect 记住某频道解析型源的最终拉流地址（活跃会话内滚动续期）。
func (h *Handler) storeRedirect(key, finalURL string) {
	now := time.Now()
	h.redirects.Store(key, &redirectCache{finalURL: finalURL, lastUsed: now, storedAt: now})
}

// clearRedirect 清除某频道解析型源的最终地址缓存（失效回退时调用）。
func (h *Handler) clearRedirect(key string) { h.redirects.Delete(key) }

// ---------------------------------------------------------------------------
// 上游失败熔断（跨请求）
//
// 单次请求内的重试上限（maxUpstreamAttempts / 分片类 1 次）只能保证「一次请求
// 不放大」。真正让日志无限刷屏的是**客户端**：播放器拿到坏地址后按播放列表
// 节奏（约 targetDuration）反复重拉，服务端每次都是一次全新请求，重试预算
// 也随之重置 → 上游被永久打，日志 14 秒一组永不停止。
//
// 这里按「频道 + 上游地址」记连续失败：达到阈值后进入冷却期，冷却期内的请求
// 直接 502 返回，不再穿透上游、也不再打 upstream invalid 日志。成功一次即清零，
// 地址换了（新 token）也是新条目，不影响前端换片续播。
// ---------------------------------------------------------------------------

// upstreamFailKey 拼熔断表键。地址含签名 query（每次刷新都会变），但同一个坏
// 分片在一轮轮询里是同一个 URL，所以按整串比对才能命中；长度截断避免表键过大。
func upstreamFailKey(chKey, addr string) string {
	if len(addr) > 512 {
		addr = addr[:512]
	}
	return chKey + "|" + addr
}

// upstreamBlocked 判断该地址是否处于熔断冷却期。返回剩余冷却时长（0 = 未熔断）。
func (h *Handler) upstreamBlocked(chKey, addr string) time.Duration {
	v, ok := h.failures.Load(upstreamFailKey(chKey, addr))
	if !ok {
		return 0
	}
	fs := v.(*failStreak)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.until.IsZero() {
		return 0
	}
	if left := time.Until(fs.until); left > 0 {
		return left
	}
	return 0
}

// noteUpstreamFailure 记一次失败。达到阈值时开启冷却并返回 true（本次刚熔断）。
// baseCooldown 由调用方按地址类型给出（解析型源 vs 分片）；冷却时长在连续熔断时
// 逐次翻倍（上限 upstreamFailCooldownMax），让持续坏的地址穿透上游的间隔越来越长。
func (h *Handler) noteUpstreamFailure(chKey, addr string, threshold int, baseCooldown time.Duration) bool {
	now := time.Now()
	fk := upstreamFailKey(chKey, addr)
	actual, _ := h.failures.LoadOrStore(fk, &failStreak{})
	fs := actual.(*failStreak)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	// 冷却已结束：从零重新计数（半开状态，允许一次探测）
	if !fs.until.IsZero() && now.After(fs.until) {
		fs.count = 0
		fs.until = time.Time{}
	}
	fs.count++
	fs.lastAt = now
	if fs.count < threshold || !fs.until.IsZero() {
		return false
	}
	// 连续熔断：冷却翻倍（首次用 baseCooldown）
	cool := baseCooldown
	if fs.cool > 0 {
		cool = fs.cool * 2
	}
	if cool > upstreamFailCooldownMax {
		cool = upstreamFailCooldownMax
	}
	fs.cool = cool
	fs.until = now.Add(cool)
	return true
}

// noteUpstreamSuccess 清掉该地址的失败记录（成功即恢复）。
func (h *Handler) noteUpstreamSuccess(chKey, addr string) {
	h.failures.Delete(upstreamFailKey(chKey, addr))
}

// sweepUpstreamFailures 惰性清扫：久未再失败、且冷却已过的条目直接丢弃，避免表随
// 频道/分片（分片地址带签名 query，每次刷新都不同）无限增长。只在条目数超阈值时触发。
func (h *Handler) sweepUpstreamFailures() {
	if n := syncMapLen(&h.failures); n < upstreamFailSweepThreshold {
		return
	}
	now := time.Now()
	h.failures.Range(func(k, v any) bool {
		fs := v.(*failStreak)
		fs.mu.Lock()
		// 未熔断条目：距上次失败超过一个冷却周期即视为陈旧；
		// 已熔断条目：冷却结束很久（再留一个周期）才丢，保留翻倍状态。
		stale := now.Sub(fs.lastAt) > upstreamFailCooldown &&
			(fs.until.IsZero() || now.Sub(fs.until) > upstreamFailCooldown)
		fs.mu.Unlock()
		if stale {
			h.failures.Delete(k)
		}
		return true
	})
}

// syncMapLen 统计 sync.Map 条目数（标准库无 Len，Range 计数）。
func syncMapLen(m *sync.Map) int {
	n := 0
	m.Range(func(any, any) bool { n++; return true })
	return n
}

// storeResources 登记某频道的 token->上游URL 映射（带过期，超量时惰性清理）。
// 用 LoadOrStore + 每 key 一把锁，保证并发登记/读取同一频道不产生 map 数据竞争。
func (h *Handler) storeResources(key string, tokens map[string]string) {
	if len(tokens) == 0 {
		return
	}
	now := time.Now()
	newRm := &resMap{m: make(map[string]string, len(tokens)+64), until: now.Add(tokenTTL)}
	actual, _ := h.resources.LoadOrStore(key, newRm)
	rm := actual.(*resMap)
	rm.mu.Lock()
	if now.After(rm.until) || rm.m == nil {
		rm.m = make(map[string]string, len(tokens)+64)
	}
	for k, vv := range tokens {
		rm.m[k] = vv
	}
	rm.until = now.Add(tokenTTL)
	rm.mu.Unlock()
}

// resolveToken 返回某频道 token 对应的真实上游 URL（未登记/过期为空）。
func (h *Handler) resolveToken(key, token string) string {
	v, ok := h.resources.Load(key)
	if !ok {
		return ""
	}
	rm := v.(*resMap)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if time.Now().After(rm.until) {
		h.resources.Delete(key)
		return ""
	}
	return rm.m[token]
}

// getSegOrigin 返回某频道的分片 CDN origin（未学/过期则为空）。
func (h *Handler) getSegOrigin(key string) string {
	v, ok := h.segOrigins.Load(key)
	if !ok {
		return ""
	}
	so := v.(*segOrigin)
	if time.Now().After(so.until) {
		h.segOrigins.Delete(key)
		return ""
	}
	return so.origin
}

// getSegGroup 返回某频道最近成功使用的代理组（未学/过期则为 nil，重新按域名规则匹配）。
func (h *Handler) getSegGroup(key string) *config.ProxyGroupConfig {
	v, ok := h.segGroups.Load(key)
	if !ok {
		return nil
	}
	sg := v.(*segGroup)
	if time.Now().After(sg.until) {
		h.segGroups.Delete(key)
		return nil
	}
	return sg.pg
}

// storeSegGroup 记住某频道成功使用的代理组（LoadOrStore + 覆盖写，保证并发安全）。
func (h *Handler) storeSegGroup(key string, pg *config.ProxyGroupConfig) {
	if pg == nil {
		return
	}
	h.segGroups.Store(key, &segGroup{pg: pg, until: time.Now().Add(segGroupTTL)})
}

func isM3U8(ct, abs string) bool {
	ct = strings.ToLower(ct)
	if strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8") || strings.Contains(ct, "x-mpegurl") {
		return true
	}
	return strings.HasSuffix(strings.Split(abs, "?")[0], ".m3u8")
}

// rewrittenM3U8 把 m3u8 里的资源（分片/VARIANT m3u8/EXT-X-MAP init）统一重写为
// `绝对路径 /player/<key>/<短token>`，并登记 token->真实上游 URL（含 query 签名）。
// 用绝对路径可避免 hls.js 把 /player/<key> 当文件名而丢 key；浏览器只见短地址，CDN path+长 query 不可见。
// 带内嵌 URI 的标签行（如 EXT-X-MEDIA 音频 rendition、EXT-X-I-FRAME-STREAM-INF、EXT-X-KEY）
// 其 URI 同样解析登记后重写，否则独立的音频轨道会以错误的相对路径回拉。
func rewrittenM3U8(body io.Reader, baseStr, key string) ([]byte, string, map[string]string, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 8<<20))
	if err != nil {
		return nil, "", nil, err
	}
	base, berr := url.Parse(baseStr)
	if berr != nil || base.Host == "" {
		return raw, "", nil, nil
	}
	origin := ""
	tokens := map[string]string{}
	var out bytes.Buffer
	for _, line := range strings.Split(string(raw), "\n") {
		lt := strings.TrimSpace(line)
		if strings.HasPrefix(lt, "#") {
			if strings.Contains(lt, `URI="`) {
				line = m3u8URIRe.ReplaceAllStringFunc(line, func(match string) string {
					sub := m3u8URIRe.FindStringSubmatch(match)[1]
					seg, err := resolveSegment(sub, base)
					if err != nil {
						return match
					}
					abs := seg.String()
					tok := shortHash(abs)
					tokens[tok] = abs
					// URI（EXT-X-KEY/EXT-X-MAP/EXT-X-MEDIA）同样是客户端直取，必须带授权
					return `URI="` + signPlayerPath("/player/"+key+"/"+tok) + `"`
				})
			}
			out.WriteString(line + "\n")
			continue
		}
		if lt == "" {
			out.WriteString(line + "\n")
			continue
		}
		seg, err := resolveSegment(lt, base)
		if err != nil {
			out.WriteString(line + "\n")
			continue
		}
		if origin == "" && refIsAbs(lt) {
			origin = seg.Scheme + "://" + seg.Host
		}
		abs := seg.String()
		tok := shortHash(abs)
		tokens[tok] = abs
		out.WriteString(signPlayerPath("/player/"+key+"/"+tok) + "\n")
	}
	if origin == "" && base.Host != "" {
		origin = base.Scheme + "://" + base.Host
	}
	return out.Bytes(), origin, tokens, nil
}

// shortHash 生成 URL 的短不透明 token（sha1 前 10 位十六进制）。
func shortHash(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:])[:10]
}

// refIsAbs 判断该分片行是否为绝对 URL（含 scheme://）。
func refIsAbs(lt string) bool {
	return strings.Contains(lt, "://")
}

// resolveSegment 把 m3u8 里的分片行解析为绝对 URL（相对行按 base 解析，绝对行直接用）。
func resolveSegment(lt string, base *url.URL) (*url.URL, error) {
	ref, err := url.Parse(lt)
	if err != nil {
		return nil, err
	}
	if ref.IsAbs() {
		return ref, nil
	}
	return base.ResolveReference(ref), nil
}

// resolveSub 把 m3u8 的相对子路径解析为绝对 URL，并要求与原源同 scheme+host（子路径白名单）。
func resolveSub(baseURL, sub string) (string, bool) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Host == "" {
		return "", false
	}
	// 拒绝 scheme 注入
	if strings.Contains(sub, "://") {
		return "", false
	}
	resolved, err := url.Parse(sub)
	if err != nil {
		return "", false
	}
	abs := base.ResolveReference(resolved)
	if !strings.EqualFold(abs.Scheme, base.Scheme) || abs.Host != base.Host {
		return "", false
	}
	return abs.String(), true
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Write(b)
}
