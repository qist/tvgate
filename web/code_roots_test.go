package web

import (
	"net/http/httptest"
	"testing"

	"github.com/qist/tvgate/config"
)

func TestCodeRootsAndSelection(t *testing.T) {
	oldDoc := config.Cfg.PHP.DocRoot
	oldAllowed := append([]string(nil), config.Cfg.PHP.AllowedRoots...)
	t.Cleanup(func() {
		config.CfgMu.Lock()
		config.Cfg.PHP.DocRoot = oldDoc
		config.Cfg.PHP.AllowedRoots = oldAllowed
		config.CfgMu.Unlock()
	})

	config.CfgMu.Lock()
	config.Cfg.PHP.DocRoot = "/srv/www"
	// /etc 是不安全目录，应被忽略
	config.Cfg.PHP.AllowedRoots = []string{"/srv/tvbox", "/etc"}
	config.CfgMu.Unlock()

	h := NewConfigHandler(WebConfig{Enabled: true, Path: "/web/"})
	roots := h.codeRoots()
	if len(roots) != 2 {
		t.Fatalf("codeRoots 长度 = %d, want 2（/etc 应被忽略）: %+v", len(roots), roots)
	}
	if roots[0].Path != "/srv/www" || roots[1].Path != "/srv/tvbox" {
		t.Fatalf("codeRoots 顺序不对: %+v", roots)
	}

	cases := []struct {
		query string
		want  string
		ok    bool
	}{
		{"", "/srv/www", true},          // 缺省 docroot
		{"?root=1", "/srv/tvbox", true}, // 附加目录
		{"?root=2", "", false},          // 越界
		{"?root=-1", "", false},         // 负数
		{"?root=abc", "", false},        // 非数字
		{"?root=/etc", "", false},       // 不接受任意路径
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/web/api/code/list"+c.query, nil)
		got, err := h.codeRootForRequest(req)
		if c.ok {
			if err != nil || got != c.want {
				t.Errorf("codeRootForRequest(%q) = (%q,%v), want (%q,nil)", c.query, got, err, c.want)
			}
		} else if err == nil {
			t.Errorf("codeRootForRequest(%q) 应报错，实际返回 %q", c.query, got)
		}
	}
}

// 备份中心除 docroot/php.allowed_roots 外，还要覆盖同步 target：
// 同步目录不一定在 php.allowed_roots 里，也可能在 docroot 之外。
func TestBackupRootsIncludesSyncTargets(t *testing.T) {
	oldDoc := config.Cfg.PHP.DocRoot
	oldAllowed := append([]string(nil), config.Cfg.PHP.AllowedRoots...)
	oldSync := append([]config.SyncConfig(nil), config.Cfg.Sync...)
	oldSyncAllowed := append([]string(nil), config.Cfg.SyncAllowedRoots...)
	t.Cleanup(func() {
		config.CfgMu.Lock()
		config.Cfg.PHP.DocRoot = oldDoc
		config.Cfg.PHP.AllowedRoots = oldAllowed
		config.Cfg.Sync = oldSync
		config.Cfg.SyncAllowedRoots = oldSyncAllowed
		config.CfgMu.Unlock()
	})

	docroot := t.TempDir()
	extra := t.TempDir()
	external := t.TempDir()

	config.CfgMu.Lock()
	config.Cfg.PHP.DocRoot = docroot
	config.Cfg.PHP.AllowedRoots = []string{extra}
	config.Cfg.SyncAllowedRoots = nil
	config.Cfg.Sync = []config.SyncConfig{
		{Name: "外置目录", LocalPath: external},     // docroot 之外、也不在 allowed_roots
		{Name: "docroot 内", LocalPath: "tvbox"}, // 已被 docroot 递归覆盖，不重复加入
		{Name: "重复目标", LocalPath: external},     // 去重
		{Name: "不安全", LocalPath: "/etc"},        // 硬禁区，忽略
	}
	config.CfgMu.Unlock()

	h := NewConfigHandler(WebConfig{Enabled: true, Path: "/web/"})
	roots := h.backupRoots()
	if len(roots) != 3 {
		t.Fatalf("backupRoots 长度 = %d, want 3（docroot + 附加目录 + 同步目录）: %+v", len(roots), roots)
	}
	if roots[0].Path != docroot || roots[0].Source != "docroot" {
		t.Fatalf("roots[0] 应为 docroot: %+v", roots[0])
	}
	if roots[1].Path != extra || roots[1].Source != "php_allowed" {
		t.Fatalf("roots[1] 应为 php.allowed_roots: %+v", roots[1])
	}
	if roots[2].Path != external || roots[2].Source != "sync" {
		t.Fatalf("roots[2] 应为同步目标目录: %+v", roots[2])
	}

	req := httptest.NewRequest("GET", "/web/api/backup/list?root=2", nil)
	got, err := h.backupRootForRequest(req)
	if err != nil || got != external {
		t.Fatalf("backupRootForRequest(root=2) = (%q,%v), want (%q,nil)", got, err, external)
	}
}
