package sync

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	gosync "sync"

	"github.com/qist/tvgate/config"
	"github.com/qist/tvgate/logger"
	"github.com/qist/tvgate/php"
)

// SyncManager 仓库同步管理器（单向：仓库 → 本地）。
type SyncManager struct {
	cfg        *config.SyncConfig
	githubCfg  config.GithubConfig
	client     RepoClient
	localRoot  string
	cancel     context.CancelFunc
	entryIndex int          // 在 config.Cfg.Sync 中的下标，供手动同步定位
	runMu      gosync.Mutex // 串行化定时与手动同步，避免并发写同一目录
}

// archiveThreshold 变更文件数超过该值时改用整仓归档下载（1 次请求），避免逐文件拉取触发 API 限流
const archiveThreshold = 20

var (
	managerMu gosync.Mutex
	managers  []*SyncManager
)

// Start 启动（或替换全部已有实例）仓库同步。
// 每次调用都会停止旧实例并按最新配置重启，供启动与配置热加载共用。
// 支持多仓库：config.Cfg.Sync 列表中的每个 enabled 条目各自启动一个同步循环。
func Start(c *config.Config) {
	managerMu.Lock()
	defer managerMu.Unlock()

	// 停止全部旧实例
	for _, m := range managers {
		m.stop()
	}
	managers = nil

	if len(c.Sync) == 0 {
		return
	}
	for i := range c.Sync {
		entry := &c.Sync[i]
		if !entry.Enabled {
			continue
		}
		sm := newManager(entry, c.Github, i, c.SyncAllowedRoots)
		if sm == nil {
			continue
		}
		// 每个实例独立可取消 context，旧实例 stop() 时能真正停止循环，
		// 避免配置热加载后旧管理器残留、多实例互相覆盖 manifest
		ctx, cancel := context.WithCancel(config.ServerCtx)
		sm.cancel = cancel
		managers = append(managers, sm)
		go sm.loop(ctx)
		logger.LogPrintf("🚀 [sync] 已启动: %s (branch=%s) → %s，间隔 %s",
			syncLabel(entry), entry.Branch, sm.localRoot, entry.Interval)
	}
}

// TriggerNow 手动触发指定条目（config.Cfg.Sync 下标）立即同步一次，返回摘要。
// 由 Web「立即同步」按钮调用；与定时循环共用 runMu 串行执行。
func TriggerNow(index int) (string, error) {
	managerMu.Lock()
	var m *SyncManager
	for _, x := range managers {
		if x.entryIndex == index {
			m = x
			break
		}
	}
	managerMu.Unlock()

	if m == nil {
		return "", fmt.Errorf("仓库未启用或不存在，请先保存并启用配置")
	}
	ctx, cancel := context.WithTimeout(config.ServerCtx, 15*time.Minute)
	defer cancel()
	start := time.Now()
	if err := m.syncOnce(ctx); err != nil {
		return "", err
	}
	return fmt.Sprintf("同步完成（%s）", time.Since(start).Round(time.Millisecond)), nil
}

// syncLabel 生成仓库标识（有 name 时用 name + repo@branch）
func syncLabel(s *config.SyncConfig) string {
	if s.Name != "" {
		return fmt.Sprintf("%s (%s@%s)", s.Name, s.Repo, s.Branch)
	}
	return fmt.Sprintf("%s@%s", s.Repo, s.Branch)
}

// resolveLocalRoot 解析同步目标目录：
//   - 相对路径以 php docroot 为锚点，必须落在 docroot 内（防 ../ 穿越）
//   - 绝对路径直接使用（如 /opt/nginx/conf/waf、/usr/share/nginx/html/x），
//     默认沿用 docroot 安全规则；allowedRoots 中的目录前缀可额外放行
//
// 具体规则在 config.ResolveSyncLocalRoot，web 备份中心复用同一实现。
func resolveLocalRoot(localPath, docRoot string, allowedRoots []string) (string, error) {
	return config.ResolveSyncLocalRoot(localPath, docRoot, allowedRoots)
}

// preflightAbsoluteRoot 在 MkdirAll 之前校验绝对 local_path 最近已存在祖先的真实路径，
// 防止父目录软链把创建/写入引到系统敏感目录。
func preflightAbsoluteRoot(root string) error {
	probe := root
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	realProbe, err := filepath.EvalSymlinks(probe)
	if err != nil {
		return fmt.Errorf("解析路径失败: %v", err)
	}
	// 祖先已到磁盘根目录：剩余层级都是待创建的普通目录，无需校验根本身
	if filepath.Dir(realProbe) == realProbe {
		return nil
	}
	if err := config.ValidateSyncRootAncestor(realProbe); err != nil {
		return fmt.Errorf("父目录 %s 不安全: %v", realProbe, err)
	}
	return nil
}

func newManager(entry *config.SyncConfig, githubCfg config.GithubConfig, index int, allowedRoots []string) *SyncManager {
	docRoot := php.ResolvedDocRoot()
	localRoot, err := resolveLocalRoot(entry.LocalPath, docRoot, allowedRoots)
	if err != nil {
		logger.LogPrintf("❌ [sync] %v，跳过同步 %s", err, syncLabel(entry))
		return nil
	}
	// 绝对路径在创建目录前先校验「最近已存在祖先」的真实位置：
	// 若某一级父目录是软链且指向 /etc、/root 等敏感目录，直接拒绝，
	// 避免 MkdirAll 先在敏感位置建出目录（创建后再校验只能事后发现）。
	if filepath.IsAbs(entry.LocalPath) {
		if err := preflightAbsoluteRoot(localRoot); err != nil {
			logger.LogPrintf("❌ [sync] local_path 不安全: %v", err)
			return nil
		}
	}
	if err := os.MkdirAll(localRoot, 0755); err != nil {
		logger.LogPrintf("❌ [sync] 创建目标目录失败: %v", err)
		return nil
	}
	// 绝对路径再校验一次符号链接解析后的真实目录：防止 local_path 的某一级
	// 软链指向 /etc、/root 等敏感位置（路径不存在时 EvalSymlinks 会失败，
	// 此时上面的字符串校验已覆盖；目录创建成功后再解析即可拿到真实路径）。
	if filepath.IsAbs(entry.LocalPath) {
		real, err := filepath.EvalSymlinks(localRoot)
		if err != nil {
			logger.LogPrintf("❌ [sync] 解析目标目录失败: %v", err)
			return nil
		}
		if err := config.ValidateSyncRoot(real, allowedRoots); err != nil {
			logger.LogPrintf("❌ [sync] local_path 解析后不安全: %v", err)
			return nil
		}
		localRoot = real
	}
	sm := &SyncManager{
		cfg:        entry,
		githubCfg:  githubCfg,
		localRoot:  filepath.Clean(localRoot),
		entryIndex: index,
	}
	switch entry.Type {
	case "gitlab":
		sm.client = NewGitLabClient(*entry)
	case "gitee":
		sm.client = NewGiteeClient(*entry)
	default:
		sm.client = NewGitHubClient(*entry, githubCfg)
	}
	return sm
}

// stop 停止同步循环
func (s *SyncManager) stop() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// loop 主循环：立即执行一次，之后按 interval 轮询；失败指数退避 3s → 15s → 60s → 5min。
func (s *SyncManager) loop(ctx context.Context) {
	interval := s.cfg.Interval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	backoff := time.Duration(0)
	first := true
	for {
		if !first {
			select {
			case <-ctx.Done():
				logger.LogPrintf("🛑 [sync] 同步已停止")
				return
			case <-ticker.C:
			}
		}
		first = false
		if err := s.syncOnce(ctx); err != nil {
			if backoff == 0 {
				backoff = 3 * time.Second
			} else {
				switch backoff {
				case 3 * time.Second:
					backoff = 15 * time.Second
				case 15 * time.Second:
					backoff = 60 * time.Second
				default:
					backoff = 5 * time.Minute
				}
			}
			logger.LogPrintf("⚠️ [sync] 同步失败: %v（%.0fs 后重试）", err, backoff.Seconds())
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			continue
		}
		backoff = 0
	}
}

// syncOnce 执行一次完整同步（见 doc/sync-dev.md §6.2）。
func (s *SyncManager) syncOnce(ctx context.Context) error {
	s.runMu.Lock()
	defer s.runMu.Unlock()

	cfg := s.cfg

	// 读本地 manifest
	manifest := LoadManifest(s.localRoot)

	// 首次同步（无 manifest）或增量树拉取失败（如未认证 API 限流）→
	// 直接用整仓归档（公开仓库走 codeload 不占 API 限额）+ 本地计算 git blob sha，
	// 完全不依赖 tree API，避免逐文件拉取触发限流。
	if len(manifest.Files) == 0 {
		if err := s.syncFromArchive(ctx, manifest); err != nil {
			// 归档不可用（如平台无归档/私有权限不足）→ 回退增量式首次全量（tree + 逐文件）
			logger.LogPrintf("⚠️ [sync] %s 归档同步失败(%v)，回退增量式首次全量", syncLabel(cfg), err)
		} else {
			return nil
		}
	}

	// 1. 拉取远端目录树（增量对比）
	remote, err := s.client.Tree(cfg.Branch, cfg.RepoPath)
	if err != nil {
		logger.LogPrintf("⚠️ [sync] %s 增量树拉取失败(%v)，降级整仓归档", syncLabel(cfg), err)
		return s.syncFromArchive(ctx, manifest)
	}
	// 2. 过滤 only_php + protect 保护清单（永不覆盖、永不删除）+ exclude 排除清单（完全跳过）
	remoteFiles := map[string]string{}
	protected := 0
	excluded := 0
	for _, n := range remote {
		if cfg.OnlyPHP && !isPHPFile(n.Path) {
			continue
		}
		if isExcluded(cfg.Exclude, n.Path) {
			excluded++
			continue
		}
		if isProtected(cfg.Protect, n.Path) {
			protected++
			continue
		}
		remoteFiles[n.Path] = n.SHA
	}
	// 已排除的文件从 manifest 移除：不再跟踪，避免 delete=true 时被当成
	// “远端已删除”而在本地删掉；日后取消排除会重新全量下载。
	if len(cfg.Exclude) > 0 {
		for path := range manifest.Files {
			if isExcluded(cfg.Exclude, path) {
				delete(manifest.Files, path)
				excluded++
			}
		}
	}

	// 4. 计算差异
	var toUpdate, toDelete []string
	for path, sha := range remoteFiles {
		if manifest.Files[path] != sha {
			toUpdate = append(toUpdate, path)
		}
	}
	if cfg.Delete != nil && *cfg.Delete {
		for path := range manifest.Files {
			if _, ok := remoteFiles[path]; !ok {
				if isExcluded(cfg.Exclude, path) {
					excluded++
					continue
				}
				if isProtected(cfg.Protect, path) {
					protected++
					continue
				}
				toDelete = append(toDelete, path)
			}
		}
	}

	// 4.5 决定拉取策略：变更多（含首次全量）时用归档包一次拉全仓，
	// 避免大仓库逐文件 blob 请求触发 GitHub 未认证 API 限流（60 次/小时）
	useArchive := len(toUpdate) > archiveThreshold
	var archiveFiles map[string][]byte
	if useArchive {
		data, err := s.client.Archive(cfg.Branch)
		if err != nil {
			logger.LogPrintf("⚠️ [sync] %s 下载仓库归档失败，回退逐文件: %v", syncLabel(cfg), err)
		} else if af, err := extractArchive(data); err != nil {
			logger.LogPrintf("⚠️ [sync] %s 解析归档失败，回退逐文件: %v", syncLabel(cfg), err)
		} else {
			archiveFiles = af
			logger.LogPrintf("ℹ️ [sync] %s 变更 %d 个文件，使用仓库归档（%d 个文件）", syncLabel(cfg), len(toUpdate), len(af))
		}
	}

	// 5. 应用更新
	result := &ApplyResult{}
	for _, path := range toUpdate {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		var content []byte
		if archiveFiles != nil {
			content = archiveFiles[path]
			if content == nil {
				logger.LogPrintf("⚠️ [sync] %s 归档中缺少 %s", syncLabel(cfg), path)
				result.Errors = append(result.Errors, fmt.Sprintf("归档缺少 %s", path))
				continue
			}
		} else {
			var err error
			content, err = s.client.Fetch(path, remoteFiles[path])
			if err != nil {
				logger.LogPrintf("⚠️ [sync] 下载失败 %s: %v", path, err)
				result.Errors = append(result.Errors, fmt.Sprintf("下载失败 %s: %v", path, err))
				continue
			}
		}
		if err := ApplyUpdate(s.localRoot, cfg, path, content, result); err != nil {
			continue // 已记日志
		}
		manifest.Files[path] = remoteFiles[path]
	}

	// 6. 删除远端已删文件（protect 保护内已在上方剔除）
	for _, path := range toDelete {
		if err := ApplyDelete(s.localRoot, cfg, path, result); err != nil {
			continue
		}
		delete(manifest.Files, path)
	}
	// 6.1 delete=true 时按镜像语义清理本地残留：
	// 分支删除重建 / 强制推送后，旧代码文件（如带哈希的构建产物）换名，
	// 可能不在 manifest 中（首次同步、manifest 丢失、旧配置遗留），
	// 仅遍历 manifest 无法删掉它们，这里一并清理（protect/exclude/隐藏文件/.bak 仍跳过）。
	s.deleteStaleLocal(remoteFiles, manifest, result)

	// 6.5 统计孤立文件（本地有、远端无，且不在 protect 内）→ 记日志供核对
	isolated := s.isolatedFiles(remoteFiles)

	// 7. 更新 manifest
	if err := manifest.Save(s.localRoot, s.client.RepoID(), cfg.Branch); err != nil {
		logger.LogPrintf("⚠️ [sync] 保存 manifest 失败: %v", err)
	}

	// 8. 日志
	skipped := len(remoteFiles) - len(toUpdate)
	logger.LogPrintf("📦 [sync] %s 增量完成: %d 更新 / %d 新增 / %d 删除 / %d 跳过 / %d 保护 / %d 排除 / %d 孤立文件",
		syncLabel(cfg),
		result.Updated, result.Added, result.Deleted, skipped, protected, excluded, len(isolated))
	for _, p := range isolated {
		logger.LogPrintf("ℹ️ [sync]   孤立文件(本地私有，未同步): %s", p)
	}
	if len(result.Errors) > 0 {
		logger.LogPrintf("⚠️ [sync] %d 个文件处理失败: %v", len(result.Errors), result.Errors)
	}
	return nil
}

// syncFromArchive 整仓归档同步：下载 tar.gz → 解析 → 本地计算 git blob sha → 与 manifest 对比增量应用。
// 公开仓库走 codeload 直连不占 API 限额；首次同步/树 API 限流时使用，不依赖 tree API。
func (s *SyncManager) syncFromArchive(ctx context.Context, manifest *Manifest) error {
	cfg := s.cfg
	start := time.Now()

	data, err := s.client.Archive(cfg.Branch)
	if err != nil {
		return fmt.Errorf("下载仓库归档失败: %w", err)
	}
	files, err := extractArchive(data)
	if err != nil {
		return fmt.Errorf("解析仓库归档失败: %w", err)
	}

	// 构建远端文件表（本地计算 git blob sha，无需 tree API）
	remoteFiles := map[string]string{}
	protected := 0
	excluded := 0
	for path, content := range files {
		if cfg.OnlyPHP && !isPHPFile(path) {
			continue
		}
		if isExcluded(cfg.Exclude, path) {
			excluded++
			continue
		}
		if isProtected(cfg.Protect, path) {
			protected++
			continue
		}
		remoteFiles[path] = computeGitBlobSHA(content)
	}
	// 排除项不再跟踪（同增量模式）
	if len(cfg.Exclude) > 0 {
		for path := range manifest.Files {
			if isExcluded(cfg.Exclude, path) {
				delete(manifest.Files, path)
				excluded++
			}
		}
	}

	// 计算差异
	var toUpdate, toDelete []string
	for path, sha := range remoteFiles {
		if manifest.Files[path] != sha {
			toUpdate = append(toUpdate, path)
		}
	}
	if cfg.Delete != nil && *cfg.Delete {
		for path := range manifest.Files {
			if _, ok := remoteFiles[path]; !ok {
				if isExcluded(cfg.Exclude, path) {
					excluded++
					continue
				}
				if isProtected(cfg.Protect, path) {
					protected++
					continue
				}
				toDelete = append(toDelete, path)
			}
		}
	}

	// 应用更新（内容来自归档）
	result := &ApplyResult{}
	for _, path := range toUpdate {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := ApplyUpdate(s.localRoot, cfg, path, files[path], result); err != nil {
			continue // 已记日志
		}
		manifest.Files[path] = remoteFiles[path]
	}

	// 删除远端已删文件
	for _, path := range toDelete {
		if err := ApplyDelete(s.localRoot, cfg, path, result); err != nil {
			continue
		}
		delete(manifest.Files, path)
	}
	// delete=true 时同样清理未跟踪的本地残留（分支重建/文件换名等）
	s.deleteStaleLocal(remoteFiles, manifest, result)

	// 孤立文件报告
	isolated := s.isolatedFiles(remoteFiles)

	// 保存 manifest
	if err := manifest.Save(s.localRoot, s.client.RepoID(), cfg.Branch); err != nil {
		logger.LogPrintf("⚠️ [sync] 保存 manifest 失败: %v", err)
	}

	skipped := len(remoteFiles) - len(toUpdate)
	logger.LogPrintf("📦 [sync] %s 归档同步完成(%s): %d 更新 / %d 新增 / %d 删除 / %d 跳过 / %d 保护 / %d 排除 / %d 孤立文件",
		syncLabel(cfg), time.Since(start).Round(time.Millisecond),
		result.Updated, result.Added, result.Deleted, skipped, protected, excluded, len(isolated))
	for _, p := range isolated {
		logger.LogPrintf("ℹ️ [sync]   孤立文件(本地私有，未同步): %s", p)
	}
	if len(result.Errors) > 0 {
		logger.LogPrintf("⚠️ [sync] %d 个文件处理失败: %v", len(result.Errors), result.Errors)
	}
	return nil
}

// computeGitBlobSHA 计算与 GitHub/GitLab blob sha 一致的本地校验值：
// sha1("blob " + 长度 + "\0" + 内容)，与 git 对象格式一致，可跨模式对比。
func computeGitBlobSHA(content []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// deleteStaleLocal 在 delete=true 时按镜像语义清理本地存在、远端不存在的文件。
// manifest 跟踪的路径已由 toDelete 处理；这里补删未跟踪的残留文件，
// 例如分支删除后重建、文件改名为新的哈希文件名时遗留的旧文件。
// protect / exclude / 隐藏文件 / .bak 备份 / manifest 仍由 isolatedFiles 跳过。
func (s *SyncManager) deleteStaleLocal(remoteFiles map[string]string, manifest *Manifest, result *ApplyResult) {
	if !deleteEnabled(s.cfg) {
		return
	}
	for _, path := range s.isolatedFiles(remoteFiles) {
		if err := ApplyDelete(s.localRoot, s.cfg, path, result); err != nil {
			continue
		}
		delete(manifest.Files, path)
	}
}

// isolatedFiles 枚举本地 localRoot 下的文件，返回远端树中不存在的本地私有文件（仅用于报告）。
func (s *SyncManager) isolatedFiles(remoteFiles map[string]string) []string {
	var isolated []string
	_ = filepath.WalkDir(s.localRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == s.localRoot {
			return nil
		}
		name := d.Name()
		// 跳过 manifest / 隐藏文件 / .bak 备份；隐藏目录整体跳过，
		// 否则 .git 下的每个对象都会作为“孤立文件”打印一行日志。
		if name == manifestName || strings.HasPrefix(name, ".") || strings.Contains(name, ".bak.") {
			if d.IsDir() && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(s.localRoot, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if isProtected(s.cfg.Protect, rel) {
			return nil
		}
		// 排除项本来就不参与同步，不算“孤立文件”，避免日志噪音
		if isExcluded(s.cfg.Exclude, rel) {
			return nil
		}
		if _, ok := remoteFiles[rel]; !ok {
			isolated = append(isolated, rel)
		}
		return nil
	})
	return isolated
}

// extractArchive 解析仓库归档，返回 相对路径(去掉顶层仓库目录前缀) → 内容。
// 自动识别 tar.gz（gzip 魔数）与 zip（PK 魔数），分别对应 GitHub/GitLab 与 Gitee 归档。
func extractArchive(data []byte) (map[string][]byte, error) {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return extractTarGz(data)
	}
	if len(data) >= 4 && data[0] == 'P' && data[1] == 'K' {
		return extractZip(data)
	}
	return nil, fmt.Errorf("无法识别的归档格式")
}

// extractTarGz 解析 tar.gz（GitHub / GitLab 归档）
func extractTarGz(data []byte) (map[string][]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		rel, ok := stripArchivePath(hdr.Name)
		if !ok {
			continue
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		files[rel] = content
	}
	return files, nil
}

// extractZip 解析 zip 归档（Gitee 归档）
func extractZip(data []byte) (map[string][]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rel, ok := stripArchivePath(f.Name)
		if !ok {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		files[rel] = content
	}
	return files, nil
}

// stripArchivePath 去掉顶层仓库目录（如 qist-tvbox-<sha>/），并做路径穿越防护。
func stripArchivePath(name string) (string, bool) {
	parts := strings.SplitN(filepath.ToSlash(name), "/", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", false
	}
	rel := parts[1]
	if filepath.IsAbs(rel) || strings.Contains(rel, "..") {
		return "", false // 防归档路径穿越
	}
	return rel, true
}
