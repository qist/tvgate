# 服务端（二进制）发布说明

> 命名与用法：与 `doc/STORE-RELEASE-NOTES.md`（Android 应用市场）配套；本文件按**最新一次服务端发布**维护，
> 每次发版替换正文与顶部版本表。三档文案分别对应 **GitHub Releases 一键摘要 / Release 正文 / 完整说明**。
> 本次为组播稳定性与兼容性更新：修复 Hub 关闭竞态与缓存引用问题，调整 `/udp/`、`/rtp/` 的 HEAD 行为，
> 并修复播放器 302 跳转后的代理组沿用。

## 本次发布

| 项 | 值 |
|---|---|
| 版本 | **v3.4.12** |
| 发布日期 | 2026-12-13 |
| 发布提交 | `chore(release): v3.4.12`，tag `v3.4.12` |
| 距上一版 | v3.4.11（2026-12-08，PHP 脚本兼容性补齐 / 仓库同步增强） |
| 平台 | Linux / Windows / macOS / Android 共 33 个平台包 |
| 资产 | `TVGate-<平台>-<架构>.zip` + 同名 `.dgst` + `.sig`，共 99 个 |
| Docker | `docker.io/juestnow/tvgate:v3.4.12`、`ghcr.io/qist/tvgate:v3.4.12`（同时打 `latest`） |

---

## 一、GitHub Release 标题 / 一句话摘要

```
v3.4.12 — 修复组播 Hub 关闭竞态，HEAD 探测不再启动接收
```

## 二、GitHub Releases 正文 · 精简版（用户可读）

```
### v3.4.12 更新内容
1. 组播 Hub 关闭竞态 — 最后一个客户端退出时不再等待自身；拆分 beginClose/finishClose，
   并发 Close/WaitClosed 幂等，清理完成后才返回；清理过程 panic 也会唤醒等待者
2. 关闭与发送协调 — 发送前检查客户端关闭状态，避免 send on closed channel；
   初始缓存/FCC 缓存发送失败时归还引用；IDR 分支、pending 链表、PAT/PMT 缓冲完整归还
3. FCC 缓存 — 读取改为深拷贝快照，ReadForSession 全程持频道锁，避免 ring 复用撕裂已读数据
4. HEAD 行为 — /udp/、/rtp/ 的 HEAD 在鉴权/地址校验后直接 200 + 直播响应头，
   不建 Hub、不开 socket、不入组、不等首包；HEAD 200 不再代表媒体可播，外部探活请改用 GET
5. 播放器 — 302 跳转沿用频道内联 proxy= / 已缓存代理组，SOCKS5 resolve: remote 不再在跳转后失效
6. 稳定性补强 — 空 Hub 回收增加 joining 计数，避免误关正在入队的客户端；入队前取消也会回收空 Hub
7. 测试与 CI — 假 DNS 测试改用内核分配端口；新增 CI：build、vet、handler/stream 竞态测试、全量测试
8. 文档与依赖 — 补充 HEAD/fcc_cache_size/DNS 排障与 Linux 内核调优；x/sys 0.51.0、x/crypto 0.60.0

特别感谢 @amorphobia 提交 PR #193，提供完整的复现日志、回归测试与验证说明。
升级：下载对应平台压缩包解压覆盖后重启；Docker 用户重新拉取镜像；旧 config.yaml 可直接使用。
Android 用户：App（APK）已在 qist/tvgate-android 发布（v3.4.12，versionCode 20）：
https://github.com/qist/tvgate-android/releases/tag/v3.4.12
直接用二进制则下载 TVGate-android-*.zip。
```

## 三、完整版（用于发布公告 / 论坛 / 通知，用户可读）

```
## TVGate v3.4.12（2026-12-13）

本次重点修复组播 Hub 的生命周期与缓存引用问题，解决最后一个客户端退出后关闭无法完成、
偶发 send on closed channel、首包通知丢失等稳定性问题；同时调整 /udp/、/rtp/ 的 HEAD 行为，
并修复播放器 302 跳转后代理组未沿用的问题。配置格式向后兼容，可直接覆盖升级。

### 修复一：组播 Hub 关闭竞态

问题：
- 最后一个客户端退出时，run 循环同步调用 Close，而 Close 等待包含 run 自身的 WaitGroup，
  关闭永远无法完成，表现为换台/退出后频道无法重新打开、socket 不释放
- 初始缓存和部分 FCC 缓存发送未与客户端关闭协调，可能触发 send on closed channel
- 首包、关闭及请求取消的条件变量通知存在丢失窗口

修复：
- 拆分 beginClose（标记关闭、取消 ctx、唤醒等待者）与 finishClose（等待在途请求、
  清理客户端与 socket、等待后台 goroutine、回调 OnEmpty、关闭 closeDone）
- run 的退出路径改为由独立 goroutine 执行 finishClose，不再自己等自己
- 并发 Close / WaitClosed 幂等，closeDone 保证资源清理完成后才返回；
  finishClose 使用 defer 关闭 closeDone，清理 panic 时等待者也不会永久阻塞
- sendPacketsNonBlocking 与客户端关闭共用 client.mu，发送失败时归还当前及剩余 BufferRef
- 新增 joining 计数：回收空 Hub 前确认没有在途入队，避免误关刚加入的客户端；
  客户端在入队前取消时也会通知 run 兜底回收空 Hub

### 修复二：FCC 缓存与引用归还

- TsRingBuffer.ReadFrom 改为深拷贝快照，避免 ring 复用或换出后破坏已读数据
- ReadForSession 全程持频道锁，保护会话 ReadSeq；PAT/PMT 初始发送同样深拷贝
- IDR 分支无论 FCC 连接是否存在，都归还剩余链表引用并复位状态
- EnableFCC / cleanupFCC 使用 procMu 保护 PAT/PMT 缓冲；fccMcastPending 与客户端关闭统一清理
- 管理器替换旧 Hub 时先 WaitClosed 再创建新实例；OnEmpty 只移除自身，避免误删新实例

### 变更：HEAD 不再启动组播接收

/udp/ 与 /rtp/ 的 HEAD 请求在原有全局鉴权、地址及端口检查后，直接返回 200 与 GET 共用的
直播响应头，不创建 Hub、不打开 UDP socket、不加入组播、不等待首包。

兼容性说明：
- HEAD 200 仅表示元数据请求被接受，不再代表媒体可播；依赖旧 HEAD 行为判断出流是否就绪的
  外部客户端需要改用 GET
- IPv4 多播字面量按当前 GET 的支持范围校验；原生及带 zone 的 IPv6 字面量被拒绝
- 主机名只检查语法，不执行 DNS 查询；网卡、FCC 和实际出流可用性由 GET 验证
- 仓库内未发现依赖组播 HEAD 判断媒体就绪的客户端逻辑

### 修复三：播放器 302 跳转沿用代理组

- 解析脚本返回 302 后，跳转目标原先以空代理组重新匹配域名规则，匹配不到就直连，
  导致频道内联 proxy= 失效、SOCKS5 的 resolve: remote 在跳转后失效
- 现在跳转目标沿用入口的内联 proxy= / 已缓存代理组，目标域名继续由代理端解析
- 新增 SOCKS5 远端解析回归测试，确认 resolve: remote 时请求携带域名而不是本地解析后的 IP

### 测试与 CI

- 新增 handler / stream 回归测试：完整关闭、并发 Close/WaitClosed、缓存发送与退出、
  引用归还、首包及取消通知、管理器替换、HEAD 鉴权顺序与无副作用
- 新增 FCC 缓存与 Hub 生命周期回归测试，覆盖 ring 复用、并发会话读取、IDR 分支等
- 假 DNS 测试改用内核分配端口，避免固定 15353 在 WSL/宿主占用时必然失败
- 新增 GitHub Actions：go build、go vet、handler/stream 竞态测试、全量测试

### 文档与依赖

- doc/MULTICAST.md：补充 HEAD 行为说明，修正 fcc_cache_size 单位为 TS 包数（默认 16384，约 3MB）
- doc/DNS.md：补充 127.0.0.1:53 解析失败排障，说明 IP 订阅源仍可能返回域名播放地址
- doc/99-tvgate-sysctl.txt：新增 Linux 内核参数调优（CentOS 7 / 16GB / 数万并发）
- golang.org/x/sys 升级至 0.51.0，golang.org/x/crypto 升级至 0.60.0

### 兼容性与升级

- 配置文件向后兼容：旧 config.yaml 可直接使用，本次无新增必填字段
- HEAD 语义变化是本次唯一的外部行为变更，详见上文；普通 GET 播放不受影响
- 二进制：下载对应平台压缩包，解压覆盖后重启服务（systemd：systemctl restart tvgate）
- Docker：docker pull juestnow/tvgate:v3.4.12（或 ghcr.io/qist/tvgate:v3.4.12），重建容器
- Android App（APK）：qist/tvgate-android 的 v3.4.12 已发布（versionCode 20，内嵌同版本服务端）
- Android 二进制：Releases 页 TVGate-android-arm64-v8a.zip / TVGate-android-arm32-v7a.zip

### 发布校验

- 每个压缩包附 .dgst 校验文件（MD5/SHA1/SHA256/SHA512），下载后可比对
- 版本核对：./TVGate-linux-64 -version → v3.4.12
- 完整改动清单：doc/CHANGELOG.md

### 致谢

感谢 @amorphobia（Xuesong）提交 PR #193「fix: 修复组播 Hub 关闭竞态并避免 HEAD 启动接收」，
以及完整的现场日志、回归测试和跨平台验证说明；本版组播稳定性修复的主要工作来自该 PR。
感谢 Dependabot 提交的依赖升级 PR #191、#192。
```

---

## 四、下载与升级（发布核对用）

| 部署方式 | 获取方式 | 升级步骤 |
|---|---|---|
| 裸机二进制 | Releases 页 `TVGate-<平台>-<架构>.zip` | 解压覆盖 → 重启服务（`systemctl restart tvgate`） |
| Docker | `juestnow/tvgate:v3.4.12` / `ghcr.io/qist/tvgate:v3.4.12` | 拉取新镜像 → 重建容器（config 挂载不变） |
| Android 二进制 | Releases 页 `TVGate-android-{arm64-v8a,arm32-v7a}.zip` | 解压覆盖二进制后重启 |
| Android App | `qist/tvgate-android` 的 v3.4.12 Release（`TVGate-v3.4.12-{arm64,arm,x86_64}.apk`） | 覆盖安装，或 App 内在线更新 |
| 源码 | tag `v3.4.12` | `make linux-64`（自动构建 Web UI） |

## 五、发布核对清单（v3.4.12）

- [x] PR #193 已合并，后续修复 `cf5f0aa`、`6c4419f` 已在 main
- [x] 本地验证：`go build ./...`、`go vet ./...`、`go test ./...` 通过
- [x] 本地验证：`go test -race -count=5 ./handler ./stream` 通过
- [x] CI 已通过（`.github/workflows/ci.yml`）
- [x] tag `v3.4.12` 已推送，33 平台包 + 33 `.dgst` + 33 `.sig` 共 99 个资产上传完成
- [x] Docker 镜像：`juestnow/tvgate:v3.4.12` / `ghcr.io/qist/tvgate:v3.4.12` 已推送，`latest` 随 tag 更新
- [x] Android 二进制：`android-arm64-v8a` / `android-arm32-v7a` 构建成功并上传
- [x] Android APK：`tvgate-android` 仓库 v3.4.12 已发布（arm64 / arm / x86_64，versionCode 20，已签名）
- [x] GitHub Release 标题与正文已填写（取自「一」「二」精简版）
- [x] 发布后抽查：Release 二进制（linux-64 包解压）实测 `-version` 输出 v3.4.12；
      `.dgst` 中 SHA2-256 与本地 `sha256sum` 一致（75192c4d…2386）
- [x] Docker manifest 核验：Docker Hub / GHCR 的 `v3.4.12` 多架构索引均可读取
- [x] 本地归档：`download/TVGate-3.4.12.7z`（22 平台，80M）、`download/tvgate-android-3.4.12.zip`
      （3 APK，38M），均已通过完整性校验

## 六、致谢

感谢 **@amorphobia（Xuesong）** 提交 PR #193
[`fix: 修复组播 Hub 关闭竞态并避免 HEAD 启动接收`](https://github.com/qist/tvgate/pull/193)，
并提供了完整的现场日志、回归测试与跨平台验证说明。本版组播稳定性修复的主要工作来自该 PR。

感谢 Dependabot 提交的依赖升级 PR #191、#192。
