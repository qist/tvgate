package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/qist/tvgate/config"
	"github.com/qist/tvgate/php"
)

// codeRootEntry 代码文件管理器/备份中心可浏览的根目录。
type codeRootEntry struct {
	Index  int    `json:"index"`
	Label  string `json:"label"`
	Path   string `json:"path"`
	Source string `json:"source"` // docroot | php_allowed | sync
}

// codeRoots 返回代码管理器可用的根目录：0 = PHP docroot，其后为 php.allowed_roots。
func (h *ConfigHandler) codeRoots() []codeRootEntry {
	config.CfgMu.RLock()
	docroot := config.Cfg.PHP.DocRoot
	extra := append([]string(nil), config.Cfg.PHP.AllowedRoots...)
	config.CfgMu.RUnlock()

	roots := make([]codeRootEntry, 0, 1+len(extra))
	if strings.TrimSpace(docroot) != "" {
		roots = append(roots, codeRootEntry{Index: 0, Label: "PHP docroot", Path: docroot, Source: "docroot"})
	}
	for _, p := range extra {
		if strings.TrimSpace(p) == "" {
			continue
		}
		// 手工改配置加入的不安全目录直接忽略（保存接口已拦截，这里兜底）
		if err := config.ValidateDocRoot(p); err != nil {
			continue
		}
		roots = append(roots, codeRootEntry{
			Index:  len(roots),
			Label:  fmt.Sprintf("附加目录 %d", len(roots)),
			Path:   p,
			Source: "php_allowed",
		})
	}
	return roots
}

// backupRoots 备份中心可扫描的根目录：PHP docroot、php.allowed_roots，
// 以及已配置的仓库同步目标目录。
//
// 同步的 local_path 可能是 docroot 之外的任意业务目录（不一定出现在
// php.allowed_roots 里），同步覆盖文件时同样会在那里生成 .bak. 备份；
// 这里按 sync 引擎的同一套规则解析并聚合，避免备份中心只能看到 docroot。
func (h *ConfigHandler) backupRoots() []codeRootEntry {
	roots := h.codeRoots()

	config.CfgMu.RLock()
	docroot := config.Cfg.PHP.DocRoot
	syncCfgs := append([]config.SyncConfig(nil), config.Cfg.Sync...)
	syncAllowed := append([]string(nil), config.Cfg.SyncAllowedRoots...)
	config.CfgMu.RUnlock()

	// 与 sync 引擎保持一致：优先用模块初始化时解析好的真实 docroot。
	docRootResolved := php.ResolvedDocRoot()
	if docRootResolved == "" {
		docRootResolved = config.ResolveDocRoot(docroot)
	}

	for _, sc := range syncCfgs {
		abs, err := config.ResolveSyncLocalRoot(sc.LocalPath, docRootResolved, syncAllowed)
		if err != nil || !filepath.IsAbs(abs) {
			continue
		}
		abs = filepath.Clean(abs)
		// 已包含在 docroot/附加目录（会被递归扫描）里的目标不重复加入
		if pathUnderAnyRoot(abs, roots) {
			continue
		}
		label := "同步目录"
		if name := strings.TrimSpace(sc.Name); name != "" {
			label += " · " + name
		}
		roots = append(roots, codeRootEntry{
			Index:  len(roots),
			Label:  label,
			Path:   abs,
			Source: "sync",
		})
	}
	return roots
}

// pathUnderAnyRoot 判断 p 是否等于某个根目录或位于其子目录内。
// 同时比较字符串路径与符号链接解析后的真实路径，避免 docroot 为软链时重复加入。
func pathUnderAnyRoot(p string, roots []codeRootEntry) bool {
	candidates := []string{filepath.Clean(p)}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != candidates[0] {
		candidates = append(candidates, real)
	}
	for _, rt := range roots {
		if strings.TrimSpace(rt.Path) == "" {
			continue
		}
		bases := []string{filepath.Clean(rt.Path)}
		if real, err := filepath.EvalSymlinks(rt.Path); err == nil && real != bases[0] {
			bases = append(bases, real)
		}
		for _, c := range candidates {
			for _, b := range bases {
				if c == b || strings.HasPrefix(c, b+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

// pickRoot 解析 ?root= 索引（缺省 0）并返回对应根目录。
// 只接受已配置的根目录索引，避免通过参数传入任意绝对路径。
func pickRoot(r *http.Request, roots []codeRootEntry) (string, error) {
	if len(roots) == 0 {
		return "", fmt.Errorf("未配置可管理的目录")
	}
	idx := 0
	if v := strings.TrimSpace(r.URL.Query().Get("root")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n >= len(roots) {
			return "", fmt.Errorf("非法的 root 参数")
		}
		idx = n
	}
	return roots[idx].Path, nil
}

// codeRootForRequest 代码管理器接口的根目录（docroot + php.allowed_roots）。
func (h *ConfigHandler) codeRootForRequest(r *http.Request) (string, error) {
	return pickRoot(r, h.codeRoots())
}

// backupRootForRequest 备份中心接口的根目录（额外包含同步目标目录）。
func (h *ConfigHandler) backupRootForRequest(r *http.Request) (string, error) {
	return pickRoot(r, h.backupRoots())
}

// handleCodeRoots 返回可选根目录列表（代码页根目录下拉框用）。
func (h *ConfigHandler) handleCodeRoots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "success",
		"roots":  h.codeRoots(),
	})
}

// handleBackupRoots 返回备份中心可扫描的根目录（docroot / 附加目录 / 同步目录）。
func (h *ConfigHandler) handleBackupRoots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "success",
		"roots":  h.backupRoots(),
	})
}
