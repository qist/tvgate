package web

import (
	"encoding/json"
	"fmt"
	"github.com/qist/tvgate/config/load"
	"github.com/qist/tvgate/logger"
	"io"
	"sync"

	// "log"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/qist/tvgate/config"
	"gopkg.in/yaml.v3"
)

// WebConfig web管理界面配置
type WebConfig struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Enabled  bool   `yaml:"enabled"`
	Path     string `yaml:"path"` // Web管理界面的访问路径
}

// WebHandler web管理界面处理器
type WebHandler struct {
	configHandler *ConfigHandler
}

// NewWebHandler 创建web管理界面处理器
func NewWebHandler(configHandler *ConfigHandler) *WebHandler {
	return &WebHandler{
		configHandler: configHandler,
	}
}

// ConfigHandler 配置文件管理处理器
type ConfigHandler struct {
	webConfig    WebConfig
	currentTheme string
	themeMutex   sync.RWMutex
}

// init 初始化主题状态
func (h *ConfigHandler) init() {
	h.currentTheme = "dark"
}

// NewConfigHandler 创建配置管理处理器
func NewConfigHandler(webConfig WebConfig) *ConfigHandler {
	handler := &ConfigHandler{
		webConfig: webConfig,
	}
	handler.init()
	return handler
}

// cookieAuth 中间件，用于基于Cookie的认证
func (h *ConfigHandler) cookieAuth(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 如果未启用web管理，则返回404
		if !h.webConfig.Enabled {
			http.NotFound(w, r)
			return
		}

		// 检查用户是否已认证
		if !h.isAuthenticated(r) {
			// API/JSON 请求：返回 401 JSON（SPA fetch 会拿到 body，不能 302 到登录页 HTML）
			if strings.HasPrefix(r.Header.Get("Accept"), "application/json") ||
				strings.Contains(r.Header.Get("Content-Type"), "application/json") {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 401, "msg": "未认证"})
				return
			}
			// 页面请求：重定向到登录页面
			webPath := h.getWebPath()
			http.Redirect(w, r, webPath+"login", http.StatusFound)
			return
		}

		// CSRF 纵深防护：对会引起状态变更的非安全方法，校验来源是否同源。
		// SameSite=Strict 已拦截跨站 Cookie，此处额外校验 Origin/Referer 作为纵深防御。
		if !isSafeMethod(r.Method) && !h.isSameOrigin(r) {
			http.Error(w, "CSRF 校验失败：跨站请求被拒绝", http.StatusForbidden)
			return
		}

		// 弱口令保护：默认/弱密码下锁定高危操作（改密码接口除外），
		// 避免公开的默认口令直接拿到 RCE/文件管理能力。
		if !h.checkWeakPasswordGuard(w, r) {
			return
		}

		handler(w, r)
	}
}

// isSafeMethod 返回该方法是否不会引起状态变更（无需 CSRF 校验）
func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

// isSameOrigin 校验请求来源是否与当前主机同源。
// 仅当请求带有 Origin 或 Referer 头时才校验；两者均缺失(如 curl 等非浏览器工具)时视为同源放行，
// 避免误伤 API 客户端。若存在头且解析出 host 与请求 Host 不一致，则判定为跨站。
func (h *ConfigHandler) isSameOrigin(r *http.Request) bool {
	checkers := []string{r.Header.Get("Origin"), r.Header.Get("Referer")}
	for _, raw := range checkers {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue // 无法解析的来源头忽略，交由其余头或默认放行
		}
		// 一旦存在可解析的来源，就必须与请求 Host 匹配，否则拒绝
		return strings.EqualFold(u.Host, r.Host)
	}
	// 无 Origin 也无 Referer：非浏览器场景，放行
	return true
}

// RegisterRoutes 注册所有Web管理路由
func (h *ConfigHandler) RegisterRoutes(mux *http.ServeMux) {
	webPath := h.getWebPath()

	// 注册主题同步路由
	mux.HandleFunc(webPath+"sync-theme", h.handleSyncTheme)

	// 注册不需要认证的路由
	registerSPARoutes(mux, webPath)  // /web/ 返回前端 SPA（含 /web/assets/*）
	h.registerV1Routes(webPath, mux) // /web/api/v1/* 规范化 JSON API
	mux.HandleFunc(webPath+"login", h.handleLogin)
	mux.HandleFunc(webPath+"logout", h.handleLogout)
	mux.HandleFunc(webPath+"auth-status", h.handleAuthStatus)
	mux.HandleFunc(webPath+"api/v1/elevate", h.cookieAuth(h.handleElevate)) // 二次授权（查询/解锁）

	// 注册GitHub升级相关路由
	RegisterGithubRoutes(mux, webPath, h.cookieAuth)

	// 仓库同步模块（JSON API，页面已由 SPA /sync 覆盖）
	mux.HandleFunc(webPath+"api/sync/config", h.cookieAuth(h.handleSyncConfig))
	mux.HandleFunc(webPath+"api/sync/config/save", h.cookieAuth(h.handleSyncConfigSave))
	mux.HandleFunc(webPath+"api/sync/branches", h.cookieAuth(h.handleSyncBranches))
	mux.HandleFunc(webPath+"api/sync/run", h.cookieAuth(h.handleSyncRun))
	mux.HandleFunc(webPath+"api/sync/roots", h.cookieAuth(h.handleSyncAllowedRoots))
	mux.HandleFunc(webPath+"api/sync/roots/save", h.cookieAuth(h.handleSyncAllowedRootsSave))

	// 定时任务模块
	mux.HandleFunc(webPath+"api/tasks/config", h.cookieAuth(h.handleTasksConfig))
	mux.HandleFunc(webPath+"api/tasks/config/save", h.cookieAuth(h.handleTasksConfigSave))
	mux.HandleFunc(webPath+"api/tasks/status", h.cookieAuth(h.handleTasksStatus))
	mux.HandleFunc(webPath+"api/tasks/run", h.cookieAuth(h.handleTasksRun))

	// 播放器模块配置（JSON 读写）
	mux.HandleFunc(webPath+"config/player", h.cookieAuth(h.handlePlayerConfig))
	mux.HandleFunc(webPath+"config/save-player", h.cookieAuth(h.handlePlayerConfigSave))

	// 配置查看与保存路由
	mux.HandleFunc(webPath+"config", h.cookieAuth(h.requireElevated(h.handleConfig)))
	mux.HandleFunc(webPath+"config/save", h.cookieAuth(h.requireElevated(h.handleConfigSave)))
	mux.HandleFunc(webPath+"config/validate", h.cookieAuth(h.handleConfigValidate))

	// 其他节点配置路由
	mux.HandleFunc(webPath+"config/domainmap", h.cookieAuth(h.handleDomainMapConfig))
	mux.HandleFunc(webPath+"config/save-domainmap", h.cookieAuth(h.handleDomainMapConfigSave))
	mux.HandleFunc(webPath+"config/proxygroups", h.cookieAuth(h.handleProxyGroupsConfig))
	mux.HandleFunc(webPath+"config/save-proxygroups", h.cookieAuth(h.handleProxyGroupsConfigSave))
	mux.HandleFunc(webPath+"config/proxygroups/clear-cache", h.cookieAuth(h.handleProxyGroupsCacheClear))
	mux.HandleFunc(webPath+"config/publisher", h.cookieAuth(h.handlePublisherConfig))
	mux.HandleFunc(webPath+"config/save-publisher", h.cookieAuth(h.handlePublisherConfigSave))
	mux.HandleFunc(webPath+"api/publisher/stats", h.cookieAuth(h.handlePublisherStats))
	mux.HandleFunc(webPath+"api/publisher/ffmpeg", h.cookieAuth(h.handlePublisherFFmpegStatus))
	mux.HandleFunc(webPath+"config/global-auth", h.cookieAuth(h.handleGlobalAuthConfig))
	mux.HandleFunc(webPath+"config/save-global-auth", h.cookieAuth(h.handleGlobalAuthConfigSave))
	mux.HandleFunc(webPath+"config/jx", h.cookieAuth(h.handleJXConfig))
	mux.HandleFunc(webPath+"config/save-jx", h.cookieAuth(h.handleJXConfigSave))
	mux.HandleFunc(webPath+"config/test-endpoint", h.cookieAuth(h.TestAPIEndpoint))
	mux.HandleFunc(webPath+"config/server", h.cookieAuth(h.handleServerConfig))
	mux.HandleFunc(webPath+"config/save-server", h.cookieAuth(h.handleServerConfigSave))
	mux.HandleFunc(webPath+"config/multicast", h.cookieAuth(h.handleMulticastConfig))
	mux.HandleFunc(webPath+"config/save-multicast", h.cookieAuth(h.handleMulticastConfigSave))
	mux.HandleFunc(webPath+"config/ts", h.cookieAuth(h.handleTSConfig))
	mux.HandleFunc(webPath+"config/save-ts", h.cookieAuth(h.handleTSConfigSave))
	mux.HandleFunc(webPath+"config/web", h.cookieAuth(h.handleWebConfig))
	mux.HandleFunc(webPath+"config/save-web", h.cookieAuth(h.handleWebConfigSave))
	mux.HandleFunc(webPath+"config/reload", h.cookieAuth(h.handleReloadConfig))
	mux.HandleFunc(webPath+"config/save-reload", h.cookieAuth(h.handleReloadConfigSave))
	mux.HandleFunc(webPath+"config/php", h.cookieAuth(h.handlePHPConfig))
	mux.HandleFunc(webPath+"config/save-php", h.cookieAuth(h.handlePHPConfigSave))
	mux.HandleFunc(webPath+"config/http", h.cookieAuth(h.handleHTTPConfig))
	mux.HandleFunc(webPath+"config/save-http", h.cookieAuth(h.handleHTTPConfigSave))
	mux.HandleFunc(webPath+"config/log", h.cookieAuth(http.HandlerFunc(h.handleGetLogConfig)))
	mux.HandleFunc(webPath+"config/save-log", h.cookieAuth(http.HandlerFunc(h.handleSaveLogConfig)))
	mux.HandleFunc(webPath+"api/logs/stream", h.cookieAuth(http.HandlerFunc(h.handleLogStream)))

	// 配置备份管理路由
	backupHandler := &ConfigBackupHandler{}
	mux.HandleFunc(webPath+"config/backup/list", h.cookieAuth(backupHandler.handleListBackups))
	mux.HandleFunc(webPath+"config/backup/delete", h.cookieAuth(h.requireElevated(backupHandler.handleDeleteBackup)))
	mux.HandleFunc(webPath+"config/backup/batch-delete", h.cookieAuth(h.requireElevated(backupHandler.handleBatchDeleteBackups)))
	mux.HandleFunc(webPath+"config/backup/restore", h.cookieAuth(h.requireElevated(backupHandler.handleRestoreBackup)))
	mux.HandleFunc(webPath+"config/backup/download", h.cookieAuth(h.requireElevated(backupHandler.handleDownloadBackup)))
	mux.HandleFunc(webPath+"config/backup/create", h.cookieAuth(backupHandler.handleCreateManualBackup))
	mux.HandleFunc(webPath+"config/backup/cleanup", h.cookieAuth(backupHandler.handleCleanupBackups))

	// GitHub 配置相关路由
	mux.HandleFunc(webPath+"api/github/config", h.cookieAuth(h.handleGithubConfig))
	mux.HandleFunc(webPath+"api/github/config/save", h.cookieAuth(h.handleGithubConfigSave))

	// DNS 配置相关路由
	mux.HandleFunc(webPath+"api/dns/config", h.cookieAuth(h.handleDnsConfig))
	mux.HandleFunc(webPath+"api/dns/config/save", h.cookieAuth(h.handleDnsConfigSave))

	// 全局认证配置相关路由
	// mux.HandleFunc(webPath+"globalauth", h.handleGlobalAuthEditor)
	// mux.HandleFunc(webPath+"api/globalauth/config", h.handleGlobalAuthConfig)
	// mux.HandleFunc(webPath+"api/globalauth/config/save", h.handleGlobalAuthConfigSave)

	// 代码文件管理（针对 docroot /www 等 PHP 脚本目录）
	mux.HandleFunc(webPath+"api/code/roots", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeRoots)))
	mux.HandleFunc(webPath+"api/code/list", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeList)))
	mux.HandleFunc(webPath+"api/code/read", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeRead)))
	mux.HandleFunc(webPath+"api/code/save", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeSave)))
	mux.HandleFunc(webPath+"api/code/new", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeNew)))
	mux.HandleFunc(webPath+"api/code/rename", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeRename)))
	mux.HandleFunc(webPath+"api/code/delete", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeDelete)))
	mux.HandleFunc(webPath+"api/code/upload", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeUpload)))
	mux.HandleFunc(webPath+"api/code/download", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeDownload)))
	mux.HandleFunc(webPath+"api/code/check", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeCheck)))
	mux.HandleFunc(webPath+"api/code/unzip", h.cookieAuth(h.requireSafeDocRoot(h.handleCodeUnzip)))

	// 备份文件中心（下载/恢复敏感：需二次授权）
	// roots 含 docroot、php.allowed_roots 与已配置的同步目标目录，
	// 同步在 docroot 之外生成的 .bak. 也能在这里管理。
	mux.HandleFunc(webPath+"api/backup/roots", h.cookieAuth(h.requireSafeDocRoot(h.handleBackupRoots)))
	mux.HandleFunc(webPath+"api/backup/list", h.cookieAuth(h.requireSafeDocRoot(h.handleBackupList)))
	mux.HandleFunc(webPath+"api/backup/restore", h.cookieAuth(h.requireElevated(h.requireSafeDocRoot(h.handleBackupRestore))))
	mux.HandleFunc(webPath+"api/backup/delete", h.cookieAuth(h.requireElevated(h.requireSafeDocRoot(h.handleBackupDelete))))
	mux.HandleFunc(webPath+"api/backup/batch-delete", h.cookieAuth(h.requireElevated(h.requireSafeDocRoot(h.handleBackupBatchDelete))))
	mux.HandleFunc(webPath+"api/backup/download", h.cookieAuth(h.requireElevated(h.requireSafeDocRoot(h.handleBackupDownload))))
	mux.HandleFunc(webPath+"api/backup/cleanup", h.cookieAuth(h.requireSafeDocRoot(h.handleBackupCleanup)))

}

// handleHome 处理功能面板页面
func (h *ConfigHandler) handleSyncTheme(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.themeMutex.RLock()
		defer h.themeMutex.RUnlock()
		json.NewEncoder(w).Encode(map[string]string{
			"theme": h.currentTheme,
		})
	case http.MethodPost:
		var req struct {
			Theme string `json:"theme"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Theme != "dark" && req.Theme != "light" {
			http.Error(w, "Invalid theme value", http.StatusBadRequest)
			return
		}
		h.themeMutex.Lock()
		h.currentTheme = req.Theme
		h.themeMutex.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status": "success",
			"theme":  h.currentTheme,
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleLogin 处理登录（登录页已迁移到 SPA #/login，此处 GET 仅重定向、POST 负责鉴权）
func (h *ConfigHandler) handleLogin(w http.ResponseWriter, r *http.Request) {
	webPath := h.getWebPath()

	// GET请求：已认证回首页，未认证进 SPA 登录页
	if r.Method == http.MethodGet {
		if h.isAuthenticated(r) {
			http.Redirect(w, r, strings.TrimSuffix(webPath, "/"), http.StatusFound)
			return
		}
		// 直接访问 /web/login 也进 SPA 的 #/login（登录页已不单独渲染）
		http.Redirect(w, r, webPath+"#/login", http.StatusFound)
		return
	}

	// POST请求处理登录
	if r.Method == http.MethodPost {
		// 暴力破解防护：同一 IP 失败过多时直接 429（在解析/校验密码前拦截）
		if !h.acquireAuthAttempt(w, r, "login") {
			return
		}

		// 解析请求体
		var credentials struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}

		if err := json.NewDecoder(r.Body).Decode(&credentials); err != nil {
			// log.Printf("解析登录请求体失败: %v", err)
			http.Error(w, "无效的请求数据", http.StatusBadRequest)
			return
		}

		// log.Printf("收到登录凭据，用户名: %s", credentials.Username)

		// 验证用户名和密码。空口令加固：web 未启用、未配置密码、或提交空密码，
		// 一律拒绝——避免"空口令 + 管理界面"被用于未授权写入/执行（RCE 链）。
		passwordConfigured := h.webConfig.Password != ""

		// log.Printf("用户名匹配: %t, 密码匹配: %t", usernameMatch, passwordMatch)

		if passwordConfigured && h.webConfig.Enabled &&
			credentials.Password != "" &&
			subtle.ConstantTimeCompare([]byte(credentials.Username), []byte(h.webConfig.Username)) == 1 &&
			subtle.ConstantTimeCompare([]byte(credentials.Password), []byte(h.webConfig.Password)) == 1 {
			// 认证成功，清除该 IP 的失败计数
			h.resetAuthFailures(r, "login")
			// 认证成功，设置会话cookie
			// log.Printf("认证成功，设置认证Cookie")
			http.SetCookie(w, &http.Cookie{
				Name:     "tvgate_auth",
				Value:    h.generateAuthCookieValue(credentials.Username),
				Path:     webPath,
				HttpOnly: true,
				Secure:   r.TLS != nil, // 仅 HTTPS 下标记 Secure，避免明文 HTTP 下丢失会话
				SameSite: http.SameSiteStrictMode,
				MaxAge:   2592000, // 30天
			})

			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status": "success"}`))
			return
		}

		// 认证失败
		h.recordAuthFailure(r, "login", credentials.Username)
		http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
		return
	}

	// log.Printf("不支持的请求方法: %s", r.Method)
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// handleLogout 处理退出登录
func (h *ConfigHandler) handleLogout(w http.ResponseWriter, r *http.Request) {
	// log.Printf("处理退出请求: Path=%s, Method=%s", r.URL.Path, r.Method)

	if r.Method != http.MethodGet {
		// log.Printf("不支持的请求方法: %s", r.Method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 清除认证cookie
	webPath := h.getWebPath()
	// log.Printf("清除认证Cookie，路径: %s", webPath)

	http.SetCookie(w, &http.Cookie{
		Name:     "tvgate_auth",
		Value:    "",
		Path:     webPath,
		HttpOnly: true,
		Secure:   r.TLS != nil,
		MaxAge:   -1,
	})

	// 重定向到登录页面
	redirectURL := webPath + "login"
	// log.Printf("重定向到登录页面: %s", redirectURL)
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// handleAuthStatus 处理认证状态检查
func (h *ConfigHandler) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	// log.Printf("处理认证状态检查请求: Path=%s, Method=%s", r.URL.Path, r.Method)

	if r.Method != http.MethodGet {
		// log.Printf("不支持的请求方法: %s", r.Method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 检查用户是否已认证
	isAuthenticated := h.isAuthenticated(r)
	username := ""
	if isAuthenticated {
		if cookie, err := r.Cookie("tvgate_auth"); err == nil {
			username = h.getUsernameFromCookie(cookie.Value)
		}
	}

	// log.Printf("认证状态: %t, 用户名: %s", isAuthenticated, username)

	// 返回认证状态；弱口令标记只对已登录会话返回（不向匿名请求暴露后台口令强度）
	resp := map[string]interface{}{
		"authenticated": isAuthenticated,
		"username":      username,
	}
	if isAuthenticated {
		if weak, hint := weakPasswordState(); weak {
			resp["weak_password"] = true
			resp["weak_password_hint"] = hint
		}
		// 仍在使用启动时自动生成的初始口令：前端提示尽快改密
		if config.InitialPasswordFileExists() {
			resp["initial_password"] = true
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// isAuthenticated 检查用户是否已认证
func (h *ConfigHandler) isAuthenticated(r *http.Request) bool {
	// 如果Web管理未启用，认为用户已认证（向后兼容）
	if !h.webConfig.Enabled {
		// log.Printf("Web管理未启用，认为用户已认证")
		return true
	}

	// 检查cookie
	cookie, err := r.Cookie("tvgate_auth")
	if err != nil {
		// log.Printf("未找到认证Cookie: %v", err)
		return false
	}

	// log.Printf("找到认证Cookie，验证中...")
	result := h.validateAuthCookie(cookie.Value)
	// log.Printf("Cookie验证结果: %t", result)
	return result
}

// getWebPath 获取Web路径
func (h *ConfigHandler) getWebPath() string {
	webPath := h.webConfig.Path
	// log.Printf("配置中的Web路径: '%s'", webPath)

	if webPath == "" {
		webPath = "/web/"
	}

	// 确保路径以/开头和结尾
	if !strings.HasPrefix(webPath, "/") {
		webPath = "/" + webPath
	}
	if !strings.HasSuffix(webPath, "/") {
		webPath = webPath + "/"
	}

	// log.Printf("处理后的Web路径: '%s'", webPath)
	return webPath
}

// generateAuthCookieValue 生成认证cookie值
func (h *ConfigHandler) generateAuthCookieValue(username string) string {
	// 简单的认证机制：用户名+时间戳的哈希
	data := username + "|" + strconv.FormatInt(time.Now().Unix(), 10)
	// log.Printf("生成Cookie数据: %s", data)
	// log.Printf("使用密码: %s", h.webConfig.Password)
	hash := sha256.Sum256([]byte(data + h.webConfig.Password))
	// log.Printf("生成的哈希: %x", hash)
	return fmt.Sprintf("%s|%x", data, hash)
}

// validateAuthCookie 验证认证cookie值
func (h *ConfigHandler) validateAuthCookie(cookieValue string) bool {
	// 空口令 fail-closed：口令为空时 sha256(数据+"") 对攻击者完全可算，Cookie 可任意伪造。
	// 登录(config_handler.go)、保存(config_handler_web.go)、二次授权(elevate.go)三个入口
	// 已各自拦截空口令，此处兜底堵住「直接编辑 config.yaml 清空 password」这一文件层路径。
	if h.webConfig.Password == "" {
		return false
	}

	// log.Printf("验证Cookie值: %s", cookieValue)
	parts := strings.Split(cookieValue, "|")
	if len(parts) != 3 {
		// log.Printf("Cookie格式无效，部分数量不正确: %d", len(parts))
		return false
	}

	username := parts[0]
	timestamp := parts[1]
	hash := parts[2]

	// log.Printf("解析Cookie部分 - 用户名: %s, 时间戳: %s, 哈希: %s", username, timestamp, hash)

	// 验证时间戳（与 Cookie MaxAge 一致，30天 = 2592000秒）
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		// log.Printf("解析时间戳失败: %v", err)
		return false
	}

	timeDiff := time.Now().Unix() - ts
	// log.Printf("时间差: %d秒", timeDiff)

	if timeDiff > 2592000 {
		// log.Printf("Cookie已过期，时间差: %d秒", timeDiff)
		return false
	}

	if timeDiff < 0 {
		// log.Printf("Cookie时间在未来，时间差: %d秒", timeDiff)
		return false
	}

	// 验证哈希
	data := username + "|" + timestamp
	// log.Printf("用于验证的数据: %s", data)
	// log.Printf("配置中的密码: %s", h.webConfig.Password)
	expectedHash := sha256.Sum256([]byte(data + h.webConfig.Password))
	// log.Printf("期望的哈希: %x", expectedHash)
	// log.Printf("实际的哈希: %s", hash)

	// 将十六进制字符串转换为字节切片进行比较
	expectedHashBytes, err := hex.DecodeString(hash)
	if err != nil {
		// log.Printf("解析实际哈希失败: %v", err)
		return false
	}

	hashMatch := subtle.ConstantTimeCompare(expectedHashBytes, expectedHash[:]) == 1
	// log.Printf("哈希验证结果: %t", hashMatch)
	return hashMatch
}

// getUsernameFromCookie 从cookie值中提取用户名
func (h *ConfigHandler) getUsernameFromCookie(cookieValue string) string {
	parts := strings.Split(cookieValue, "|")
	if len(parts) >= 1 {
		return parts[0]
	}
	return ""
}

// handleGroupEditor 处理组编辑器页面请求
func (h *ConfigHandler) handleConfig(w http.ResponseWriter, r *http.Request) {
	// 获取配置的Web路径，默认为/web/
	webPath := h.webConfig.Path
	if webPath == "" {
		webPath = "/web/"
	}

	// 确保路径以/开头和结尾
	if !strings.HasPrefix(webPath, "/") {
		webPath = "/" + webPath
	}
	if !strings.HasSuffix(webPath, "/") {
		webPath = webPath + "/"
	}

	// 如果请求的是配置路径
	if r.URL.Path == webPath+"config" {
		// 读取配置文件内容
		configPath := *config.ConfigFilePath
		contentBytes, err := os.ReadFile(configPath)
		if err != nil {
			http.Error(w, "Failed to read config file: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 设置响应头为YAML格式
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write(contentBytes)
		return
	}

	http.NotFound(w, r)
}

// handleConfigSave 处理配置保存请求
func (h *ConfigHandler) handleConfigSave(w http.ResponseWriter, r *http.Request) {
	// 获取配置的Web路径，默认为/web/
	webPath := h.webConfig.Path
	if webPath == "" {
		webPath = "/web/"
	}

	// 确保路径以/开头和结尾
	if !strings.HasPrefix(webPath, "/") {
		webPath = "/" + webPath
	}
	if !strings.HasSuffix(webPath, "/") {
		webPath = webPath + "/"
	}

	// 如果请求的是配置保存路径
	if r.URL.Path == webPath+"config/save" {
		// 只允许POST方法
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// 读取请求体中的配置内容，确保使用UTF-8编码
		content, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Failed to read request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer r.Body.Close()

		// 验证YAML格式，使用yaml.Node保留注释
		var temp yaml.Node
		if err := yaml.Unmarshal(content, &temp); err != nil {
			http.Error(w, "YAML格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 获取配置文件路径
		configPath := *config.ConfigFilePath

		// 备份当前配置文件（内容无变化或已有同态快照时返回空路径，不重复备份）
		backupPath, err := backupConfigFile(configPath, content)
		if err != nil {
			http.Error(w, "Failed to create backup: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 尝试将新配置写入文件，确保使用正确的权限
		if err := os.WriteFile(configPath, content, 0644); err != nil {
			// 如果写入失败，尝试恢复备份
			if backupPath != "" {
				os.Rename(backupPath, configPath)
			}
			http.Error(w, "Failed to save config: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 立即重载内存配置：各 GET API 读 config.Cfg，磁盘变更要等 fsnotify
		// 防抖（reload: 5 秒）后才重新加载——保存后不等防抖，前端立即读到新值
		if err := load.LoadConfig(configPath); err != nil {
			logger.LogPrintf("保存后重载配置失败: %v", err)
		}

		// 备份文件保留，不删除
		// os.Remove(backupPath) // 注释掉这行，保留备份文件

		// 返回成功响应
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status": "success", "message": "Configuration saved successfully"}`))
		return
	}

	http.NotFound(w, r)
}

// handleConfigValidate 处理配置验证请求
func (h *ConfigHandler) handleConfigValidate(w http.ResponseWriter, r *http.Request) {
	// 获取配置的Web路径，默认为/web/
	webPath := h.webConfig.Path
	if webPath == "" {
		webPath = "/web/"
	}

	// 确保路径以/开头和结尾
	if !strings.HasPrefix(webPath, "/") {
		webPath = "/" + webPath
	}
	if !strings.HasSuffix(webPath, "/") {
		webPath = webPath + "/"
	}

	// 如果请求的是配置验证路径
	if r.URL.Path == webPath+"config/validate" {
		// 只允许POST方法
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// 读取请求体中的配置内容
		content, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Failed to read request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer r.Body.Close()

		// 验证YAML格式，使用yaml.Node保留注释
		var temp yaml.Node
		if err := yaml.Unmarshal(content, &temp); err != nil {
			http.Error(w, "YAML格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 尝试解析为配置结构体以进行更深入的验证
		var newCfg config.Config
		if err := yaml.Unmarshal(content, &newCfg); err != nil {
			http.Error(w, "配置结构验证失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 返回成功响应
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status": "success", "message": "Configuration validation passed"}`))
		return
	}

	http.NotFound(w, r)
}

// handleNodeConfig 处理节点配置获取请求

// copyFile 复制文件的辅助函数
func copyFile(src, dst string) error {
	source, err := os.Open(src)
	if err != nil {
		return err
	}
	defer source.Close()

	destination, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer destination.Close()

	_, err = io.Copy(destination, source)
	return err
}
