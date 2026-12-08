# 服务端（二进制）发布说明

> 命名与用法：与 `doc/STORE-RELEASE-NOTES.md`（Android 应用市场）配套；本文件按**最新一次服务端发布**维护，
> 每次发版替换正文与顶部版本表。三档文案分别对应 **GitHub Releases 一键摘要 / Release 正文 / 完整说明**。
> 本次为兼容性与功能更新：纯 Go PHP 脚本兼容性大幅补齐，仓库同步新增手动触发、排除清单与绝对路径目标。

## 本次发布

| 项 | 值 |
|---|---|
| 版本 | **v3.4.11** |
| 发布日期 | 2026-12-08 |
| 发布提交 | `chore(release): v3.4.11`，tag `v3.4.11` |
| 距上一版 | v3.4.10（2026-11-22，后台列表删空可保存） |
| 平台 | Linux / Windows / macOS / Android 共 33 个平台包 |
| 资产 | `TVGate-<平台>-<架构>.zip` + 同名 `.dgst`（MD5/SHA1/SHA256/SHA512），共 66 个（另附可选 `.sig`） |
| Docker | `docker.io/juestnow/tvgate:v3.4.11`、`ghcr.io/qist/tvgate:v3.4.11`（同时打 `latest`） |

---

## 一、GitHub Release 标题 / 一句话摘要

```
v3.4.11 — PHP 脚本兼容性补齐，仓库同步支持手动触发、排除清单与绝对路径
```

## 二、GitHub Releases 正文 · 精简版（用户可读）

```
### v3.4.11 更新内容
1. PHP 脚本兼容性补齐 — 表达式内后缀 ++/--、嵌套下标赋值、by-ref 数组写回；取流脚本
   while 循环不再永不退出；curl_multi_getcontent 带头块返回；exit() 先求值再退出；
   新增 des-ede / des-ede3 的 CBC/ECB；urlencode / rawurlencode / http_build_query
   按 PHP 字节规则编码，修复签名双重编码导致的鉴权失败
2. PHP 语法与路径变量 — header() 支持 replace 与状态码（301/302）；DateTime::createFromFormat
   支持 @时间戳/时区/setTimezone；str_replace 支持数组；数组函数支持闭包回调与 <=>；
   SCRIPT_NAME / PHP_SELF / REQUEST_URI 剥掉内部 /php/ 前缀；反代自动识别 HTTPS
3. 仓库同步可手动触发 — 每个仓库新增「立即同步」按钮，按已保存配置跑一次，与定时循环
   串行执行不会打架
4. 排除清单 — sync[].exclude 支持目录前缀与 * ? 通配符，命中项不下载、不覆盖、不删除
5. 绝对路径目标 — local_path 可用 /opt/nginx/conf/waf 这类路径；新增 sync_allowed_roots
   放行 /usr/share/nginx/html 等合法 web 根，系统硬禁区仍始终拒绝；Web 同步页可直接编辑
6. 路径安全加固 — 软链预检与写入归位校验、隐藏目录整体跳过、配置原子写回
7. 依赖升级 — quic-go 0.66.0、x/net 0.63.0、miekg/dns 1.1.74、gortsplib 5.7.1 等
8. 兼容性不变 — 旧 config.yaml 直接可用，新增字段均有默认值

升级：下载对应平台压缩包解压覆盖后重启；Docker 用户重新拉取镜像；旧配置文件可直接使用。
Android 用户：App（APK）由独立仓库 qist/tvgate-android 按同一版本号发布；直接用二进制则下载
TVGate-android-*.zip。
```

## 三、完整版（用于发布公告 / 论坛 / 通知，用户可读）

```
## TVGate v3.4.11（2026-12-08）

本次把纯 Go PHP 运行时的脚本兼容性补到可用水平：取流类脚本不再挂死，编码与加密结果
和原生 PHP 一致；仓库同步新增「立即同步」、排除清单与绝对路径目标，并顺带收紧路径
安全。配置格式向后兼容，可直接覆盖升级。

### 修复一：PHP 脚本卡死与结果不一致

问题：
- 取流脚本的 while 循环里用后缀 ++/--、嵌套下标赋值或 by-ref 数组自增时，计数不生效，
  循环永不退出，请求一直挂到超时
- curl_multi_getcontent 在 CURLOPT_HEADER 下只返回正文，取响应头的脚本判断失败
- exit(函数调用) 时参数内的输出会消失
- des-ede / des-ede3 未实现（wolive_live.php 等使用 des-ede-cbc 解密失败）
- urlencode / rawurlencode / http_build_query 与 PHP 字节规则不一致，签名被双重编码，
  对接接口一直鉴权失败

修复：
- 表达式内支持后缀 ++/--，补齐嵌套下标赋值/自增（含 by-ref 数组写回）
- curl_multi_getcontent 返回「响应头块 + 正文」；exit() 先求值参数再置退出标志
- 新增 des-ede / des-ede3 的 CBC/ECB 实现，密钥按 OpenSSL 语义归一化
- 四个编码函数对齐 PHP 字符集，修复签名鉴权

### 修复二：PHP 语法与路径变量

- header() 支持 replace 参数与第三个状态码参数（301/302）
- DateTime::createFromFormat 返回对象，支持 @时间戳、DateTimeZone、setTimezone
- str_replace / str_ireplace 支持数组 search/replace 与计数
- array_filter / array_map / usort / uasort / uksort 支持闭包回调；新增 <=> 运算符
- 字符串插值按 PHP 字节规则扫描标识符，不再因半个多字节字符产生乱码
- foreach 数字键与 array_keys 还原为 int
- SCRIPT_NAME / PHP_SELF / REQUEST_URI 与原生 PHP 一致（剥掉内部 /php/ 路由前缀）
- 反代到本机时 r.TLS 为空，按 X-Forwarded-Proto / CF-Visitor / Forwarded 识别 HTTPS，
  SERVER_PORT 与 HTTPS 变量随之正确

### 新增：仓库同步手动触发

- 每个仓库新增「立即同步」按钮，POST api/sync/run 按已保存配置触发一次
- 与定时循环共用互斥锁串行执行，不会与后台同步打架；校验 repo/branch 防止下标错位

### 新增：排除清单

- sync[].exclude 支持目录前缀与 * ? 通配符
- 命中文件/目录不下载、不覆盖、不删除，并从 manifest 移除（delete=true 时也不会误删）
- Web 同步页新增排除清单编辑区

### 新增：绝对路径与放行根目录

- local_path 支持绝对路径（如 /opt/nginx/conf/waf），不再是 docroot 相对路径专用
- 新增顶层 sync_allowed_roots：命中的路径跳过宽泛系统目录限制，便于 /usr/share/nginx/html
  这类 nginx 默认 web 根；/、/etc、/root、/proc、隐藏目录、配置/程序目录等硬禁区始终拒绝
- Web 同步页顶部可直接增删、独立保存放行根目录，热加载后生效

### 安全：路径与配置写入加固

- 创建前预检父目录软链，创建后解析真实路径
- 每个写入/删除文件再做符号链接归位校验，防止本地软链把内容带出同步目录
- 隐藏目录整体跳过，避免 .git 对象刷孤立文件日志
- 配置写回收口到受信路径封装，同目录 .tmp + rename 原子替换

### 依赖升级

- quic-go 0.65.0 → 0.66.0，golang.org/x/net 0.62.0 → 0.63.0
- miekg/dns 1.1.73 → 1.1.74，gortsplib/v5 5.7.0 → 5.7.1
- react-router 7.18.3 → 7.18.7，terser 5.51.2 → 5.51.4

### 兼容性与升级

- 配置文件向后兼容：旧 config.yaml 可直接使用，新增字段（sync[].exclude、
  sync_allowed_roots）均为可选
- 二进制：下载对应平台压缩包，解压覆盖后重启服务（systemd：systemctl restart tvgate）
- Docker：docker pull juestnow/tvgate:v3.4.11（或 ghcr.io/qist/tvgate:v3.4.11），重建容器
- Android App（APK）：独立仓库 qist/tvgate-android 发布，版本号与服务端对齐，内嵌同版本服务端
- Android 二进制：Releases 页 TVGate-android-arm64-v8a.zip / TVGate-android-arm32-v7a.zip

### 发布校验

- 每个压缩包附 .dgst 校验文件（MD5/SHA1/SHA256/SHA512），下载后可比对
- 版本核对：./TVGate-linux-64 -version → v3.4.11
- 完整改动清单：doc/CHANGELOG.md
```

---

## 四、下载与升级（发布核对用）

| 部署方式 | 获取方式 | 升级步骤 |
|---|---|---|
| 裸机二进制 | Releases 页 `TVGate-<平台>-<架构>.zip` | 解压覆盖 → 重启服务（`systemctl restart tvgate`） |
| Docker | `juestnow/tvgate:v3.4.11` / `ghcr.io/qist/tvgate:v3.4.11` | 拉取新镜像 → 重建容器（config 挂载不变） |
| Android 二进制 | Releases 页 `TVGate-android-{arm64-v8a,arm32-v7a}.zip` | 解压覆盖二进制后重启 |
| Android App | 独立仓库 `qist/tvgate-android` 的 `TVGate-v3.4.11-{arm64,arm,x86_64}.apk` | 覆盖安装，或 App 内在线更新 |
| 源码 | tag `v3.4.11` | `make linux-64`（自动构建 Web UI） |

## 五、发布核对清单（v3.4.11 已完成项）

- [x] 服务端 Release：tag `v3.4.11` 已推送，33 平台包 + 33 `.dgst` + 33 `.sig` 共 99 个资产上传完成
- [x] Docker 镜像：`juestnow/tvgate:v3.4.11` / `ghcr.io/qist/tvgate:v3.4.11` 已推送，`latest` 随 tag 更新
- [x] Android 二进制：`android-arm64-v8a` / `android-arm32-v7a` 构建成功并上传
- [x] Android APK：`tvgate-android` 仓库 v3.4.11 已发布（arm64 / arm / x86_64，内嵌同版本服务端，versionCode 19）
- [x] GitHub Release 标题与正文已填写（取自「一」「二」精简版）
- [x] 发布后抽查：Release 二进制（linux-64 包解压）实测 `-version` 输出 v3.4.11；
      `.dgst` 中 SHA2-256 与本地 `sha256sum` 一致（77de6b35…5216）
- [x] 本地归档：`download/TVGate-3.4.11.7z`（22 平台，80M）、`download/tvgate-android-3.4.11.zip`（3 APK，38M），均已通过完整性校验
