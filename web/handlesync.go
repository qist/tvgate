package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qist/tvgate/config/load"
	"github.com/qist/tvgate/logger"

	"github.com/qist/tvgate/config"
	"github.com/qist/tvgate/updater"
	"gopkg.in/yaml.v3"
)

// syncFieldOrder 控制保存到 YAML 时字段的固定顺序
var syncFieldOrder = []string{
	"name", "enabled", "type", "host", "repo", "branch", "token",
	"interval", "repo_path", "local_path", "only_php", "backup", "delete", "protect", "exclude", "timeout",
}

// handleSyncConfig 处理仓库同步配置获取请求（返回仓库列表）
func (h *ConfigHandler) handleSyncConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")

	config.CfgMu.RLock()
	syncList := config.Cfg.Sync
	config.CfgMu.RUnlock()

	items := make([]map[string]interface{}, 0, len(syncList))
	for _, s := range syncList {
		items = append(items, map[string]interface{}{
			"name":       s.Name,
			"enabled":    s.Enabled,
			"type":       s.Type,
			"host":       s.Host,
			"repo":       s.Repo,
			"branch":     s.Branch,
			"token":      maskToken(s.Token), // 令牌不回显真值，仅掩码占位（前端填写新值可见，保存后不可再看）
			"interval":   formatDuration(s.Interval),
			"repo_path":  s.RepoPath,
			"local_path": s.LocalPath,
			"only_php":   s.OnlyPHP,
			"backup":     boolOr(s.Backup, true),
			"delete":     boolOr(s.Delete, false),
			"protect":    s.Protect,
			"exclude":    s.Exclude,
			"timeout":    formatDuration(s.Timeout),
		})
	}
	_ = json.NewEncoder(w).Encode(items)
}

// maskToken 返回凭据掩码占位符（仅在已配置时），与 global_auth 的 credentialMask 一致
func maskToken(v string) string {
	if v == "" {
		return ""
	}
	return credentialMask
}

// resolveSyncTokens 将前端提交条目中的掩码占位 token 替换为原始值（未改动则保留原配置，不回显不覆盖）
func resolveSyncTokens(entries []map[string]interface{}, old []config.SyncConfig) []map[string]interface{} {
	resolved := make([]map[string]interface{}, len(entries))
	for i, e := range entries {
		ne := make(map[string]interface{}, len(e))
		for k, v := range e {
			ne[k] = v
		}
		if t, ok := ne["token"].(string); ok && t == credentialMask {
			if i < len(old) {
				ne["token"] = old[i].Token
			} else {
				ne["token"] = ""
			}
		}
		resolved[i] = ne
	}
	return resolved
}

// handleSyncConfigSave 处理仓库同步配置保存请求（整体替换 sync 列表）
func (h *ConfigHandler) handleSyncConfigSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	var entries []map[string]interface{}
	if err := json.Unmarshal(body, &entries); err != nil {
		http.Error(w, "解析JSON失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	// 快照原始配置，掩码占位 token 需保留原值（不回显不覆盖）
	config.CfgMu.RLock()
	oldSync := config.Cfg.Sync
	config.CfgMu.RUnlock()
	entries = resolveSyncTokens(entries, oldSync)

	// 绝对 local_path 必须通过安全校验（与 PHP docroot 同一套规则），
	// 防止通过保存接口把同步目标指到 /、/etc、/root、.ssh 等敏感目录。
	if err := validateSyncLocalPaths(entries); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// 读取配置文件（yaml.Node 保留注释与格式）
	configPath, data, err := readAppConfigFile()
	if err != nil {
		http.Error(w, "读取配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	var fullNode yaml.Node
	if err := yaml.Unmarshal(data, &fullNode); err != nil {
		http.Error(w, "解析配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := replaceSyncConfigNode(&fullNode, entries); err != nil {
		http.Error(w, "更新配置失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	updatedData, err := yaml.Marshal(&fullNode)
	if err != nil {
		http.Error(w, "序列化配置失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 备份后写入
	if _, err := backupConfigFile(configPath, updatedData); err != nil {
		http.Error(w, "创建备份文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := writeAppConfigFile(configPath, updatedData); err != nil {
		http.Error(w, "写入配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 立即重载内存配置：各 GET API 读 config.Cfg，磁盘变更要等 fsnotify
	// 防抖（reload: 5 秒）后才重新加载——保存后不等防抖，前端立即读到新值
	if err := load.LoadConfig(configPath); err != nil {
		logger.LogPrintf("保存后重载配置失败: %v", err)
	}

	// 更新内存配置（配置写入会触发 watch 热加载重启 sync，此处同步保证即时生效）
	config.CfgMu.Lock()
	config.Cfg.Sync = make([]config.SyncConfig, 0, len(entries))
	for _, e := range entries {
		var s config.SyncConfig
		applySyncConfigFields(&s, e)
		config.Cfg.Sync = append(config.Cfg.Sync, s)
	}
	config.CfgMu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "success", "message": "配置保存成功"})
}

// replaceSyncConfigNode 整体替换 YAML 中的 sync 节点为条目序列（不存在则创建）。
// 每个条目由前端的 map 构造为 yaml.MappingNode，字段显式带 Tag 防 !!null 误判。
func replaceSyncConfigNode(node *yaml.Node, entries []map[string]interface{}) error {
	if node.Kind != yaml.DocumentNode || len(node.Content) == 0 {
		return fmt.Errorf("无效的YAML文档节点")
	}
	root := node.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("根节点不是映射节点")
	}

	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, e := range entries {
		item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, key := range syncFieldOrder {
			if v, ok := e[key]; ok && v != nil {
				updateField(item, key, v)
			}
		}
		if v, ok := e["protect"].([]interface{}); ok {
			updateStringArrayField(item, "protect", v)
		}
		if v, ok := e["exclude"].([]interface{}); ok {
			updateStringArrayField(item, "exclude", v)
		}
		seq.Content = append(seq.Content, item)
	}

	// 查找并替换 sync 节点
	for i := 0; i < len(root.Content); i += 2 {
		keyNode := root.Content[i]
		if keyNode.Kind == yaml.ScalarNode && keyNode.Value == "sync" {
			root.Content[i+1] = seq
			return nil
		}
	}
	// 不存在则创建
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "sync"}
	root.Content = append(root.Content, keyNode, seq)
	return nil
}

// validateSyncLocalPaths 校验同步目标的绝对路径：沿用 PHP docroot 的安全规则
// （拒绝 /、系统/敏感目录、隐藏目录、配置/程序所在目录，并解析符号链接）。
// 相对路径锚定 php docroot，由 sync 引擎做穿越校验，这里不处理。
func validateSyncLocalPaths(entries []map[string]interface{}) error {
	config.CfgMu.RLock()
	roots := append([]string(nil), config.Cfg.SyncAllowedRoots...)
	config.CfgMu.RUnlock()
	for _, e := range entries {
		lp, _ := e["local_path"].(string)
		lp = strings.TrimSpace(lp)
		if lp == "" || !filepath.IsAbs(lp) {
			continue
		}
		if err := config.ValidateSyncRoot(lp, roots); err != nil {
			return fmt.Errorf("local_path 不安全（%s）：%v", lp, err)
		}
	}
	return nil
}

// applySyncConfigFields 将前端提交的单个条目 JSON 字段应用到 SyncConfig
func applySyncConfigFields(sync *config.SyncConfig, m map[string]interface{}) {
	if v, ok := m["name"].(string); ok {
		sync.Name = v
	}
	if v, ok := m["enabled"].(bool); ok {
		sync.Enabled = v
	}
	if v, ok := m["type"].(string); ok {
		sync.Type = v
	}
	if v, ok := m["host"].(string); ok {
		sync.Host = v
	}
	if v, ok := m["repo"].(string); ok {
		sync.Repo = v
	}
	if v, ok := m["branch"].(string); ok {
		sync.Branch = v
	}
	if v, ok := m["token"].(string); ok {
		sync.Token = v
	}
	if v, ok := m["interval"].(string); ok {
		if d, err := time.ParseDuration(v); err == nil {
			sync.Interval = d
		}
	}
	if v, ok := m["repo_path"].(string); ok {
		sync.RepoPath = v
	}
	if v, ok := m["local_path"].(string); ok {
		sync.LocalPath = v
	}
	if v, ok := m["only_php"].(bool); ok {
		sync.OnlyPHP = v
	}
	if v, ok := m["backup"].(bool); ok {
		sync.Backup = &v
	}
	if v, ok := m["delete"].(bool); ok {
		sync.Delete = &v
	}
	if v, ok := m["timeout"].(string); ok {
		if d, err := time.ParseDuration(v); err == nil {
			sync.Timeout = d
		}
	}
	if v, ok := m["protect"].([]interface{}); ok {
		sync.Protect = make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				sync.Protect = append(sync.Protect, s)
			}
		}
	}
	if v, ok := m["exclude"].([]interface{}); ok {
		sync.Exclude = make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				sync.Exclude = append(sync.Exclude, s)
			}
		}
	}
}

// boolOr 返回 *bool 指向的值，nil 时返回默认值
func boolOr(b *bool, def bool) bool {
	if b == nil {
		return def
	}
	return *b
}

// SyncRunFunc 手动触发一次同步的回调，由 server/main 注入（web 不能直接 import sync，
// 否则 sync → web（PHP 语法校验）会形成循环依赖）。
var SyncRunFunc func(index int) (string, error)

// handleSyncRun 处理「立即同步」请求：按已保存配置的仓库下标触发一次同步。
// 请求体：{"index":0,"repo":"owner/repo","branch":"main"}；repo/branch 用于防止
// 前端未保存的增删导致下标错位，与实际配置不一致时拒绝执行。
func (h *ConfigHandler) handleSyncRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	var req struct {
		Index  *int   `json:"index"`
		Repo   string `json:"repo"`
		Branch string `json:"branch"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Index == nil {
		http.Error(w, "解析JSON失败或缺少 index", http.StatusBadRequest)
		return
	}
	index := *req.Index

	config.CfgMu.RLock()
	entryCount := len(config.Cfg.Sync)
	var entry config.SyncConfig
	if index >= 0 && index < entryCount {
		entry = config.Cfg.Sync[index]
	}
	config.CfgMu.RUnlock()

	if index < 0 || index >= entryCount {
		http.Error(w, "仓库不存在，请刷新页面后重试", http.StatusBadRequest)
		return
	}
	if !entry.Enabled {
		http.Error(w, "仓库未启用，请先勾选启用并保存", http.StatusBadRequest)
		return
	}
	if req.Repo != "" && (entry.Repo != req.Repo || (req.Branch != "" && entry.Branch != req.Branch)) {
		http.Error(w, "配置已变化，请先保存后再同步", http.StatusConflict)
		return
	}
	if SyncRunFunc == nil {
		http.Error(w, "手动同步不可用", http.StatusServiceUnavailable)
		return
	}

	msg, err := SyncRunFunc(index)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "error",
			"message": err.Error(),
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "success",
		"message": msg,
	})
}

// handleSyncAllowedRoots 返回顶层 sync_allowed_roots（绝对 local_path 的放行根目录）。
func (h *ConfigHandler) handleSyncAllowedRoots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	config.CfgMu.RLock()
	roots := append([]string(nil), config.Cfg.SyncAllowedRoots...)
	config.CfgMu.RUnlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(roots)
}

// normalizeSyncAllowedRoots 校验并规范化放行根目录：
// 必须是绝对路径、非根目录、不在 /etc、/root 等硬禁区。
func normalizeSyncAllowedRoots(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("放行根目录必须是绝对路径: %s", p)
		}
		p = filepath.Clean(p)
		if err := config.ValidateSyncRootAncestor(p); err != nil {
			return nil, fmt.Errorf("放行根目录不安全（%s）：%v", p, err)
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, nil
}

// trustedConfigFilePath 返回进程启动时 -config 指定的配置文件路径。
// 该路径只来源于启动参数（config.ConfigFilePath），与 HTTP 请求参数无关，
// 客户端无法控制，因此不存在请求驱动的路径穿越；这里仍做 Clean/Abs 规范化，
// 便于审计与静态扫描识别。
func trustedConfigFilePath() (string, error) {
	if config.ConfigFilePath == nil || strings.TrimSpace(*config.ConfigFilePath) == "" {
		return "", fmt.Errorf("未找到配置文件")
	}
	p := filepath.Clean(*config.ConfigFilePath)
	if !filepath.IsAbs(p) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", fmt.Errorf("解析配置文件路径失败: %v", err)
		}
		p = abs
	}
	return p, nil
}

// readAppConfigFile 读取 -config 启动参数指定的配置文件。
// 注意：这是进程级配置，不是 HTTP 请求参数；路径完全由启动参数决定，
// 客户端无法控制，不存在请求驱动的路径穿越。封装在此处便于统一审计。
func readAppConfigFile() (string, []byte, error) {
	p, err := trustedConfigFilePath()
	if err != nil {
		return "", nil, err
	}
	// #nosec G304 -- 路径来自 -config 启动参数，不是请求输入
	data, err := os.ReadFile(p)
	if err != nil {
		return p, nil, err
	}
	return p, data, nil
}

// writeAppConfigFile 写回 -config 指定的配置文件（原子替换）。
func writeAppConfigFile(configPath string, data []byte) error {
	tmp := configPath + ".tmp"
	// #nosec G304 -- 路径来自 -config 启动参数，不是请求输入
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, configPath)
}

// handleSyncAllowedRootsSave 保存顶层 sync_allowed_roots（整体替换）。
func (h *ConfigHandler) handleSyncAllowedRootsSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	var req struct {
		Roots []string `json:"roots"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		// 兼容直接提交字符串数组
		var arr []string
		if err2 := json.Unmarshal(body, &arr); err2 != nil {
			http.Error(w, "解析JSON失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		req.Roots = arr
	}
	roots, err := normalizeSyncAllowedRoots(req.Roots)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	configPath, data, err := readAppConfigFile()
	if err != nil {
		http.Error(w, "读取配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	var fullNode yaml.Node
	if err := yaml.Unmarshal(data, &fullNode); err != nil {
		http.Error(w, "解析配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := replaceSyncAllowedRootsNode(&fullNode, roots); err != nil {
		http.Error(w, "更新配置失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	updatedData, err := yaml.Marshal(&fullNode)
	if err != nil {
		http.Error(w, "序列化配置失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := backupConfigFile(configPath, updatedData); err != nil {
		http.Error(w, "创建备份文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := writeAppConfigFile(configPath, updatedData); err != nil {
		http.Error(w, "写入配置文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := load.LoadConfig(configPath); err != nil {
		logger.LogPrintf("保存 sync_allowed_roots 后重载配置失败: %v", err)
	}
	config.CfgMu.Lock()
	config.Cfg.SyncAllowedRoots = append([]string(nil), roots...)
	config.CfgMu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "success", "message": "放行根目录已保存"})
}

// replaceSyncAllowedRootsNode 整体替换/创建顶层 sync_allowed_roots 节点。
func replaceSyncAllowedRootsNode(node *yaml.Node, roots []string) error {
	if node.Kind != yaml.DocumentNode || len(node.Content) == 0 {
		return fmt.Errorf("无效的YAML文档节点")
	}
	root := node.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("根节点不是映射节点")
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, p := range roots {
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: p})
	}
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Kind == yaml.ScalarNode && root.Content[i].Value == "sync_allowed_roots" {
			root.Content[i+1] = seq
			return nil
		}
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "sync_allowed_roots"},
		seq,
	)
	return nil
}

// handleSyncBranches 获取指定仓库的分支列表（供前端下拉选择）。
// token 为掩码占位时从已存配置解析真实 token（只读，不回显）。
func (h *ConfigHandler) handleSyncBranches(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	typ := q.Get("type")
	if typ == "" {
		typ = "github"
	}
	repo := q.Get("repo")
	if repo == "" {
		http.Error(w, "请先填写仓库标识", http.StatusBadRequest)
		return
	}
	host := q.Get("host")
	token := q.Get("token")
	if token == credentialMask {
		config.CfgMu.RLock()
		for _, s := range config.Cfg.Sync {
			if s.Repo == repo && (s.Type == typ || s.Type == "") {
				token = s.Token
				break
			}
		}
		config.CfgMu.RUnlock()
	}

	branches, err := fetchBranches(typ, host, repo, token)
	if err != nil {
		http.Error(w, "获取分支失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(branches)
}

// fetchBranches 按平台拉取仓库分支列表（独立实现，避免 web ↔ sync 循环依赖）。
// 仅 GitHub 使用 github 加速配置；GitLab/Gitee（含自建 host）一律直连，不附加加速。
func fetchBranches(typ, host, repo, token string) ([]string, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	var urls []string
	var headers map[string]string

	switch typ {
	case "gitlab":
		if host == "" {
			host = "https://gitlab.com"
		}
		urls = []string{strings.TrimSuffix(host, "/") + "/api/v4/projects/" + url.PathEscape(repo) + "/repository/branches?per_page=100"}
		if token != "" {
			headers = map[string]string{"PRIVATE-TOKEN": token}
		}
	case "gitee":
		if host == "" {
			host = "https://gitee.com"
		}
		u := strings.TrimSuffix(host, "/") + "/api/v5/repos/" + repo + "/branches?per_page=100"
		if token != "" {
			u += "&access_token=" + url.QueryEscape(token)
		}
		urls = []string{u}
	default: // github —— 仅此平台使用 github 加速配置，其余平台不附加
		apiPath := "https://api.github.com/repos/" + repo + "/branches?per_page=100"
		urls = []string{apiPath}
		config.CfgMu.RLock()
		gc := config.Cfg.Github
		config.CfgMu.RUnlock()
		if gc.Enabled {
			var accel []string
			if gc.URL != "" {
				accel = append(accel, updater.BuildURL(gc.URL, apiPath))
			}
			for _, b := range gc.BackupURLs {
				if b != "" {
					accel = append(accel, updater.BuildURL(b, apiPath))
				}
			}
			urls = append(accel, urls...)
		}
		if token != "" {
			headers = map[string]string{"Authorization": "Bearer " + token}
		}
	}

	var lastErr error
	for _, u := range urls {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "TVGate-Sync")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("请求分支失败: HTTP %d %s", resp.StatusCode, truncateBytes(body, 200))
			continue
		}
		var items []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &items); err != nil {
			lastErr = err
			continue
		}
		names := make([]string, 0, len(items))
		for _, it := range items {
			if it.Name != "" {
				names = append(names, it.Name)
			}
		}
		return names, nil
	}
	return nil, lastErr
}

// truncateBytes 截断响应体用于错误信息
func truncateBytes(b []byte, n int) string {
	s := string(b)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
