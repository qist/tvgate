package sync

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qist/tvgate/config"
)

// fakeClient 内存版 RepoClient，便于测试同步主流程
type fakeClient struct {
	content map[string]string // relPath -> content
	sha     map[string]string // relPath -> sha
}

func newFakeClient(m map[string]string) *fakeClient {
	f := &fakeClient{content: map[string]string{}, sha: map[string]string{}}
	for path, content := range m {
		f.content[path] = content
		f.sha[path] = computeGitBlobSHA([]byte(content)) // 与归档模式本地计算一致
	}
	return f
}

func (f *fakeClient) Tree(branch, prefix string) ([]FileNode, error) {
	var nodes []FileNode
	for path := range f.content {
		rel, ok := stripPrefix(path, prefix)
		if !ok {
			continue
		}
		nodes = append(nodes, FileNode{Path: rel, SHA: f.sha[path]})
	}
	return nodes, nil
}

func (f *fakeClient) Fetch(path, ref string) ([]byte, error) {
	return []byte(f.content[path]), nil
}

func (f *fakeClient) Archive(branch string) ([]byte, error) {
	// 构造与 content 等价的 tar.gz 归档，模拟整仓下载
	return buildFakeArchive(f.content), nil
}

func (f *fakeClient) RepoID() string { return "owner/repo" }

// buildFakeArchive 将 map 打包为带顶层目录前缀的 tar.gz（与 GitHub 归档结构一致：topdir/<path>）
func buildFakeArchive(content map[string]string) []byte {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for path, c := range content {
		hdr := &tar.Header{
			Name: "repo-topdir/" + path,
			Mode: 0644,
			Size: int64(len(c)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil
		}
		if _, err := tw.Write([]byte(c)); err != nil {
			return nil
		}
	}
	tw.Close()
	gw.Close()
	return buf.Bytes()
}

func newTestManager(localRoot string, fc *fakeClient, delete bool) *SyncManager {
	return &SyncManager{
		cfg:       &config.SyncConfig{Branch: "main", Delete: boolPtr(delete)},
		client:    fc,
		localRoot: localRoot,
	}
}

func TestSyncOnceFirstAndIncremental(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{"a.php": "<?php echo 1;", "sub/b.txt": "bbb"})
	sm := newTestManager(localRoot, fc, true)

	// 首次全量
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(localRoot, "a.php")); string(b) != "<?php echo 1;" {
		t.Fatalf("a.php = %q", b)
	}
	m := LoadManifest(localRoot)
	if m.Files["sub/b.txt"] != fc.sha["sub/b.txt"] {
		t.Fatalf("manifest sha mismatch")
	}

	// 增量：内容未变 → 跳过（文件修改时间不应变化）
	fi1, _ := os.Stat(filepath.Join(localRoot, "a.php"))
	sm.syncOnce(context.Background())
	fi2, _ := os.Stat(filepath.Join(localRoot, "a.php"))
	if !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Fatal("unchanged file should not be rewritten")
	}

	// 增量：修改一个文件 → 只更新该文件
	fc.content["sub/b.txt"] = "bbb2"
	fc.sha["sub/b.txt"] = computeGitBlobSHA([]byte("bbb2"))
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(localRoot, "sub/b.txt")); string(b) != "bbb2" {
		t.Fatalf("sub/b.txt = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(localRoot, "a.php")); string(b) != "<?php echo 1;" {
		t.Fatalf("a.php should be untouched, got %q", b)
	}
}

func TestSyncOnceDelete(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{"a.txt": "v1"})
	sm := newTestManager(localRoot, fc, true)
	sm.syncOnce(context.Background())

	// 远端删除 a.txt，delete=true → 本地删除
	fc.content = map[string]string{}
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(localRoot, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("a.txt should be deleted")
	}
}

// TestSyncDeleteBranchRecreatedRenamedFiles 分支删除后以同名重建、代码文件名变化
// （例如 gh-pages 静态站构建产物哈希换名）：delete=true 时旧文件必须删除。
func TestSyncDeleteBranchRecreatedRenamedFiles(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{
		"_nuxt/old-a.js": "old-a",
		"_nuxt/old-b.js": "old-b",
		"index.html":     "old",
	})
	sm := newTestManager(localRoot, fc, true)
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 模拟远端分支删除并以同名重建：旧文件全部换名为新哈希文件
	fc.content = map[string]string{
		"_nuxt/new-a.js": "new-a",
		"_nuxt/new-b.js": "new-b",
		"index.html":     "new",
	}
	fc.sha = map[string]string{}
	for p, c := range fc.content {
		fc.sha[p] = computeGitBlobSHA([]byte(c))
	}
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"_nuxt/old-a.js", "_nuxt/old-b.js"} {
		if _, err := os.Stat(filepath.Join(localRoot, old)); !os.IsNotExist(err) {
			t.Fatalf("旧文件 %s 应随远端删除而清理", old)
		}
	}
	for _, p := range []string{"_nuxt/new-a.js", "_nuxt/new-b.js", "index.html"} {
		if _, err := os.Stat(filepath.Join(localRoot, p)); err != nil {
			t.Fatalf("新文件 %s 应同步存在: %v", p, err)
		}
	}
}

// TestSyncDeleteCleansUntrackedStaleFiles delete=true 时，即使旧文件未写入 manifest
// （首次同步 / manifest 丢失 / 旧分支遗留），也要按镜像语义清理；protect/exclude 仍保留。
func TestSyncDeleteCleansUntrackedStaleFiles(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(filepath.Join(localRoot, "_nuxt"), 0755)
	os.WriteFile(filepath.Join(localRoot, "_nuxt", "legacy.js"), []byte("legacy"), 0644)
	os.WriteFile(filepath.Join(localRoot, "keep.txt"), []byte("keep"), 0644)
	os.WriteFile(filepath.Join(localRoot, "local.tmp"), []byte("tmp"), 0644)

	fc := newFakeClient(map[string]string{"_nuxt/new.js": "new"})
	sm := newTestManager(localRoot, fc, true)
	sm.cfg.Protect = []string{"keep.txt"}
	sm.cfg.Exclude = []string{"*.tmp"}
	sm.cfg.Backup = boolPtr(false)
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(localRoot, "_nuxt", "legacy.js")); !os.IsNotExist(err) {
		t.Fatal("未跟踪的旧文件 legacy.js 应被删除")
	}
	if _, err := os.Stat(filepath.Join(localRoot, "_nuxt", "new.js")); err != nil {
		t.Fatalf("新文件应同步存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(localRoot, "keep.txt")); err != nil {
		t.Fatalf("protect 内文件不应被删除: %v", err)
	}
	if _, err := os.Stat(filepath.Join(localRoot, "local.tmp")); err != nil {
		t.Fatalf("exclude 内文件不应被删除: %v", err)
	}
}

func TestSyncOnceProtect(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{"a.txt": "v1"})
	sm := newTestManager(localRoot, fc, true)
	sm.syncOnce(context.Background())

	// 本地私有化 a.txt（手工编辑），加入 protect
	os.WriteFile(filepath.Join(localRoot, "a.txt"), []byte("local edit"), 0644)
	sm.cfg.Protect = []string{"a.txt"}

	// 远端删除 a.txt → protect 内不删除
	fc.content = map[string]string{}
	sm.syncOnce(context.Background())
	if b, _ := os.ReadFile(filepath.Join(localRoot, "a.txt")); string(b) != "local edit" {
		t.Fatalf("protected file should be kept: %q", b)
	}

	// 远端重新出现且内容不同 → protect 内不覆盖
	fc.content = map[string]string{"a.txt": "v2"}
	fc.sha["a.txt"] = computeGitBlobSHA([]byte("v2"))
	sm.syncOnce(context.Background())
	if b, _ := os.ReadFile(filepath.Join(localRoot, "a.txt")); string(b) != "local edit" {
		t.Fatalf("protected file should not be overwritten: %q", b)
	}
}

func TestSyncOncePHPInvalid(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{"bad.php": "<?php echo \"unterminated;"})
	sm := newTestManager(localRoot, fc, true)
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(localRoot, "bad.php")); !os.IsNotExist(err) {
		t.Fatal("invalid php should not be written")
	}
}

// TestSyncOnceArchive 变更文件数超过阈值时走整仓归档路径，全部文件正确落盘且 manifest 记录
func TestSyncOnceArchive(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	// 构造 > archiveThreshold 个文件，确保触发归档下载
	content := map[string]string{}
	for i := 0; i < archiveThreshold+10; i++ {
		content[fmt.Sprintf("f%02d.txt", i)] = fmt.Sprintf("content-%d", i)
	}
	content["sub/nested.txt"] = "nested"
	fc := newFakeClient(content)
	sm := newTestManager(localRoot, fc, true)

	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < archiveThreshold+10; i++ {
		p := filepath.Join(localRoot, fmt.Sprintf("f%02d.txt", i))
		if b, _ := os.ReadFile(p); string(b) != fmt.Sprintf("content-%d", i) {
			t.Fatalf("%s = %q", p, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(localRoot, "sub/nested.txt")); string(b) != "nested" {
		t.Fatalf("nested = %q", b)
	}
	m := LoadManifest(localRoot)
	if len(m.Files) != archiveThreshold+11 {
		t.Fatalf("manifest files = %d, want %d", len(m.Files), archiveThreshold+11)
	}

	// 增量：内容不变 → 全部跳过（不再触发归档下载，且文件不变）
	sm.syncOnce(context.Background())
	m2 := LoadManifest(localRoot)
	if len(m2.Files) != archiveThreshold+11 {
		t.Fatalf("second pass manifest files = %d", len(m2.Files))
	}
}

// TestExtractArchive 解析真实结构归档（顶层目录 + 子目录）
func TestExtractArchive(t *testing.T) {
	content := map[string]string{
		"a.txt":      "hello",
		"sub/b.txt":  "world",
		"sub/deep/c": "deep",
	}
	archive := buildFakeArchive(content)
	files, err := extractArchive(archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("files = %d, want 3: %v", len(files), files)
	}
	if string(files["a.txt"]) != "hello" || string(files["sub/b.txt"]) != "world" || string(files["sub/deep/c"]) != "deep" {
		t.Fatalf("content mismatch: %v", files)
	}
}

// TestManagerLoopStops 回归：配置热加载后旧管理器 stop() 必须真正停止循环，
// 否则旧分支实例残留、多实例互相覆盖 manifest（每轮反复"更新"）。
func TestManagerLoopStops(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{"a.txt": "v1"})
	sm := newTestManager(localRoot, fc, true)
	ctx, cancel := context.WithCancel(context.Background())
	sm.cancel = cancel

	done := make(chan struct{})
	go func() {
		sm.loop(ctx)
		close(done)
	}()
	// 等首轮同步跑起来
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-done:
		// 已停止 ✓
	case <-time.After(3 * time.Second):
		t.Fatal("loop did not stop after cancel (管理器残留 bug)")
	}
}

// TestSyncExclude 排除清单：命中项不下载、不覆盖、不删除，并从 manifest 移除；
// 取消排除后可以恢复正常同步。
func TestSyncExclude(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{
		"a.php":         "<?php echo 1;",
		"skip/keep.txt": "K",
		"cache/x.bin":   "X",
		"note.tmp":      "T",
	})
	sm := newTestManager(localRoot, fc, true)
	sm.cfg.Exclude = []string{"skip/", "cache/*", "*.tmp"}

	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"skip/keep.txt", "cache/x.bin", "note.tmp"} {
		if _, err := os.Stat(filepath.Join(localRoot, p)); !os.IsNotExist(err) {
			t.Fatalf("%s 应被排除，实际存在（err=%v）", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(localRoot, "a.php")); err != nil {
		t.Fatalf("a.php 应同步存在: %v", err)
	}
	m := LoadManifest(localRoot)
	for _, p := range []string{"skip/keep.txt", "cache/x.bin", "note.tmp"} {
		if _, ok := m.Files[p]; ok {
			t.Fatalf("排除项不应写入 manifest: %s", p)
		}
	}
	if _, ok := m.Files["a.php"]; !ok {
		t.Fatalf("a.php 应写入 manifest")
	}

	// 排除目录里用户自建的文件，delete=true 时也不能被删除
	localSkip := filepath.Join(localRoot, "cache", "x.bin")
	os.MkdirAll(filepath.Dir(localSkip), 0755)
	if err := os.WriteFile(localSkip, []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(localSkip); err != nil || string(b) != "local" {
		t.Fatalf("排除项被误删/改动: %q, %v", b, err)
	}

	// 取消排除 → 恢复下载（此前未跟踪）
	sm.cfg.Exclude = nil
	if err := sm.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(localRoot, "skip/keep.txt")); err != nil || string(b) != "K" {
		t.Fatalf("取消排除后 skip/keep.txt = %q, %v", b, err)
	}
}

// TestTriggerNow 手动触发：按配置下标找到管理器并执行一次同步。
func TestTriggerNow(t *testing.T) {
	root := t.TempDir()
	localRoot := filepath.Join(root, "tvbox")
	os.MkdirAll(localRoot, 0755)

	fc := newFakeClient(map[string]string{"a.txt": "v1"})
	sm := newTestManager(localRoot, fc, true)
	sm.entryIndex = 3

	managerMu.Lock()
	old := managers
	managers = []*SyncManager{sm}
	managerMu.Unlock()
	defer func() {
		managerMu.Lock()
		managers = old
		managerMu.Unlock()
	}()

	msg, err := TriggerNow(3)
	if err != nil {
		t.Fatalf("TriggerNow(3): %v", err)
	}
	if msg == "" {
		t.Fatal("TriggerNow 返回空摘要")
	}
	if _, err := os.Stat(filepath.Join(localRoot, "a.txt")); err != nil {
		t.Fatalf("手动同步未落盘: %v", err)
	}
	if _, err := TriggerNow(0); err == nil {
		t.Fatal("未启用/不存在的下标应返回错误")
	}
}

// TestResolveLocalRoot 本地目标解析：相对路径锚定 docroot 且防穿越，绝对路径直用。
func TestResolveLocalRoot(t *testing.T) {
	cases := []struct {
		localPath string
		docRoot   string
		allowed   []string
		want      string
		wantErr   bool
	}{
		{"tvbox", "/data/www", nil, "/data/www/tvbox", false},
		{".", "/data/www", nil, "/data/www", false},
		{"", "/data/www", nil, "/data/www", false},
		{"../etc", "/data/www", nil, "", true},
		{"/opt/nginx/conf/waf", "", nil, "/opt/nginx/conf/waf", false},
		{"/", "/data/www", nil, "", true},
		{"/etc", "", nil, "", true},
		{"/etc/nginx", "", nil, "", true},
		{"/root/data", "", nil, "", true},
		{"/opt/.ssh/data", "", nil, "", true},
		{"/usr/share/nginx/html/x", "", nil, "", true},
		{"/usr/share/nginx/html/x", "", []string{"/usr/share/nginx/html"}, "/usr/share/nginx/html/x", false},
		{"/etc/nginx", "", []string{"/etc"}, "", true},
		{"tvbox", "", nil, "", true},
	}
	for _, c := range cases {
		got, err := resolveLocalRoot(c.localPath, c.docRoot, c.allowed)
		if c.wantErr {
			if err == nil {
				t.Errorf("resolveLocalRoot(%q, %q) 期望报错，得到 %q", c.localPath, c.docRoot, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("resolveLocalRoot(%q, %q) = %q, %v，want %q", c.localPath, c.docRoot, got, err, c.want)
		}
	}
}

// TestPreflightAbsoluteRootSymlink 创建前预检：父目录软链指向普通目录允许，
// 指向系统敏感目录（/etc）必须拒绝。
func TestPreflightAbsoluteRootSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("符号链接语义按 Unix 校验")
	}
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("创建软链失败: %v", err)
	}
	if err := preflightAbsoluteRoot(filepath.Join(link, "waf")); err != nil {
		t.Fatalf("指向普通目录的软链不应拒绝: %v", err)
	}
	bad := filepath.Join(base, "bad")
	if err := os.Symlink("/etc", bad); err != nil {
		t.Skipf("创建软链失败: %v", err)
	}
	if err := preflightAbsoluteRoot(filepath.Join(bad, "waf")); err == nil {
		t.Fatal("指向 /etc 的软链应被拒绝")
	}
}

// TestIsolatedFilesSkipsHiddenDirs 隐藏目录（.git 等）整体跳过，不逐个文件刷孤立日志。
func TestIsolatedFilesSkipsHiddenDirs(t *testing.T) {
	root := t.TempDir()
	stub := newTestManager(root, newFakeClient(nil), false)
	if err := os.MkdirAll(filepath.Join(root, ".git", "objects", "pack"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "objects", "pack", "p.pack"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "local.txt"), []byte("y"), 0644); err != nil {
		t.Fatal(err)
	}
	got := stub.isolatedFiles(map[string]string{})
	for _, p := range got {
		if strings.HasPrefix(p, ".git/") {
			t.Fatalf(".git 下的文件不应出现在孤立列表: %s", p)
		}
	}
	found := false
	for _, p := range got {
		if p == "local.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("普通本地文件应出现在孤立列表: %v", got)
	}
}
