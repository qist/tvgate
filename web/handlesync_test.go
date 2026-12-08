package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/qist/tvgate/config"
	"gopkg.in/yaml.v3"
)

// TestReplaceSyncConfigNodeTag 验证手工构造 YAML 节点时显式设置 Tag，
// 避免序列化出 `repo: !!null qist/tvbox` 导致配置重新加载失败（回归测试）。
func TestReplaceSyncConfigNodeTag(t *testing.T) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  port: 8888\n"), &node); err != nil {
		t.Fatal(err)
	}
	entry := map[string]interface{}{
		"name":       "tvbox",
		"enabled":    true,
		"type":       "github",
		"repo":       "qist/tvbox",
		"branch":     "master",
		"token":      "",
		"interval":   "60s",
		"repo_path":  ".",
		"local_path": "tvbox",
		"only_php":   false,
		"backup":     true,
		"delete":     false,
		"timeout":    "15s",
		"protect":    []interface{}{"tv.txt", "private/"},
		"exclude":    []interface{}{"vendor/", "*.tmp"},
	}
	if err := replaceSyncConfigNode(&node, []map[string]interface{}{entry}); err != nil {
		t.Fatal(err)
	}
	out, err := yaml.Marshal(&node)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "!!null") {
		t.Fatalf("输出包含错误的 !!null 标签:\n%s", s)
	}
	// 重新解析必须成功，且值正确
	var cfg struct {
		Sync []struct {
			Name      string   `yaml:"name"`
			Enabled   bool     `yaml:"enabled"`
			Repo      string   `yaml:"repo"`
			Branch    string   `yaml:"branch"`
			LocalPath string   `yaml:"local_path"`
			Protect   []string `yaml:"protect"`
			Exclude   []string `yaml:"exclude"`
		} `yaml:"sync"`
	}
	if err := yaml.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("重新解析失败: %v\n%s", err, s)
	}
	if len(cfg.Sync) != 1 {
		t.Fatalf("sync 条目数 = %d, want 1", len(cfg.Sync))
	}
	got := cfg.Sync[0]
	if got.Name != "tvbox" || got.Repo != "qist/tvbox" || got.Branch != "master" || !got.Enabled || got.LocalPath != "tvbox" {
		t.Fatalf("字段不匹配: %+v", got)
	}
	if len(got.Protect) != 2 || got.Protect[0] != "tv.txt" {
		t.Fatalf("protect 不匹配: %+v", got.Protect)
	}
	if len(got.Exclude) != 2 || got.Exclude[0] != "vendor/" {
		t.Fatalf("exclude 不匹配: %+v", got.Exclude)
	}
}

// TestReplaceSyncConfigNodeMulti 验证多仓库列表保存
func TestReplaceSyncConfigNodeMulti(t *testing.T) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  port: 8888\n"), &node); err != nil {
		t.Fatal(err)
	}
	entries := []map[string]interface{}{
		{"name": "tvbox", "enabled": true, "repo": "qist/tvbox", "local_path": "tvbox"},
		{"name": "php", "enabled": false, "repo": "qist/php-scripts", "local_path": "www/scripts"},
	}
	if err := replaceSyncConfigNode(&node, entries); err != nil {
		t.Fatal(err)
	}
	out, err := yaml.Marshal(&node)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Sync []struct {
			Name      string `yaml:"name"`
			Repo      string `yaml:"repo"`
			LocalPath string `yaml:"local_path"`
		} `yaml:"sync"`
	}
	if err := yaml.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("重新解析失败: %v\n%s", err, string(out))
	}
	if len(cfg.Sync) != 2 {
		t.Fatalf("sync 条目数 = %d, want 2", len(cfg.Sync))
	}
	if cfg.Sync[0].Repo != "qist/tvbox" || cfg.Sync[1].Repo != "qist/php-scripts" {
		t.Fatalf("条目不匹配: %+v", cfg.Sync)
	}
}

// TestHandleSyncRun 验证手动同步接口的参数校验、仓库匹配与回调结果。
func TestHandleSyncRun(t *testing.T) {
	config.CfgMu.Lock()
	oldSync := config.Cfg.Sync
	config.Cfg.Sync = []config.SyncConfig{
		{Name: "a", Enabled: true, Repo: "o/a", Branch: "main"},
		{Name: "b", Enabled: false, Repo: "o/b", Branch: "main"},
	}
	config.CfgMu.Unlock()
	defer func() {
		config.CfgMu.Lock()
		config.Cfg.Sync = oldSync
		config.CfgMu.Unlock()
	}()

	oldFn := SyncRunFunc
	defer func() { SyncRunFunc = oldFn }()

	called := -1
	SyncRunFunc = func(index int) (string, error) {
		called = index
		return "同步完成（1ms）", nil
	}

	h := &ConfigHandler{}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/run", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.handleSyncRun(rec, req)
		return rec
	}

	rec := post(`{"index":0,"repo":"o/a","branch":"main"}`)
	if rec.Code != http.StatusOK || called != 0 {
		t.Fatalf("有效请求: code=%d called=%d body=%s", rec.Code, called, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"success"`) {
		t.Fatalf("响应缺少 success: %s", rec.Body.String())
	}

	if rec := post(`{"index":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("未启用应 400，实际 %d", rec.Code)
	}
	if rec := post(`{"index":0,"repo":"o/other"}`); rec.Code != http.StatusConflict {
		t.Fatalf("仓库不匹配应 409，实际 %d", rec.Code)
	}
	if rec := post(`{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺少 index 应 400，实际 %d", rec.Code)
	}
	if rec := post(`{"index":9}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("越界 index 应 400，实际 %d", rec.Code)
	}

	SyncRunFunc = func(int) (string, error) { return "", fmt.Errorf("boom") }
	if rec := post(`{"index":0}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("同步失败应 500，实际 %d", rec.Code)
	}
}

// TestHandleSyncConfigIncludesExclude 验证读取配置时返回 exclude 字段（前端依赖）。
func TestHandleSyncConfigIncludesExclude(t *testing.T) {
	config.CfgMu.Lock()
	oldSync := config.Cfg.Sync
	config.Cfg.Sync = []config.SyncConfig{{
		Name:    "a",
		Enabled: true,
		Repo:    "o/a",
		Exclude: []string{"vendor/", "*.tmp"},
	}}
	config.CfgMu.Unlock()
	defer func() {
		config.CfgMu.Lock()
		config.Cfg.Sync = oldSync
		config.CfgMu.Unlock()
	}()

	req := httptest.NewRequest(http.MethodGet, "/api/sync/config", nil)
	rec := httptest.NewRecorder()
	(&ConfigHandler{}).handleSyncConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"exclude":["vendor/","*.tmp"]`) {
		t.Fatalf("响应缺少 exclude: %s", rec.Body.String())
	}
}

// TestValidateSyncLocalPaths 绝对 local_path 复用 docroot 安全规则，
// sync_allowed_roots 可额外放行合法 web 根。
func TestValidateSyncLocalPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("绝对路径规则按 Unix 校验")
	}
	config.CfgMu.Lock()
	oldRoots := config.Cfg.SyncAllowedRoots
	config.Cfg.SyncAllowedRoots = []string{"/usr/share/nginx/html"}
	config.CfgMu.Unlock()
	defer func() {
		config.CfgMu.Lock()
		config.Cfg.SyncAllowedRoots = oldRoots
		config.CfgMu.Unlock()
	}()
	ok := []map[string]interface{}{
		{"local_path": "tvbox"},
		{},
		{"local_path": "/opt/nginx/conf/waf"},
		{"local_path": "/usr/share/nginx/html/yacd-meta"},
	}
	if err := validateSyncLocalPaths(ok); err != nil {
		t.Fatalf("安全路径不应被拒绝: %v", err)
	}
	for _, p := range []string{"/", "/etc", "/etc/nginx", "/root/x", "/opt/.ssh/x"} {
		if err := validateSyncLocalPaths([]map[string]interface{}{{"local_path": p}}); err == nil {
			t.Errorf("local_path=%q 应被拒绝", p)
		}
	}
}

// TestNormalizeSyncAllowedRoots 放行根目录必须是绝对路径、去重、非硬禁区。
func TestNormalizeSyncAllowedRoots(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("绝对路径规则按 Unix 校验")
	}
	got, err := normalizeSyncAllowedRoots([]string{" /usr/share/nginx/html ", "/usr/share/nginx/html", "", "/apps/nginx/html"})
	if err != nil {
		t.Fatalf("安全路径不应报错: %v", err)
	}
	if len(got) != 2 || got[0] != "/usr/share/nginx/html" || got[1] != "/apps/nginx/html" {
		t.Fatalf("规范化/去重结果错误: %v", got)
	}
	for _, p := range []string{"relative/path", "/", "/etc", "/root/data"} {
		if _, err := normalizeSyncAllowedRoots([]string{p}); err == nil {
			t.Errorf("放行根目录 %q 应被拒绝", p)
		}
	}
}

// TestReplaceSyncAllowedRootsNode 写入/覆盖顶层 sync_allowed_roots 且只保留一个键。
func TestReplaceSyncAllowedRootsNode(t *testing.T) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  port: 8888\nsync: []\n"), &node); err != nil {
		t.Fatal(err)
	}
	if err := replaceSyncAllowedRootsNode(&node, []string{"/usr/share/nginx/html"}); err != nil {
		t.Fatal(err)
	}
	if err := replaceSyncAllowedRootsNode(&node, []string{"/usr/share/nginx/html", "/apps/nginx/html"}); err != nil {
		t.Fatal(err)
	}
	out, err := yaml.Marshal(&node)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Roots []string `yaml:"sync_allowed_roots"`
	}
	if err := yaml.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("重新解析失败: %v\n%s", err, out)
	}
	if len(cfg.Roots) != 2 || cfg.Roots[0] != "/usr/share/nginx/html" || cfg.Roots[1] != "/apps/nginx/html" {
		t.Fatalf("放行根目录不匹配: %+v", cfg.Roots)
	}
	if strings.Count(string(out), "sync_allowed_roots:") != 1 {
		t.Fatalf("sync_allowed_roots 键重复:\n%s", out)
	}
}

// TestTrustedConfigFilePath 配置文件路径只来自启动参数：空值拒绝、相对路径转绝对、绝对路径原样。
func TestTrustedConfigFilePath(t *testing.T) {
	old := *config.ConfigFilePath
	t.Cleanup(func() { *config.ConfigFilePath = old })

	*config.ConfigFilePath = ""
	if _, err := trustedConfigFilePath(); err == nil {
		t.Fatal("空配置路径应报错")
	}

	*config.ConfigFilePath = "relative/config.yaml"
	p, err := trustedConfigFilePath()
	if err != nil || !filepath.IsAbs(p) {
		t.Fatalf("相对路径应转为绝对路径: %q, %v", p, err)
	}

	abs := filepath.Join(t.TempDir(), "config.yaml")
	*config.ConfigFilePath = abs
	p, err = trustedConfigFilePath()
	if err != nil || p != abs {
		t.Fatalf("绝对路径应保持不变: %q, %v", p, err)
	}
}
