# 应用商店发布说明（Android App）

> 命名与用法：本文件按**最新一次商店提交**维护；每次发版替换正文并更新顶部版本号与日期。
> 各商店对更新说明（What's New / Release Notes）有字数上限，下面按长度分档给出可直接粘贴的版本。
> App 代码与 APK 构建在独立仓库 `qist/tvgate-android`，版本号与服务端对齐并内嵌同版本服务端。
> 配套：服务端二进制的发布说明见 [`doc/RELEASE-NOTES.md`](RELEASE-NOTES.md)。

## 本次提交

| 项 | 值 |
|---|---|
| 应用 | TVGate（Android） |
| 版本 | v3.4.12（versionName 与内嵌服务端一致） |
| versionCode | 以 `tvgate-android` 仓库实际值为准（需大于 v3.4.11 的 19） |
| 日期 | 2026-12-13 |
| 包名 | com.tvgate.app |
| 适配 | Android 5.0 (API 21) 及以上；arm64-v8a / armeabi-v7a / x86_64 |
| 产物 | TVGate-v3.4.12-arm64.apk、TVGate-v3.4.12-arm.apk、TVGate-v3.4.12-x86_64.apk（已签名） |

---

## 一、商店更新说明 · 精简版（≤ 500 字符，推荐）

```
【本次更新】
1. 内嵌服务端同步至 v3.4.12：修复组播 Hub 关闭竞态，减少换台/退出后无法播放
2. /udp/、/rtp/ 的 HEAD 探测不再启动组播接收；HEAD 200 仅代表元数据请求被接受
3. 播放器 302 跳转沿用频道代理组，SOCKS5 resolve: remote 在跳转后继续生效
4. 假 DNS 测试与 CI 补强；文档补充 HEAD/fcc_cache_size/DNS 排障
5. App 前端无改动，仅随内嵌服务端重新打包，覆盖安装即可升级
```

## 二、商店更新说明 · 标准版（≤ 800 字符）

```
【v3.4.12 更新内容】
1. 组播 Hub 稳定性 — 拆分 beginClose/finishClose，最后一个客户端退出时不再等待自身；
   并发 Close/WaitClosed 幂等；发送前检查客户端关闭状态，避免 send on closed channel
2. FCC 缓存 — 读取改为深拷贝快照并持频道锁，避免 ring 复用撕裂数据；引用归还补齐
3. HEAD 行为 — /udp/、/rtp/ 的 HEAD 在鉴权/地址校验后直接 200 + 直播响应头，不建 Hub、
   不开 socket、不入组、不等首包；HEAD 200 不再代表媒体可播，外部探活请改用 GET
4. 播放器 — 302 跳转沿用频道内联 proxy= / 已缓存代理组，修复 SOCKS5 resolve: remote
   在跳转后失效、目标域名被本地解析
5. 兼容性 — 配置格式向后兼容；旧 config.yaml 可直接使用
6. App 前端无改动 — 本次仅随内嵌服务端重新打包，覆盖安装即可升级
```

## 三、商店更新说明 · 详细版（无字数限制，用于官网 / 论坛 / Release Notes）

```
## v3.4.12（2026-12-13）

### 本次亮点
- 内嵌服务端同步至 v3.4.12：组播 Hub 关闭竞态与 FCC 缓存引用修复
- /udp/、/rtp/ 的 HEAD 探测不再启动接收；HEAD 200 不再代表媒体可播
- 播放器 302 跳转沿用频道代理组，SOCKS5 远端解析在跳转后继续生效
- App 前端无改动，覆盖安装即可升级

### 问题与修复
- 现象一：最后一个客户端退出后频道无法重新打开，或偶发 send on closed channel
  修复：拆分 beginClose/finishClose，run 不再等待自身；并发 Close 幂等；发送前检查关闭状态，
        失败时归还 BufferRef；空 Hub 回收增加 joining 计数
- 现象二：FCC 缓存偶发花屏/撕裂，或切换后引用未释放
  修复：ReadFrom 深拷贝快照，ReadForSession 持频道锁；PAT/PMT 初始发送深拷贝；
        IDR 分支、pending 链表、fccMcastPending 引用完整归还
- 现象三：/udp/、/rtp/ 的 HEAD 会创建 Hub、开 socket、入组并等待首包
  修复：HEAD 在鉴权/地址校验后直接返回 200 + 直播响应头，不产生副作用；
        HEAD 200 仅代表元数据请求被接受，媒体可用性请用 GET 验证
- 现象四：解析脚本 302 后代理组未沿用，SOCKS5 resolve: remote 失效
  修复：302 跳转目标沿用频道内联 proxy= / 已缓存代理组，目标域名继续由代理端解析

### 说明
- 支持 Android 5.0 及以上；arm64-v8a / armeabi-v7a / x86_64
- 内嵌服务端同步至 v3.4.12（覆盖安装即可升级，versionCode 以 tvgate-android 仓库为准）
- 配置格式向后兼容，旧 config.yaml 可直接使用
- 完整改动见 doc/CHANGELOG.md（Android 与 服务端 两段）
```

---

## 四、关键词（用于商店搜索优化，按需填写）

- 中文：网关、代理、内网穿透、直播、电视、播放器、IPTV、组播、家庭影院、机顶盒
- 英文：gateway, proxy, live tv, player, streaming, multicast, set-top box

## 五、敏感权限说明（如商店审核问询时使用）

| 权限 | 用途 |
|---|---|
| 网络访问 / 前台服务 | 在本机启动网关与播放服务，供局域网内设备访问 |
| 开机自启 | 设备（机顶盒/电视）重启后自动恢复服务，达到"开机即用" |
