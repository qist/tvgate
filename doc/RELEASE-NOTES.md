# 服务端（二进制）发布说明

> 命名与用法：与 `doc/STORE-RELEASE-NOTES.md`（Android 应用市场）配套；本文件按**最新一次服务端发布**维护，
> 每次发版替换正文与顶部版本表。
> 本次为 H5 播放器对外接口与 EPG 稳定性更新：新增对外台标与 XMLTV EPG 接口（多来源合并回退）、
> 修复 cron 越界启动 panic 与 EPG 大源超时丢源，并同步备份中心/仓库同步增强与许可证回退 MPL-2.0。

## 本次发布

| 项 | 值 |
|---|---|
| 版本 | **v3.5.0** |
| 发布日期 | 2026-12-31 |
| 发布提交 | `chore(release): v3.5.0`，tag `v3.5.0` |
| 距上一版 | v3.4.12（2026-12-13，组播 Hub 关闭竞态 / HEAD 行为修复） |
| 平台 | Linux / Windows / macOS / Android 共 33 个平台包 |
| 资产 | `TVGate-<平台>-<架构>.zip` + 同名 `.dgst` + `.sig`，共 99 个 |
| Docker | `docker.io/juestnow/tvgate:v3.5.0`、`ghcr.io/qist/tvgate:v3.5.0`（同时打 `latest`） |

---

## 一、GitHub Release 标题 / 一句话摘要

```
v3.5.0 — 新增对外台标与 XMLTV EPG 接口，修复 cron 启动崩溃与 EPG 大源丢源
```

## 二、GitHub Releases 正文 · 精简版（用户可读）

```
### v3.5.0 更新内容
1. 对外台标接口 — /api/player/logo?ch= 与 /api/player/logo/<频道名>、/api/player/logos；
   本地台标直出、外链 302，多台标来源（TXT 内嵌 logo= 多行 / player.logo / player.logos）
   按序探测，缺失自动回退；支持 &format=json
2. XMLTV EPG 接口 — /api/player/epg.xml 与 epg.xml.gz，合并当前订阅频道与已加载
   多来源 XMLTV（同 start 去重、靠前来源优先），支持 ?ch= 单频道与 ?date= 过滤
3. EPG 拉取修复 — 多来源并发抓取、大源超时放宽至 3 分钟并记录失败日志，gzip 解压
   上限 128MB；修复 30s 超时导致大源被静默丢弃
4. 定时任务 — 修复 cron 日字段位表越界（31 日 / 启动 panic）
5. 备份中心与同步 — 备份目录支持 PHP 多目录与同步目标；delete=true 清理本地残留文件
6. 许可证 — 主体许可回退为 MPL-2.0，同步更新 README / THIRD-PARTY-NOTICES
7. 依赖升级与安全 — x/crypto、x/net、quic-go、gortsplib；govulncheck 未发现漏洞

升级：下载对应平台压缩包解压覆盖后重启；Docker 用户重新拉取镜像；旧 config.yaml 可直接使用。
Android 用户：二进制包下载 TVGate-android-*.zip；APK 随 qist/tvgate-android 同步版本发布。
```

## 三、完整版（用于发布公告 / 论坛 / 通知，用户可读）

```
## TVGate v3.5.0（2026-12-31）

本次为 H5 播放器对外接口、EPG 稳定性与后台易用性更新，配置格式向后兼容，可直接覆盖升级。

### 新增：对外台标接口（多来源合并）
- /api/player/logo?ch=<频道名或 tvg-id>（支持 name/id/tvg-id/key 参数，&format=json 返回 JSON）
- /api/player/logo/<频道名> 路径式别名；/api/player/logos 批量清单
- 解析优先级：频道自身 tvg-logo → 本地 logo_dir → 多台标模板（订阅 TXT 的 logo= 多行优先，
  配置 player.logo 多值 / player.logos 追加）；当前来源 404/410 自动回退下一个，403/5xx
  作为兜底保留；本地台标直出图片，外链 302 跳转
- 模板支持 {name} / {id} 占位符；按源站实际地址书写（常见带 .png）

### 新增：XMLTV EPG 接口
- /api/player/epg.xml 与 /api/player/epg.xml.gz：输出标准 XMLTV
- 完整导出：以当前订阅频道为骨架匹配已加载 XMLTV 多来源（同一 start 去重，靠前来源优先），
  补入未被订阅覆盖的频道；带 2 分钟缓存，不在请求路径批量请求模板源
- 单频道导出：?ch=/name= 走模板源 + XMLTV 互补查询；?date=YYYYMMDD 可限定日期

### 修复：EPG 拉取与定时任务
- EPG 多来源并发拉取；单源超时由 30s 放宽到 3 分钟并输出读取/超大/解压失败日志；
  gzip 解压后限制 128MB，避免慢源被静默丢弃与解压炸弹
- 定时任务 cron 日字段位表 31→32 并补边界保护，修复每月 31 日/启动时 panic

### 其它改进
- 备份中心新增 /api/backup/roots，聚合 docroot、php.allowed_roots 与同步目标目录
- 仓库同步 delete=true 时清理本地未跟踪残留（protect/exclude/隐藏文件/.bak 保留）
- 许可证主体回退为 MPL-2.0（MITNC 历史快照仍按当时许可授权）
- 依赖升级：x/crypto 0.62.0、x/net 0.65.0、quic-go 0.67.0、gortsplib v5 5.8.0

### 兼容性与升级
- 旧 config.yaml 可直接使用；新增接口沿用 global_auth 全局令牌校验
- 裸机二进制解压覆盖后重启；Docker 重新拉取 v3.5.0 镜像；Android 二进制包同名升级
```

## 四、下载与升级（发布核对用）

| 部署方式 | 获取方式 | 升级步骤 |
|---|---|---|
| 裸机二进制 | Releases 页 `TVGate-<平台>-<架构>.zip` | 解压覆盖 → 重启服务（`systemctl restart tvgate`） |
| Docker | `juestnow/tvgate:v3.5.0` / `ghcr.io/qist/tvgate:v3.5.0` | 拉取新镜像 → 重建容器（config 挂载不变） |
| Android 二进制 | Releases 页 `TVGate-android-{arm64-v8a,arm32-v7a}.zip` | 解压覆盖二进制后重启 |
| Android App | `qist/tvgate-android` 的 v3.5.0 Release | 覆盖安装，或 App 内在线更新 |
| 源码 | tag `v3.5.0` | `make linux-64`（自动构建 Web UI） |

## 五、发布核对清单（v3.5.0）

- [x] 全量测试、go vet、handler/stream/player 竞态测试通过
- [x] govulncheck 无已知漏洞；生产依赖 npm audit 无漏洞
- [x] 版本号 config/version 已更新为 v3.5.0
- [x] tag `v3.5.0` 已推送，33 平台包 + `.dgst` + `.sig` 共 99 个资产上传完成
- [x] Docker 镜像 `v3.5.0` / `latest` 已推送（Docker Hub + GHCR）
- [x] Android APK 已由 `tvgate-android` 仓库同步发布（v3.5.0，versionCode 21，arm64/arm/x86_64）
- [ ] 发布后抽查 linux-64 `-version` 输出 v3.5.0
