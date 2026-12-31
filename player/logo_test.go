package player

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qist/tvgate/config"
)

func isolatePlayerConfigPath(t *testing.T) {
	t.Helper()
	old := config.ConfigFilePath
	p := filepath.Join(t.TempDir(), "config.yaml")
	config.ConfigFilePath = &p
	t.Cleanup(func() { config.ConfigFilePath = old })
}

func TestServeLogoMultiSourceFallback(t *testing.T) {
	isolatePlayerConfigPath(t)
	no := false
	config.Cfg.HTTP.InsecureSkipVerify = &no
	config.Cfg.HTTP.DisableKeepAlives = &no

	var firstHits, secondHits int
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstHits++
		http.NotFound(w, r)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits++
		if r.URL.Path == "/CCTV1" {
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("PNG2"))
			return
		}
		http.NotFound(w, r)
	}))
	defer second.Close()

	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("央视,#genre#\nCCTV1,rtsp://10.0.0.1/live/c1.smil\n"))
	}))
	defer sub.Close()

	setTestPlayer(config.PlayerConfig{
		Enabled:      true,
		Subscription: sub.URL,
		Logo:         first.URL + "/{name}",
		Logos:        []string{second.URL + "/{name}"},
	}, t)
	mgr := NewManager(&config.Cfg.Player)
	mgr.httpClient = sub.Client()
	mgr.Reload()
	h := NewHandler(mgr)

	// 第一个台标来源（404）回退到其他台标来源
	rr := httptest.NewRecorder()
	h.ServeLogo(rr, httptest.NewRequest("GET", "/api/player/logo?ch=CCTV1", nil))
	if rr.Code != http.StatusFound {
		t.Fatalf("应回退到第二个来源并 302, got %d body=%s", rr.Code, rr.Body.String())
	}
	if loc := rr.Header().Get("Location"); loc != second.URL+"/CCTV1" {
		t.Fatalf("跳转地址不对: %q", loc)
	}
	if firstHits != 1 || secondHits != 1 {
		t.Fatalf("探测命中次数不符: first=%d second=%d", firstHits, secondHits)
	}

	// 路径式接口
	rrPath := httptest.NewRecorder()
	h.ServeLogoPath(rrPath, httptest.NewRequest("GET", "/api/player/logo/"+url.PathEscape("CCTV1"), nil))
	if rrPath.Code != http.StatusFound || rrPath.Header().Get("Location") != second.URL+"/CCTV1" {
		t.Fatalf("路径式台标接口不对: code=%d loc=%q", rrPath.Code, rrPath.Header().Get("Location"))
	}

	// JSON 模式
	rrJSON := httptest.NewRecorder()
	h.ServeLogo(rrJSON, httptest.NewRequest("GET", "/api/player/logo?ch=CCTV1&format=json", nil))
	if rrJSON.Code != http.StatusOK {
		t.Fatalf("JSON 模式应 200, got %d", rrJSON.Code)
	}
	var resp struct {
		Name string `json:"name"`
		Logo string `json:"logo"`
	}
	if err := json.Unmarshal(rrJSON.Body.Bytes(), &resp); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}
	if resp.Name != "CCTV1" || resp.Logo != second.URL+"/CCTV1" {
		t.Fatalf("JSON 响应不对: %+v", resp)
	}

	// 不存在的频道 → 404
	rr404 := httptest.NewRecorder()
	h.ServeLogo(rr404, httptest.NewRequest("GET", "/api/player/logo?ch=NOTEXIST", nil))
	if rr404.Code != http.StatusNotFound {
		t.Fatalf("不存在台标应 404, got %d", rr404.Code)
	}
	// 参数缺失 → 400
	rr400 := httptest.NewRecorder()
	h.ServeLogo(rr400, httptest.NewRequest("GET", "/api/player/logo", nil))
	if rr400.Code != http.StatusBadRequest {
		t.Fatalf("缺参数应 400, got %d", rr400.Code)
	}
}

// TXT 订阅内嵌 logo= 模板（可多行）也作为对外台标接口的多来源：当前来源缺失自动
// 回退其他来源；即使频道不在订阅内，也能按外部查询名直接套用这些模板。
func TestServeLogoTxtInlineSources(t *testing.T) {
	isolatePlayerConfigPath(t)
	no := false
	config.Cfg.HTTP.InsecureSkipVerify = &no
	config.Cfg.HTTP.DisableKeepAlives = &no

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/CCTV1" || r.URL.Path == "/未知台" {
			w.Write([]byte("PNG"))
			return
		}
		http.NotFound(w, r)
	}))
	defer second.Close()

	body := "央视,#genre#\n" +
		"logo=" + first.URL + "/{name}\n" +
		"logo=" + second.URL + "/{name}\n" +
		"CCTV1,rtsp://10.0.0.1/live/c1.smil\n"
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer sub.Close()

	setTestPlayer(config.PlayerConfig{Enabled: true, Subscription: sub.URL}, t)
	mgr := NewManager(&config.Cfg.Player)
	mgr.httpClient = sub.Client()
	mgr.Reload()
	h := NewHandler(mgr)

	// 订阅内频道：第一来源 404 → 第二来源命中
	rr := httptest.NewRecorder()
	h.ServeLogo(rr, httptest.NewRequest("GET", "/api/player/logo?ch=CCTV1", nil))
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != second.URL+"/CCTV1" {
		t.Fatalf("TXT 内嵌 logo 多源回退不对: code=%d loc=%q", rr.Code, rr.Header().Get("Location"))
	}
	// 订阅外频道：直接按查询名套用 TXT 的 logo= 模板
	rrOut := httptest.NewRecorder()
	h.ServeLogo(rrOut, httptest.NewRequest("GET", "/api/player/logo?ch="+url.QueryEscape("未知台"), nil))
	if rrOut.Code != http.StatusFound || rrOut.Header().Get("Location") != second.URL+"/"+url.PathEscape("未知台") {
		t.Fatalf("订阅外频道按 TXT logo 模板查询不对: code=%d loc=%q", rrOut.Code, rrOut.Header().Get("Location"))
	}
}

func TestServeLogoLocalDirAndList(t *testing.T) {
	isolatePlayerConfigPath(t)
	no := false
	config.Cfg.HTTP.InsecureSkipVerify = &no
	config.Cfg.HTTP.DisableKeepAlives = &no

	logoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(logoDir, "CCTV1.png"), []byte("LOCALPNG"), 0644); err != nil {
		t.Fatal(err)
	}
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("央视,#genre#\nCCTV1,rtsp://10.0.0.1/live/c1.smil\n"))
	}))
	defer sub.Close()

	setTestPlayer(config.PlayerConfig{Enabled: true, Subscription: sub.URL, LogoDir: logoDir}, t)
	mgr := NewManager(&config.Cfg.Player)
	mgr.httpClient = sub.Client()
	mgr.Reload()
	h := NewHandler(mgr)

	rr := httptest.NewRecorder()
	h.ServeLogo(rr, httptest.NewRequest("GET", "/api/player/logo?ch=CCTV1", nil))
	if rr.Code != http.StatusOK || rr.Body.String() != "LOCALPNG" {
		t.Fatalf("本地台标应直出图片: code=%d body=%q", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "image/png") {
		t.Fatalf("Content-Type 不对: %q", ct)
	}

	// 不在订阅里的频道按名命中本地 logo_dir
	rrOther := httptest.NewRecorder()
	h.ServeLogo(rrOther, httptest.NewRequest("GET", "/api/player/logo?ch="+url.QueryEscape("CCTV1")+"&format=json", nil))
	if rrOther.Code != http.StatusOK || !strings.Contains(rrOther.Body.String(), "/player/logo/CCTV1.png") {
		t.Fatalf("本地台标 JSON 响应不对: code=%d body=%s", rrOther.Code, rrOther.Body.String())
	}

	// 批量清单
	rrList := httptest.NewRecorder()
	h.ServeLogos(rrList, httptest.NewRequest("GET", "/api/player/logos", nil))
	if rrList.Code != http.StatusOK {
		t.Fatalf("logos 应 200, got %d", rrList.Code)
	}
	var listResp struct {
		List []struct {
			Name string `json:"name"`
			API  string `json:"api"`
		} `json:"list"`
	}
	if err := json.Unmarshal(rrList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("logos JSON 解析失败: %v", err)
	}
	if len(listResp.List) != 1 || listResp.List[0].Name != "CCTV1" || !strings.Contains(listResp.List[0].API, "/api/player/logo?ch=CCTV1") {
		t.Fatalf("logos 清单不对: %+v", listResp)
	}
}
