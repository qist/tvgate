# 应用商店发布说明（Android App）

> 命名与用法：本文件按**最新一次商店提交**维护；每次发版替换正文并更新顶部版本号与日期。
> 各商店对更新说明（What's New / Release Notes）有字数上限，下面按长度分档给出可直接粘贴的版本。
> App 代码与 APK 构建在独立仓库 `qist/tvgate-android`，版本号与服务端对齐并内嵌同版本服务端。
> 配套：服务端二进制的发布说明见 [`doc/RELEASE-NOTES.md`](RELEASE-NOTES.md)。

## 本次提交

| 项 | 值 |
|---|---|
| 应用 | TVGate（Android） |
| 版本 | v3.4.11（versionName 与内嵌服务端一致） |
| versionCode | 以 `tvgate-android` 仓库实际值为准（v3.4.11 为 19） |
| 日期 | 2026-12-08 |
| 包名 | com.tvgate.app |
| 适配 | Android 5.0 (API 21) 及以上；arm64-v8a / armeabi-v7a / x86_64 |
| 产物 | TVGate-v3.4.11-arm64.apk、TVGate-v3.4.11-arm.apk、TVGate-v3.4.11-x86_64.apk（已签名） |

---

## 一、商店更新说明 · 精简版（≤ 500 字符，推荐）

```
【本次更新】
1. 内嵌服务端同步至 v3.4.11：PHP 取流脚本不再卡死，加密/编码结果与原生 PHP 一致
2. 仓库同步新增「立即同步」按钮，可配置排除清单，支持绝对路径同步目标
3. 反代场景自动识别 HTTPS，PHP 脚本里的地址与端口不再拼错
4. 路径安全加固：软链预检、隐藏目录跳过、配置原子写回
5. App 前端无改动，仅随内嵌服务端重新打包，覆盖安装即可升级
```

## 二、商店更新说明 · 标准版（≤ 800 字符）

```
【v3.4.11 更新内容】
1. PHP 兼容性补齐 — 后缀 ++/--、嵌套下标赋值不再算错，取流脚本的 while 循环
   能正常退出；curl_multi_getcontent 带头块返回；des-ede/des-ede3 解密可用；
   urlencode/rawurlencode 对齐 PHP，签名鉴权不再因双重编码失败
2. PHP 语法 — header() 支持状态码（301/302），DateTime::createFromFormat 支持
   时间戳与时区，str_replace 支持数组，数组函数支持闭包回调
3. 仓库同步 — 新增「立即同步」按钮；sync[].exclude 排除清单（目录前缀 + 通配符）；
   local_path 支持绝对路径，新增 sync_allowed_roots 放行合法 web 根
4. 安全加固 — 软链逃逸校验、隐藏目录整体跳过、配置文件原子写回
5. App 前端无改动 — 本次仅随内嵌服务端重新打包，覆盖安装即可升级
```

## 三、商店更新说明 · 详细版（无字数限制，用于官网 / 论坛 / Release Notes）

```
## v3.4.11（2026-12-08）

### 本次亮点
- 内嵌服务端同步至 v3.4.11：PHP 脚本兼容性补齐、仓库同步支持手动触发与排除清单
- 反代场景自动识别 HTTPS，PHP 脚本拿到的地址/端口与浏览器一致
- App 前端无改动，覆盖安装即可升级

### 问题与修复
- 现象一：内置 PHP 脚本（取流、鉴权类）请求挂住不返回，或接口一直签名失败
  修复：后缀 ++/-- 与嵌套下标赋值生效，while 循环正常退出；urlencode/rawurlencode/
        http_build_query 对齐 PHP 字节规则；补齐 des-ede/des-ede3 加解密
- 现象二：脚本里 curl_multi 拿不到响应头，header() 重定向与状态码不生效
  修复：curl_multi_getcontent 在 CURLOPT_HEADER 下返回头块+正文；header() 支持
        replace 与状态码；DateTime::createFromFormat 支持 @时间戳与时区
- 现象三：同步到 /opt/nginx/conf/waf 这类目录得靠相对路径绕，个别文件不想同步
  修复：local_path 支持绝对路径 + sync_allowed_roots 放行；新增 exclude 排除清单
        与「立即同步」按钮

### 说明
- 支持 Android 5.0 及以上；arm64-v8a / armeabi-v7a / x86_64
- 内嵌服务端同步至 v3.4.11（覆盖安装即可升级，versionCode 以 tvgate-android 仓库为准）
- 配置格式向后兼容，旧 config.yaml 可直接使用（sync[].exclude、sync_allowed_roots 可选）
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
