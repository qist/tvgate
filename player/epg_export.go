package player

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// XMLTV 导出（对外 EPG 接口）：
//
//	/api/player/epg.xml     完整 XMLTV（含当前订阅频道与已加载 EPG 数据）
//	/api/player/epg.xml.gz  同一内容 gzip 压缩（可直接填到 M3U 的 x-tvg-url）
//
// 可选参数：
//
//	ch=/name=<频道名或tvg-id>  只导出指定频道（走与 /api/player/epg?ch= 相同的查询链，
//	                          兼容模板源与整份 XMLTV 源；date 缺省今天）
//	date=YYYYMMDD / YYYY-MM-DD 限定某一天（完整导出时省略则输出全部已加载日期）

type xmltvDocument struct {
	XMLName       xml.Name         `xml:"tv"`
	GeneratorName string           `xml:"generator-info-name,attr,omitempty"`
	GeneratorURL  string           `xml:"generator-info-url,attr,omitempty"`
	Channels      []xmltvChannel   `xml:"channel"`
	Programmes    []xmltvProgramme `xml:"programme"`
}

type epgXMLCacheEntry struct {
	body []byte
	at   time.Time
}

const epgXMLCacheTTL = 2 * time.Minute

// ServeEPGXML GET /api/player/epg.xml 与 /api/player/epg.xml.gz
func (h *Handler) ServeEPGXML(w http.ResponseWriter, r *http.Request) {
	if !h.requireToken(w, r) {
		return
	}
	q := r.URL.Query()
	chFilter := strings.TrimSpace(q.Get("ch"))
	if chFilter == "" {
		chFilter = strings.TrimSpace(q.Get("name"))
	}
	dateRaw := strings.TrimSpace(q.Get("date"))
	dateFilter := ""
	if dateRaw != "" {
		dateFilter = normalizeEPGDate(dateRaw)
	}
	gzipOut := strings.HasSuffix(strings.ToLower(r.URL.Path), ".gz")
	cacheKey := ""
	if chFilter == "" {
		cacheKey = requestBaseURL(r) + "\x00" + dateFilter + "\x00" + strconv.FormatBool(gzipOut)
		h.epgXMLCacheMu.Lock()
		if e, ok := h.epgXMLCache[cacheKey]; ok && time.Since(e.at) < epgXMLCacheTTL {
			body := e.body
			h.epgXMLCacheMu.Unlock()
			writeEPGXMLResponse(w, gzipOut, body)
			return
		}
		h.epgXMLCacheMu.Unlock()
	}
	doc := h.buildXMLTV(r.Context(), r, chFilter, dateFilter)
	raw, err := xml.Marshal(doc)
	if err != nil {
		http.Error(w, "build xmltv failed", http.StatusInternalServerError)
		return
	}
	body := append([]byte(xml.Header), raw...)
	if gzipOut {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(body); err != nil {
			http.Error(w, "gzip failed", http.StatusInternalServerError)
			return
		}
		if err := zw.Close(); err != nil {
			http.Error(w, "gzip failed", http.StatusInternalServerError)
			return
		}
		body = buf.Bytes()
	}
	if cacheKey != "" {
		h.epgXMLCacheMu.Lock()
		if len(h.epgXMLCache) > 32 {
			h.epgXMLCache = make(map[string]epgXMLCacheEntry)
		}
		if h.epgXMLCache == nil {
			h.epgXMLCache = make(map[string]epgXMLCacheEntry)
		}
		h.epgXMLCache[cacheKey] = epgXMLCacheEntry{body: body, at: time.Now()}
		h.epgXMLCacheMu.Unlock()
	}
	writeEPGXMLResponse(w, gzipOut, body)
}

func writeEPGXMLResponse(w http.ResponseWriter, gzipOut bool, body []byte) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	if gzipOut {
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `inline; filename="epg.xml.gz"`)
	} else {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Content-Disposition", `inline; filename="epg.xml"`)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// buildXMLTV 组装 XMLTV 文档：单频道过滤走 serveEPGQuery（模板 + XMLTV 互补）；
// 完整导出以当前订阅频道为骨架逐个匹配已加载 XMLTV 数据（缺失时按需补模板源），
// 并补上 XMLTV 中未被订阅覆盖的频道。
func (h *Handler) buildXMLTV(ctx context.Context, r *http.Request, chFilter, dateFilter string) *xmltvDocument {
	doc := &xmltvDocument{
		GeneratorName: "tvgate",
		GeneratorURL:  requestBaseURL(r),
	}
	if chFilter != "" {
		name := chFilter
		id := name
		names := []string{name}
		var tvgID string
		if ch := h.mgr.FindChannel(name); ch != nil {
			tvgID = ch.TVGID
			if ch.TVGID != "" {
				id = ch.TVGID
			}
			names = uniqueNonEmpty([]string{ch.Name, ch.TVGName, name})
		}
		date := dateFilter
		if date == "" {
			date = time.Now().Format("20060102")
		}
		progs := h.serveEPGQuery(ctx, tvgID, name, date)
		if isPlaceholderSchedule(progs) {
			progs = nil
		}
		doc.Channels = append(doc.Channels, xmltvChannel{ID: id, Names: names})
		doc.Programmes = append(doc.Programmes, convertProgrammes(id, date, progs)...)
		return doc
	}

	usedIDs := map[string]bool{}
	matchedNorm := map[string]bool{}
	addChannel := func(id string, names []string, date string, progs []Program) {
		if id == "" {
			id = firstNonEmpty(names...)
		}
		if id == "" || usedIDs[id] {
			return
		}
		usedIDs[id] = true
		if len(names) == 0 {
			names = []string{id}
		}
		doc.Channels = append(doc.Channels, xmltvChannel{ID: id, Names: names})
		doc.Programmes = append(doc.Programmes, convertProgrammes(id, date, progs)...)
	}

	chans := h.mgr.Channels()
	for _, c := range chans {
		keys := uniqueNonEmpty([]string{c.TVGID, c.TVGName, c.Name, stripQualitySuffix(c.Name)})
		for _, n := range keys {
			if nn := normalizeChannelName(n); nn != "" {
				matchedNorm[nn] = true
			}
		}
		id := firstNonEmpty(c.TVGID, c.TVGName, c.Name)
		if usedIDs[id] {
			id = firstNonEmpty(c.Name, c.TVGName, c.TVGID, c.Key)
		}
		// 完整导出只使用已加载的 XMLTV 库（已合并多源），不在请求路径上按频道批量
		// 请求模板源：公共接口不能因一次请求放大成上千次外网抓取。模板源通过
		// ?ch= 单频道导出按需查询（serveEPGQuery 支持模板 + XMLTV 互补）。
		progs := h.mgr.EPG().AllPrograms(keys...)
		if dateFilter != "" {
			progs = filterProgrammesByDate(progs, dateFilter)
		}
		addChannel(id, uniqueNonEmpty([]string{c.Name, c.TVGName}), dateFilter, progs)
	}

	// 补上已加载 XMLTV 中未被订阅覆盖的频道（对外 EPG 服务可查询更多频道）。
	for _, bc := range h.mgr.EPG().Channels() {
		if bc.ID == "" || usedIDs[bc.ID] {
			continue
		}
		covered := false
		for _, n := range bc.Names {
			if nn := normalizeChannelName(n); nn != "" && matchedNorm[nn] {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		progs := h.mgr.EPG().AllPrograms(bc.ID)
		if dateFilter != "" {
			progs = filterProgrammesByDate(progs, dateFilter)
		}
		if len(progs) == 0 {
			continue
		}
		addChannel(bc.ID, bc.Names, dateFilter, progs)
	}
	return doc
}

func convertProgrammes(channelID, date string, progs []Program) []xmltvProgramme {
	if len(progs) == 0 {
		return nil
	}
	out := make([]xmltvProgramme, 0, len(progs))
	// 同一频道内若同时有完整日期与当天时刻，按转换后的开始时间排序。
	type timed struct {
		startKey string
		prog     xmltvProgramme
	}
	items := make([]timed, 0, len(progs))
	for _, p := range progs {
		start, stop := xmltvProgrammeTimes(date, p)
		item := xmltvProgramme{
			Channel: channelID,
			Start:   start,
			Stop:    stop,
			Title:   []xmltvTitle{{Value: p.Title}},
		}
		if p.Desc != "" {
			item.Desc = []xmltvTitle{{Value: p.Desc}}
		}
		items = append(items, timed{startKey: start, prog: item})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].startKey < items[j].startKey })
	for _, it := range items {
		out = append(out, it.prog)
	}
	return out
}

func filterProgrammesByDate(progs []Program, date string) []Program {
	if date == "" {
		return progs
	}
	out := make([]Program, 0, len(progs))
	for _, p := range progs {
		if len(p.Start) >= 8 && p.Start[:8] == date {
			out = append(out, p)
		}
	}
	return out
}

var xmltvClockRe = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::(\d{2}))?$`)
var xmltvDigitsRe = regexp.MustCompile(`^(\d{8,14})(?:\s*([+-]\d{2}:?\d{2}|Z))?$`)

// xmltvProgrammeTimes 把内部 Program 的起止时间规范为 XMLTV 时间串
// （YYYYMMDDHHMMSS ±hhmm）。模板源常见的 "HH:MM" 结合 date 补全日期与时区；
// 只有时刻且 stop <= start 时按跨天处理（次日）。
func xmltvProgrammeTimes(date string, p Program) (start, stop string) {
	sStr, st, okS := normalizeXMLTVTime(p.Start, date)
	eStr, et, okE := normalizeXMLTVTime(p.Stop, date)
	if okS && okE && !et.After(st) && xmltvClockRe.MatchString(strings.TrimSpace(p.Stop)) {
		et = time.Date(et.Year(), et.Month(), et.Day()+1, et.Hour(), et.Minute(), et.Second(), 0, et.Location())
		eStr = et.Format("20060102150405 -0700")
	}
	return sStr, eStr
}

func normalizeXMLTVTime(raw, date string) (string, time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", time.Time{}, false
	}
	if m := xmltvClockRe.FindStringSubmatch(s); m != nil {
		d := date
		if len(d) != 8 {
			d = time.Now().Format("20060102")
		}
		hh, _ := strconv.Atoi(m[1])
		mm, _ := strconv.Atoi(m[2])
		ss := 0
		if m[3] != "" {
			ss, _ = strconv.Atoi(m[3])
		}
		t := time.Date(
			atoiDefault(d[0:4]), time.Month(atoiDefault(d[4:6])), atoiDefault(d[6:8]),
			hh, mm, ss, 0, time.Local,
		)
		return t.Format("20060102150405 -0700"), t, true
	}
	if m := xmltvDigitsRe.FindStringSubmatch(s); m != nil {
		digits := m[1]
		for len(digits) < 14 {
			digits += "0"
		}
		tz := m[2]
		if tz == "" {
			if t, err := time.ParseInLocation("20060102150405", digits, time.Local); err == nil {
				return t.Format("20060102150405 -0700"), t, true
			}
			return digits, time.Time{}, false
		}
		normTZ := tz
		if normTZ == "Z" {
			normTZ = "+0000"
		}
		normTZ = strings.ReplaceAll(normTZ, ":", "")
		if t, err := time.Parse("20060102150405 -0700", digits+" "+normTZ); err == nil {
			return digits + " " + normTZ, t, true
		}
		return digits + " " + normTZ, time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006/01/02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.In(time.Local).Format("20060102150405 -0700"), t, true
		}
	}
	return s, time.Time{}, false
}

func atoiDefault(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
