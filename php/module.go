package php

import (
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qist/tvgate/auth"
	"github.com/qist/tvgate/config"
	"github.com/qist/tvgate/logger"
	"github.com/qist/tvgate/monitor"
	"github.com/qist/tvgate/phpgo"
	utilshttp "github.com/qist/tvgate/utils/http"
)

func init() {
	// 注册 Go mime 表中缺失的多媒体/文本扩展名，
	// 使 http.ServeFile 返回正确的 Content-Type。
	// 这样 jar/txt/js/json/xml/md/py/html/htm/jpg/jpeg/png/m3u 等静态文件
	// 浏览器会根据类型在线打开或下载。
	for ext, ct := range map[string]string{
		".m3u":   "audio/mpegurl",
		".m3u8":  "application/vnd.apple.mpegurl",
		".ts":    "video/mp2t",
		".key":   "application/octet-stream",
		".crt":   "application/x-x509-ca-cert",
		".pem":   "application/x-pem-file",
		".jar":   "application/java-archive",
		".py":    "text/x-python; charset=utf-8",
		".md":    "text/markdown; charset=utf-8",
		".log":   "text/plain; charset=utf-8",
		".csv":   "text/csv; charset=utf-8",
		".svg":   "image/svg+xml",
		".webp":  "image/webp",
		".ico":   "image/x-icon",
		".woff":  "font/woff",
		".woff2": "font/woff2",
		".ttf":   "font/ttf",
		".wasm":  "application/wasm",
	} {
		_ = mime.AddExtensionType(ext, ct)
	}
}

var (
	cfg     *config.PHPConfig
	client  *http.Client
	docRoot string
	// resolvedDocRoot 是 docRoot 解析符号链接后的真实绝对路径，用于防 symlink 逃逸。
	// Android 下 docRoot 本身可能含 symlink（如 /data/user/0 -> /data/data）。
	resolvedDocRoot string
	// docRootErr 记录 docroot 安全校验失败的原因（如被设为 / 或系统目录）。
	// 非空时拒绝所有 PHP 请求与内部调用，避免 docroot 指向根目录后
	// 任意脚本/静态文件被读取、或被 PHP 脚本的绝对路径文件操作破坏系统。
	docRootErr error
	// allowedRoots / resolvedAllowedRoots 额外允许的目录（多目录）：
	// docroot 内指向这些目录的软链接可被正常服务，否则仍按 symlink 逃逸拒绝。
	allowedRoots         []string
	resolvedAllowedRoots []string
)

// Init 初始化纯 Go PHP 模块。
// 构建统一单二进制：从磁盘读取 cfg.PHP.DocRoot（可配置，默认 www，相对配置文件所在目录）脚本，
// 由 phpgo 解释器执行。复用 TVGate 的 HTTP client（含 DNS/代理能力）。
func Init(c *config.Config) error {
	cfg = &c.PHP
	// 仅在 client 未初始化时创建（首次调用）；热加载时复用已有 client。
	// PHP 模块使用独立 HTTP client（NewPHPHTTPClient）：复用项目自定义 DNS 拨号 transport，
	// 与代理专用 client（带 m3u8 重定向统计 CheckRedirect）分离。
	// 注意 CheckRedirect 返回 ErrUseLastResponse（不自动跟随），
	// 因为 phpgo 需按脚本 CURLOPT_FOLLOWLOCATION 逐请求控制重定向：
	// 若此处默认跟随，gitv.php 等依赖 FOLLOWLOCATION=false + CURLINFO_REDIRECT_URL
	// 获取重定向地址的脚本会拿不到地址而失效。
	if client == nil {
		client = utilshttp.NewPHPHTTPClient(c)
	}
	docRoot = cfg.DocRoot
	if docRoot == "" {
		// 兜底与配置默认一致：相对路径（相对配置文件所在目录）
		docRoot = "www"
	}
	// 安全校验：禁止把根目录/系统目录作为 docroot（否则 /php/ 可读取任意文件，
	// 代码管理页也可删除任意文件）。校验失败时不挂载请求，仅记录错误。
	docRootErr = config.ValidateDocRoot(docRoot)
	if docRootErr != nil {
		logger.LogPrintf("❌ [php] docroot 不安全，PHP 模块已禁用: %v", docRootErr)
		resolvedDocRoot = ""
		return nil
	}
	// 预解析 docRoot 的真实路径，避免每次请求重复 EvalSymlinks
	resolvedDocRoot = docRoot
	if rr, err := filepath.EvalSymlinks(docRoot); err == nil {
		resolvedDocRoot = rr
	}

	// 额外允许目录（多目录）：逐项做与 docroot 相同的安全校验，
	// 不安全的项只跳过并记录，不影响主 docroot。
	allowedRoots = nil
	resolvedAllowedRoots = nil
	for _, raw := range cfg.AllowedRoots {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if err := config.ValidateDocRoot(raw); err != nil {
			logger.LogPrintf("⚠️ [php] 忽略不安全的 allowed_roots 项 %q: %v", raw, err)
			continue
		}
		allowedRoots = append(allowedRoots, raw)
		real := raw
		if rr, err := filepath.EvalSymlinks(raw); err == nil {
			real = rr
		}
		resolvedAllowedRoots = append(resolvedAllowedRoots, real)
	}
	if len(allowedRoots) > 0 {
		logger.LogPrintf("📂 [php] 额外允许目录: %v", allowedRoots)
	}
	return nil
}

// isBlockedPHPPath 判断 URL 路径是否属于禁止通过 /php/ 访问的目录/文件：
// 备份文件（*.bak.<时间戳>，仍含 PHP 代码会被执行）与隐藏文件（.git/.env 等）。
// .well-known 例外，保留 ACME 等标准用途。
func isBlockedPHPPath(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" {
			continue
		}
		if strings.Contains(seg, ".bak.") {
			return true
		}
		if strings.HasPrefix(seg, ".") && seg != ".well-known" {
			return true
		}
	}
	return false
}

// withinServedRoot 判断真实路径是否落在 docroot 或任一 allowed_roots 内。
func withinServedRoot(real string) bool {
	if pathWithin(real, resolvedDocRoot) {
		return true
	}
	for _, r := range resolvedAllowedRoots {
		if pathWithin(real, r) {
			return true
		}
	}
	return false
}

// pathWithin 判断 p 是否为 root 本身或其子路径（边界安全，避免同前缀兄弟目录误判）。
func pathWithin(p, root string) bool {
	if root == "" || p == "" {
		return false
	}
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// Shutdown 释放资源（目前无状态，预留接口）
func Shutdown() {}

// ResolvedDocRoot 返回 docRoot 解析符号链接后的真实绝对路径。
// 供 sync 等模块以 docroot 为锚点解析本地目标路径。
func ResolvedDocRoot() string {
	return resolvedDocRoot
}

// requestScheme 返回客户端实际使用的协议。
// Nginx 反代到本机时 r.TLS 为 nil，必须以代理写入的 X-Forwarded-Proto 为准。
func requestScheme(r *http.Request) string {
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		return proto
	}
	if strings.Contains(r.Header.Get("CF-Visitor"), "https") {
		return "https"
	}
	if strings.Contains(r.Header.Get("Forwarded"), "proto=https") {
		return "https"
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// Handler 返回纯 Go PHP 的 HTTP 处理器。
// 映射：GET/POST 参数 -> $_GET/$_POST/$_COOKIE/$_SERVER，php://input 注入请求体，
// 执行磁盘脚本并将 echo/header/exit 映射为 HTTP 响应。
func Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// docroot 未通过安全校验（如被配置为 / 或系统目录）时一律拒绝，
		// 避免任意文件被当成静态资源读取、或执行越权脚本。
		if docRootErr != nil {
			w.WriteHeader(http.StatusForbidden)
			logger.LogPHPRequest(r, r.URL.Path, http.StatusForbidden, 0)
			return
		}
		clientIP := r.RemoteAddr
		if h, _, err := net.SplitHostPort(clientIP); err == nil {
			clientIP = h
		}
		connID := clientIP + "_" + r.URL.Path

		// 全局 token 验证（与 HTTP/UDP/RTSP handler 一致）
		if gt := auth.GetGlobalTokenManager(); gt != nil {
			tokenParam := "my_token"
			if gt.TokenParamName != "" {
				tokenParam = gt.TokenParamName
			}
			token := r.URL.Query().Get(tokenParam)
			if !gt.ValidateToken(token, r.URL.Path, connID) {
				w.WriteHeader(http.StatusForbidden)
				logger.LogPHPRequest(r, r.URL.Path, http.StatusForbidden, 0)
				return
			}
			gt.KeepAlive(token, connID, clientIP, r.URL.Path)
			// 删除 token 参数，避免传到 PHP 脚本的 $_GET / $_POST / QUERY_STRING
			query := r.URL.Query()
			query.Del(tokenParam)
			r.URL.RawQuery = query.Encode()
		}

		// 注册活跃客户端（与其他 handler 一致），使全局 token 会话过期判断能拿到
		// conn.LastActive（auth.go 通过 ActiveClients.GetConnectionByID 取最后活跃时间），
		// 且监控页能统计到 PHP 连接。HTTP 类连接由 Cleaner 按 10s 延迟清理。
		monitor.ActiveClients.Register(connID, &monitor.ClientConnection{
			IP:             clientIP,
			URL:            r.URL.Path,
			UserAgent:      r.UserAgent(),
			ConnectionType: "HTTP",
			ConnectedAt:    time.Now(),
			LastActive:     time.Now(),
		})
		defer monitor.ActiveClients.Unregister(connID, "HTTP")

		// 解析脚本路径（防目录穿越）。先剥掉路由前缀（如 /php/）
		p := r.URL.Path
		if cfg.Path != "" {
			p = strings.TrimPrefix(p, cfg.Path)
		}
		rel := strings.Trim(p, "/")
		// 禁止通过 /php/ 访问备份文件与隐藏文件：
		// 代码管理器保存时生成 xxx.php.bak.<ts>（仍含 PHP 代码，被请求会执行）；
		// .git/.env/.htaccess 等也不应暴露。.well-known 保留（ACME 验证等）。
		if isBlockedPHPPath(rel) {
			w.WriteHeader(http.StatusNotFound)
			logger.LogPHPRequest(r, rel, http.StatusNotFound, 0)
			return
		}
		// rel 为空时访问 docroot 根目录（后面由目录逻辑处理 index 查找）
		scriptPath := filepath.Join(docRoot, rel)
		// pathInfo：PHP PATH_INFO 路由（/ysptp.php/cctv1.m3u8）剥离出的子路径
		pathInfo := ""
		// 防目录穿越：必须是 docRoot 本身或其子路径（边界判断，避免同前缀兄弟目录误放行）
		if scriptPath != docRoot && !strings.HasPrefix(scriptPath, docRoot+string(filepath.Separator)) {
			w.WriteHeader(http.StatusForbidden)
			logger.LogPHPRequest(r, rel, http.StatusForbidden, 0)
			return
		}

		fi, err := os.Stat(scriptPath)
		if err != nil {
			// 整体不存在：可能是 PHP PATH_INFO 路由（/ysptp.php/cctv1.m3u8）。
			// 从最深一级开始往前找"已存在的文件前缀"作为脚本文件，剩余部分作为
			// PATH_INFO 传给脚本（如 → /www/ysptp.php 执行 + PATH_INFO=/cctv1.m3u8）。
			// 注意此类路径 Stat 会返回 ENOTDIR（ysptp.php 是文件而非目录），
			// 不能直接当"不存在"或"禁止"处理。
			if parts := strings.Split(rel, "/"); len(parts) > 1 {
				for i := len(parts) - 1; i >= 1; i-- {
					cand := filepath.Join(docRoot, filepath.Join(parts[:i]...))
					cfi, cerr := os.Stat(cand)
					if cerr != nil || cfi.IsDir() {
						continue
					}
					scriptPath = cand
					pathInfo = "/" + strings.Join(parts[i:], "/")
					fi = cfi
					break
				}
			}
			if fi == nil {
				w.WriteHeader(http.StatusNotFound)
				logger.LogPHPRequest(r, rel, http.StatusNotFound, 0)
				return
			}
		}
		// 防符号链接逃逸：真实路径必须落在 docroot 或 allowed_roots 内
		// （www 内若存在指向外部的 symlink，可被读取/执行，必须拒绝）
		if real, rerr := filepath.EvalSymlinks(scriptPath); rerr == nil {
			if !withinServedRoot(real) {
				w.WriteHeader(http.StatusForbidden)
				logger.LogPHPRequest(r, rel, http.StatusForbidden, 0)
				return
			}
		} else if !os.IsNotExist(rerr) {
			w.WriteHeader(http.StatusForbidden)
			logger.LogPHPRequest(r, rel, http.StatusForbidden, 0)
			return
		}
		if fi.IsDir() {
			// 尝试 index 文件
			for _, idx := range cfg.Index {
				cand := filepath.Join(scriptPath, idx)
				if fileExists(cand) {
					scriptPath = cand
					rel = filepath.Join(rel, idx)
					fi, _ = os.Stat(scriptPath)
					goto found
				}
			}
			// 无 index 文件 → 禁止目录列表
			w.WriteHeader(http.StatusForbidden)
			logger.LogPHPRequest(r, rel, http.StatusForbidden, 0)
			return
		}
	found:
		src, err := readFile(scriptPath)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			logger.LogPHPRequest(r, rel, http.StatusNotFound, 0)
			return
		}

		// 静态文件（非 PHP 脚本）直接以文件流返回，不经 phpgo 解释，
		// 否则标签外内容会被 phpgo 丢弃导致空白页。
		// http.ServeFile 会根据扩展名自动设置 Content-Type，
		// 支持 jar/txt/js/json/xml/md/py/html/htm/jpg/jpeg/png/m3u 等。
		if !isPHPScript(scriptPath, src) {
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			http.ServeFile(rec, r, scriptPath)
			logger.LogPHPRequest(r, rel, rec.status, rec.bytesSent)
			return
		}

		env := phpgo.NewDefaultEnv(client)
		// 注入超全局
		r.ParseForm()
		for k, vs := range r.Form {
			env.SetGet(k, vs[0])
			env.SetPost(k, vs[0])
		}
		// 宽松解析 Cookie（PHP 语义）：Go 的 r.Cookies() 会丢弃含 " 等字符的 JSON
		// cookie 值（如 pys.php 的 playurl_cache={"..."}），导致 $_COOKIE 读不到、基于
		// Cookie 的缓存永不命中。改为按 ';'/'=' 手工切分 + URL 解码。
		for _, pair := range strings.Split(r.Header.Get("Cookie"), ";") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			eq := strings.Index(pair, "=")
			if eq < 0 {
				continue
			}
			name := strings.TrimSpace(pair[:eq])
			val := strings.TrimSpace(pair[eq+1:])
			if unescaped, err := url.QueryUnescape(val); err == nil {
				val = unescaped
			}
			env.SetCookie(name, val)
		}
		// 对外路径与原生 PHP 一致：剥掉 Go 内部路由前缀（如 /php/）。
		// SCRIPT_FILENAME 仍用内部解析结果，只转换暴露给脚本的 URL 变量。
		publicPath := p
		if !strings.HasPrefix(publicPath, "/") {
			publicPath = "/" + publicPath
		}
		publicEscapedPath := r.URL.EscapedPath()
		if cfg.Path != "" {
			publicEscapedPath = strings.TrimPrefix(publicEscapedPath, cfg.Path)
		}
		if !strings.HasPrefix(publicEscapedPath, "/") {
			publicEscapedPath = "/" + publicEscapedPath
		}
		requestURI := publicEscapedPath
		if r.URL.RawQuery != "" {
			requestURI += "?" + r.URL.RawQuery
		}
		env.SetRequestURI(requestURI)
		env.SetServer("REQUEST_METHOD", r.Method)
		// REMOTE_ADDR 仅取 IP（去掉端口），与原生 PHP 一致；
		// 否则 RemoteAddr 含随机源端口，md5(ip+ua) 类 userid 每次请求都会变，导致缓存条目不断新增
		remoteIP := r.RemoteAddr
		if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			remoteIP = h
		}
		env.SetServer("REMOTE_ADDR", remoteIP)
		if pathInfo != "" {
			// PATH_INFO 路由：SCRIPT_NAME 是 URL 中脚本部分（去掉子路径），
			// PHP_SELF 保持完整 URL 路径，PATH_INFO 单独暴露。
			// 例如 /ysptp.php/cctv1.m3u8 → SCRIPT_NAME=/ysptp.php, PATH_INFO=/cctv1.m3u8
			scriptName := strings.TrimSuffix(publicPath, pathInfo)
			env.SetServer("SCRIPT_NAME", scriptName)
			env.SetServer("SCRIPT_FILENAME", scriptPath)
			env.SetServer("PATH_INFO", pathInfo)
			env.SetServer("PHP_SELF", publicPath)
		} else {
			env.SetServer("SCRIPT_NAME", publicPath)
			env.SetServer("SCRIPT_FILENAME", scriptPath)
			env.SetServer("PHP_SELF", publicPath)
		}
		env.SetServer("QUERY_STRING", r.URL.RawQuery)
		env.SetServer("REQUEST_URI", requestURI)
		// HTTP headers → $_SERVER（PHP 风格：HTTP_ 前缀 + 大写 + 下划线）
		for k, vs := range r.Header {
			// 跳过 Content-Type/Content-Length（PHP 单独处理）
			lk := strings.ToLower(k)
			if lk == "content-type" || lk == "content-length" {
				continue
			}
			// HTTP_HOST, HTTP_USER_AGENT, HTTP_X_FORWARDED_PROTO 等
			phpKey := "HTTP_" + strings.ToUpper(strings.ReplaceAll(k, "-", "_"))
			env.SetServer(phpKey, vs[0])
		}
		// SERVER_NAME 和 SERVER_PORT
		host := r.Host
		serverName := host
		serverPort := "80"
		if h, p, err := net.SplitHostPort(host); err == nil {
			serverName = h
			serverPort = p
		}
		scheme := requestScheme(r)
		if scheme == "https" && serverPort == "80" {
			serverPort = "443"
		}
		env.SetServer("HTTP_HOST", host)
		env.SetServer("SERVER_NAME", serverName)
		env.SetServer("SERVER_PORT", serverPort)
		env.SetServer("SERVER_PROTOCOL", r.Proto)
		if scheme == "https" {
			env.SetServer("HTTPS", "on")
		}
		body := ""
		if r.Body != nil {
			buf := make([]byte, 0, 4096)
			tmp := make([]byte, 1024)
			for {
				n, e := r.Body.Read(tmp)
				buf = append(buf, tmp[:n]...)
				if e != nil {
					break
				}
				if len(buf) > 1<<20 {
					break
				}
			}
			body = string(buf)
		}
		env.SetPHPInput(body)
		env.SetScriptPath(scriptPath)

		// 用 statusRecorder 包装 ResponseWriter 以捕获最终状态码
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if err := phpgo.ServePHP(env, rec, src); err != nil {
			// 错误已在 ServePHP 写入响应
			logger.LogPHPRequest(r, rel, rec.status, rec.bytesSent)
			return
		}
		logger.LogPHPRequest(r, rel, rec.status, rec.bytesSent)
	}
}

// statusRecorder 包装 http.ResponseWriter，记录最终写入的状态码和响应大小。
type statusRecorder struct {
	http.ResponseWriter
	status    int
	wrote     bool
	bytesSent int64
}

func (sr *statusRecorder) WriteHeader(code int) {
	if !sr.wrote {
		sr.status = code
		sr.wrote = true
	}
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	n, err := sr.ResponseWriter.Write(p)
	sr.bytesSent += int64(n)
	return n, err
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// isPHPScript 判断文件是否应由 phpgo 解释执行。
// 标准 PHP 扩展名（.php/.php3/.php4/.phtml/.inc）视为 PHP；
// 已知的二进制/静态文件扩展名（jar/ico/png/jpg/zip 等）永远不按 PHP 处理；
// 其它扩展名若内容含 PHP 开始标签（<?php / <?= / <?）也按 PHP 处理；
// 否则视为静态文件，直接以文件流返回。
func isPHPScript(path, src string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	// 标准 PHP 扩展名
	switch ext {
	case ".php", ".php3", ".php4", ".phtml", ".inc":
		return true
	}
	// 已知的二进制/静态文件扩展名：即使内容碰巧包含 PHP 标签字节也不当 PHP 处理
	switch ext {
	case ".jar", ".zip", ".apk", ".exe", ".dll", ".so", ".bin", ".dat",
		".png", ".jpg", ".jpeg", ".gif", ".bmp", ".webp", ".svg", ".ico",
		".mp3", ".mp4", ".avi", ".mkv", ".flv", ".wav", ".flac",
		".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx",
		".ttf", ".woff", ".woff2", ".otf", ".eot", ".wasm",
		".db", ".sqlite", ".key", ".pem", ".crt", ".cer", ".p12",
		".ts", ".m4s", ".mpd":
		return false
	}
	// 检查内容是否含 PHP 开始标签
	return strings.Contains(src, "<?php") || strings.Contains(src, "<?=") || strings.Contains(src, "<?")
}

func readFile(p string) (string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
