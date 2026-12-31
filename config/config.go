package config

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ConfigFilePath *string
	VersionFlag    *bool
	ServerCtx      context.Context
	Cancel         context.CancelFunc
	LogConfigMutex sync.Mutex
	Cfg            Config
	CfgMu          sync.RWMutex
	StartTime      time.Time // 程序启动时间
	initOnce       sync.Once
)

func init() {
	ConfigFilePath = flag.String("config", "config.yaml", "YAML配置文件路径")
	VersionFlag = flag.Bool("version", false, "显示程序版本")
	ServerCtx, Cancel = context.WithCancel(context.Background())
	StartTime = time.Now()
}

// Config 主配置结构
type Config struct {
	Server struct {
		Port         int       `yaml:"port"`           // 旧端口
		HTTPPort     int       `yaml:"http_port"`      // HTTP 可配置端口
		CertFile     string    `yaml:"certfile"`       // TLS证书文件
		KeyFile      string    `yaml:"keyfile"`        // TLS私钥文件
		SSLProtocols string    `yaml:"ssl_protocols"`  // 支持的TLS协议版本
		SSLCiphers   string    `yaml:"ssl_ciphers"`    // 支持的TLS加密算法
		SSLECDHCurve string    `yaml:"ssl_ecdh_curve"` // 支持的TLS曲线
		TLS          TLSConfig `yaml:"tls"`            // TLS 配置
		HTTPToHTTPS  bool      `yaml:"http_to_https"`  // HTTP 跳转 HTTPS
	} `yaml:"server"`

	Multicast MulticastConfig `yaml:"multicast"` // 组播配置
	TS        TSConfig        `yaml:"ts"`        // TS 缓存配置

	Log struct {
		Enabled    bool   `yaml:"enabled"`    // 启用日志
		File       string `yaml:"file"`       // 日志文件
		MaxSizeMB  int    `yaml:"maxsize"`    // 日志文件最大大小
		MaxBackups int    `yaml:"maxbackups"` // 最大备份数量
		MaxAgeDays int    `yaml:"maxage"`     // 最大保留天数
		Compress   bool   `yaml:"compress"`   // 启用压缩
	} `yaml:"log"`

	HTTP struct {
		Timeout               time.Duration `yaml:"timeout"`                 // 整体请求超时 (0 = 不限制)
		ConnectTimeout        time.Duration `yaml:"connect_timeout"`         // TCP连接超时
		KeepAlive             time.Duration `yaml:"keepalive"`               // TCP保活
		ResponseHeaderTimeout time.Duration `yaml:"response_header_timeout"` // 等响应头超时
		IdleConnTimeout       time.Duration `yaml:"idle_conn_timeout"`       // 空闲连接超时
		TLSHandshakeTimeout   time.Duration `yaml:"tls_handshake_timeout"`   // TLS握手超时
		ExpectContinueTimeout time.Duration `yaml:"expect_continue_timeout"` // 100-continue 超时

		MaxIdleConns        int   `yaml:"max_idle_conns"`          // 最大空闲连接数
		MaxIdleConnsPerHost int   `yaml:"max_idle_conns_per_host"` // 每个主机的最大空闲连接数
		MaxConnsPerHost     int   `yaml:"max_conns_per_host"`      // 每个主机的最大连接数
		DisableKeepAlives   *bool `yaml:"disable_keepalives"`      // 禁用keepalive
		InsecureSkipVerify  *bool `yaml:"insecure_skip_verify"`    // 是否跳过TLS验证
	} `yaml:"http"`

	Web struct {
		Enabled  bool   `yaml:"enabled"`  // 启用Web管理界面
		Username string `yaml:"username"` // Web管理用户名
		Password string `yaml:"password"` // Web管理密码
		Path     string `yaml:"path"`     // Web管理路径，默认为/web/
	} `yaml:"web"`

	// DNS配置
	DNS DNSConfig `yaml:"dns"`

	// GitHub 加速配置
	Github GithubConfig `yaml:"github"`

	// 仓库同步（支持多仓库，每个条目独立同步到各自 local_path）
	Sync []SyncConfig `yaml:"sync"`

	// 同步绝对 local_path 额外放行的根目录（如 /usr/share/nginx/html）。
	// 默认绝对路径沿用 PHP docroot 安全规则，/usr 等系统目录会被拒绝；
	// 管理员在此显式放行后允许写入其下目录（仍拒绝 /、/etc、/root 等硬禁区）。
	SyncAllowedRoots []string `yaml:"sync_allowed_roots"`

	// 定时任务（扁平列表，按 group 分组展示，Cron 表达式调度执行命令：系统 shell 或 php:// 内嵌 phpgo 脚本）
	Tasks []TaskConfig `yaml:"tasks"`

	// 全局认证配置
	GlobalAuth AuthConfig `yaml:"global_auth"`
	// 域名映射配置
	DomainMap []*DomainMapConfig `yaml:"domainmap"`

	ProxyGroups map[string]*ProxyGroupConfig `yaml:"proxygroups"` // 代理组配置
	JX          JXConfig                     `yaml:"jx"`          // 视频解析配置
	Reload      int                          `yaml:"reload"`      // 添加 Reload 字段

	// Publisher配置 - 修改为直接包含streams
	Publisher *PublisherConfig `yaml:"publisher"` // 推流配置

	// PHP 模块配置（纯 Go phpgo runtime，从磁盘读取脚本解释执行）
	PHP PHPConfig `yaml:"php"`

	// H5 播放器模块配置（订阅源 + 受控拉流）
	Player PlayerConfig `yaml:"player"`
}

type MulticastConfig struct {
	MulticastIfaces      []string      `yaml:"multicast_ifaces"`       // 多播网卡
	McastRejoinInterval  time.Duration `yaml:"mcast_rejoin_interval"`  // 多播重连间隔时间
	FccType              string        `yaml:"fcc_type"`               // FCC类型: telecom, huawei
	FccCacheSize         int           `yaml:"fcc_cache_size"`         // FCC 缓存 TS 包数，默认 16384
	FccListenPortMin     int           `yaml:"fcc_listen_port_min"`    // FCC监听端口范围最小值
	FccListenPortMax     int           `yaml:"fcc_listen_port_max"`    // FCC监听端口范围最大值
	UpstreamInterface    string        `yaml:"upstream_interface"`     // 默认上游接口
	UpstreamInterfaceFcc string        `yaml:"upstream_interface_fcc"` // FCC专用上游接口
}

type TSConfig struct {
	Enable    *bool         `yaml:"enable"`     // 是否启用 TS 缓存
	CacheSize int           `yaml:"cache_size"` // TS缓存大小，默认128MB
	CacheTTL  time.Duration `yaml:"cache_ttl"`  // TS缓存TTL，默认2分钟
}

// PHPConfig 表示纯 Go phpgo runtime 的配置
type PHPConfig struct {
	Enabled    bool     `yaml:"enabled"`     // 是否启用 PHP 模块
	Path       string   `yaml:"path"`        // 访问路径前缀，如 /php/（缺省 /php/）
	DocRoot    string   `yaml:"docroot"`     // PHP 脚本根目录，如 /www
	Index      []string `yaml:"index"`       // 目录索引文件列表，如 [index.php, index.html]
	WorkerMode bool     `yaml:"worker_mode"` // 是否启用 Worker 常驻模式
	Workers    int      `yaml:"workers"`     // Worker 进程数（worker_mode 为 true 时生效）
	// AllowedRoots 额外允许的目录（多目录）：
	//   - 代码文件管理器可直接浏览、编辑这些目录；
	//   - php docroot 内指向这些目录的软链接可被 PHP 服务（否则会被防 symlink 逃逸拒绝）。
	// 同样受 docroot 安全校验约束（禁止根目录/系统敏感目录）。
	AllowedRoots []string `yaml:"allowed_roots"`
}

// PlayerConfig 表示 H5 播放器的订阅源配置
type PlayerConfig struct {
	Enabled      bool   `yaml:"enabled"`      // 是否启用播放器模块
	Subscription string `yaml:"subscription"` // 订阅源：HTTP(S) URL，或本地路径（绝对路径 / file:// / php://相对docroot / docroot相对路径）；可指向文件或目录（目录递归收集 .txt/.m3u/.m3u8 合并解析）。支持换行/逗号/分号分隔的多个源（等价于 subscriptions，按序合并）
	// Subscriptions 多订阅源：追加在 Subscription 之后的 URL/本地路径/目录列表。
	// 与 Subscription 合并解析（先 Subscription，再本列表），同源去重；单个源失败只跳过该源。
	Subscriptions []string `yaml:"subscriptions,omitempty"`
	Epg           string   `yaml:"epg"` // 逗号TXT 订阅的 EPG 模板（含 {name}/{date} 占位符）；也可填固定 XMLTV URL（xml.gz，整份节目单按频道名匹配，gzip 自动识别）。支持换行/分号/逗号分隔的多个来源（同类型合并，见 Epgs）
	// Epgs 多 EPG 来源：追加在 Epg 之后，按序编号越靠前优先级越高。
	// 同类型来源（xml 全部 / template 全部）节目单合并；另一类型在首选无结果时补齐。
	Epgs           []string      `yaml:"epgs,omitempty"`
	Logo           string        `yaml:"logo"`            // 逗号TXT 订阅的台标模板（含 {name}/{id} 占位符），如 https://logo.<your-domain>/{name}.png（按源站地址写）；支持换行/分号/逗号分隔多个来源
	Logos          []string      `yaml:"logos,omitempty"` // 多台标来源：追加在 Logo 之后，对外台标接口按序探测，缺失自动回退下一个
	LogoDir        string        `yaml:"logo_dir"`        // 本地台标目录（如 /opt/TVLogo），频道 logo 用该目录下 <频道名>.png，经 /player/logo/ 服务
	UpdateInterval time.Duration `yaml:"update_interval"` // 订阅定时刷新间隔，默认 2h；整份 XMLTV EPG（epg 填固定 xml/xml.gz URL）的刷新与订阅共用同一时钟，每周期随 Reload 一起重拉
	UA             string        `yaml:"ua"`              // 默认 User-Agent；频道未指定 ua= 时请求上游使用（部分源限制浏览器 UA）
	// AndroidAutoplay 纯 YAML 标记位：安卓设备启动是否进入播放页。
	// 本端不含任何行为逻辑，由客户端 App（Java）读取该标记自行控制；
	// *bool 仅用于忠实保留显式 false 与未配置的区别。
	AndroidAutoplay *bool `yaml:"android_autoplay,omitempty"`
}

// PublisherConfig represents the publisher configuration structure
type PublisherConfig struct {
	Path string `yaml:"path"`
	// 注意：这里直接包含streams而不是嵌套在Streams字段中
	Streams map[string]*StreamItem `yaml:",inline,omitempty"`
}

// StreamItem represents a single stream configuration item
type StreamItem struct {
	BufferSize int        `yaml:"buffer_size,omitempty"`
	Protocol   string     `yaml:"protocol"`
	Enabled    bool       `yaml:"enabled"`
	StreamKey  StreamKey  `yaml:"streamkey,omitempty"`
	Stream     StreamData `yaml:"stream"`
}

// StreamKey represents the stream key configuration
type StreamKey struct {
	Type       string `yaml:"type"`                 // "random", "fixed" or "external"
	Value      string `yaml:"value,omitempty"`      // for fixed type
	Length     int    `yaml:"length,omitempty"`     // for random type
	Expiration string `yaml:"expiration,omitempty"` // 过期时间（支持字符串格式，如"24h"）
}

// FFmpegOptions represents flexible ffmpeg options configuration
type FFmpegOptions struct {
	GlobalArgs     []string       `yaml:"global_args,omitempty"`      // 全局参数
	InputPreArgs   []string       `yaml:"input_pre_args,omitempty"`   // 输入前参数
	InputPostArgs  []string       `yaml:"input_post_args,omitempty"`  // 输入后参数
	Filters        *FilterOptions `yaml:"filters,omitempty"`          // 滤镜配置
	VideoCodec     string         `yaml:"video_codec,omitempty"`      // 视频编码器
	AudioCodec     string         `yaml:"audio_codec,omitempty"`      // 音频编码器
	VideoBitrate   string         `yaml:"video_bitrate,omitempty"`    // 视频码率
	AudioBitrate   string         `yaml:"audio_bitrate,omitempty"`    // 音频码率
	Preset         string         `yaml:"preset,omitempty"`           // 编码预设
	CRF            int            `yaml:"crf,omitempty"`              // CRF值
	OutputFormat   string         `yaml:"output_format,omitempty"`    // 封装格式
	OutputPreArgs  []string       `yaml:"output_pre_args,omitempty"`  // 输出前参数
	OutputPostArgs []string       `yaml:"output_post_args,omitempty"` // 输出后参数
	CustomArgs     []string       `yaml:"custom_args,omitempty"`      // 自定义参数
	UserAgent      string         `yaml:"user_agent,omitempty"`       // User-Agent
	Headers        []string       `yaml:"headers,omitempty"`          // 自定义请求头
	StreamCopy     bool           `yaml:"stream_copy,omitempty"`      // 流复制模式（不重新编码）
	UseReFlag      bool           `yaml:"use_re_flag,omitempty"`      // 是否使用-re参数（以本地帧速率读取输入）
	PixFmt         string         `yaml:"pix_fmt,omitempty"`          // 像素格式，如 yuv420p
	GopSize        int            `yaml:"gop_size,omitempty"`         // GOP大小
}

// FilterOptions represents video and audio filter configurations
type FilterOptions struct {
	VideoFilters []string `yaml:"video_filters,omitempty"` // 视频滤镜链
	AudioFilters []string `yaml:"audio_filters,omitempty"` // 音频滤镜链
}

// StreamData represents stream source configuration
type StreamData struct {
	Source        SourceData    `yaml:"source"`
	LocalPlayUrls []PlayOutput  `yaml:"local_play_urls"` // flv hls
	Mode          string        `yaml:"mode"`            // "primary-backup" or "all"
	Receivers     ReceiversData `yaml:"receivers"`
}

// SourceData represents the source stream configuration
type SourceData struct {
	Type          string         `yaml:"type,omitempty"`
	URL           string         `yaml:"url"`
	BackupURL     string         `yaml:"backup_url,omitempty"`
	FFmpegOptions *FFmpegOptions `yaml:"ffmpeg_options,omitempty"` //独立推流参数
}

// PlayOutput represents play URLs for different protocols
type PlayOutput struct {
	Protocol            string         `yaml:"protocol"` // flv/hls/…
	Enabled             bool           `yaml:"enabled"`
	FlvFFmpegOptions    *FFmpegOptions `yaml:"flv_ffmpeg_options,omitempty"`
	HlsFFmpegOptions    *FFmpegOptions `yaml:"hls_ffmpeg_options,omitempty"`
	HlsSegmentDuration  int            `yaml:"hls_segment_duration,omitempty"`  // HLS片段时长（秒）
	HlsSegmentCount     int            `yaml:"hls_segment_count,omitempty"`     // 保留的HLS片段数量
	HlsPath             string         `yaml:"hls_path,omitempty"`              // HLS文件存储路径
	HlsEnablePlayback   bool           `yaml:"hls_enable_playback,omitempty"`   // 是否开启回放模式
	HlsRetentionDays    time.Duration  `yaml:"hls_retention_days,omitempty"`    // TS 文件保留天数
	TSFilenameTemplate  string         `yaml:"ts_filename_template,omitempty"`  // TS 文件名模板
	HlsDailyArchive     bool           `yaml:"hls_daily_archive,omitempty"`     // （兼容旧字段）每日归档开关
	HlsArchiveInterval  time.Duration  `yaml:"hls_archive_interval,omitempty"`  // 归档间隔（如 24h/12h/6h/1h）：非空即启用归档
	HlsArchiveRetention time.Duration  `yaml:"hls_archive_retention,omitempty"` // 归档 MP4 保留期：0/空 = 永久保留
	HlsArchivePath      string         `yaml:"hls_archive_path,omitempty"`      // 归档目录（默认 ./archive）
}

// PlayUrls represents play URLs for different protocols
type PlayUrls struct {
	Flv string `yaml:"flv,omitempty"`
	Hls string `yaml:"hls,omitempty"`
}

// ReceiversData represents either a primary-backup or all receiver configuration
type ReceiversData struct {
	Primary *ReceiverItem  `yaml:"primary,omitempty"`
	Backup  *ReceiverItem  `yaml:"backup,omitempty"`
	All     []ReceiverItem `yaml:"all,omitempty"`
}

// ReceiverItem represents a receiver configuration
type ReceiverItem struct {
	PushURL       string         `yaml:"push_url"`
	PlayUrls      PlayUrls       `yaml:"play_urls,omitempty"`
	FFmpegOptions *FFmpegOptions `yaml:"ffmpeg_options,omitempty"` //独立推流参数
}

// DNSConfig DNS配置
type DNSConfig struct {
	Servers  []string      `yaml:"servers"`   // DNS服务器列表
	Timeout  time.Duration `yaml:"timeout"`   // DNS查询超时时间
	MaxConns int           `yaml:"max_conns"` // 最大连接数
}

type TLSConfig struct {
	HTTPSPort int    `yaml:"https_port"`
	CertFile  string `yaml:"certfile"`
	KeyFile   string `yaml:"keyfile"`
	Protocols string `yaml:"ssl_protocols"`
	Ciphers   string `yaml:"ssl_ciphers"`
	ECDHCurve string `yaml:"ssl_ecdh_curve"`
	EnableH3  bool   `yaml:"enable_h3"` // 新增 HTTP/3 开关
}

// DomainMapConfig 域名映射配置结构
type DomainMapConfig struct {
	Name          string            `yaml:"name"`           // 配置名称
	Source        string            `yaml:"source"`         // 源域名
	Target        string            `yaml:"target"`         // 目标域名
	Protocol      string            `yaml:"protocol"`       // 协议 http/https
	Auth          AuthConfig        `yaml:"auth"`           // 动态/静态 token 配置
	ClientHeaders map[string]string `yaml:"client_headers"` // 前端请求使用
	ServerHeaders map[string]string `yaml:"server_headers"` // 后端请求使用
}

// GithubConfig GitHub 加速配置
type GithubConfig struct {
	Enabled    bool          `yaml:"enabled"`     // 是否启用
	URL        string        `yaml:"url"`         // 主加速地址
	BackupURLs []string      `yaml:"backup_urls"` // 备用加速地址
	Timeout    time.Duration `yaml:"timeout"`     // 请求超时时间
	Retry      int           `yaml:"retry"`       // 最大重试次数
}

// SyncConfig 仓库同步配置（将仓库内容单向同步到本地 docroot 下 local_path）
type SyncConfig struct {
	Name      string        `yaml:"name"` // 标识（用于日志与区分多仓库，可空）
	Enabled   bool          `yaml:"enabled"`
	Type      string        `yaml:"type"` // github | gitlab | gitee
	Host      string        `yaml:"host"` // 自建实例地址（如自建 GitLab https://git.内网 或 Gitee https://gitee.com）；空 = 平台默认
	Repo      string        `yaml:"repo"` // owner/repo（GitLab 可为 group/project）
	Branch    string        `yaml:"branch"`
	Token     string        `yaml:"token"`      // PAT（GitHub: ghp_xxx；GitLab: glpat_xxx；Gitee: 私人令牌），可留空仅用于公开仓库
	Interval  time.Duration `yaml:"interval"`   // 轮询间隔（最小 10s）
	RepoPath  string        `yaml:"repo_path"`  // 仓库内源子目录（"." = 仓库根）
	LocalPath string        `yaml:"local_path"` // 本地目标：相对路径以 php docroot 为锚点（"." = docroot 根，"tvbox" = docroot/tvbox）；绝对路径直接使用（如 /opt/nginx/conf/waf），需通过与 docroot 相同的安全校验
	OnlyPHP   bool          `yaml:"only_php"`   // 是否只同步 PHP 文件（tvbox 混合内容默认 false 全量）
	Backup    *bool         `yaml:"backup"`     // 覆盖/删除前备份为 .bak.<时间戳>（默认 true）
	Delete    *bool         `yaml:"delete"`     // 远端已删除的文件本地是否也删除（默认 false 保留）；true 时按镜像清理未跟踪残留（protect/exclude 保护）
	Protect   []string      `yaml:"protect"`    // 本地保护清单（相对 local_path，支持目录前缀），永不覆盖/删除
	Exclude   []string      `yaml:"exclude"`    // 同步排除清单（相对仓库/local_path，支持目录前缀与 * ? 通配符），命中项不下载/不覆盖/不删除
	Timeout   time.Duration `yaml:"timeout"`    // 单次 API/下载请求超时
}

// TaskConfig 定时任务条目（类似 Linux crontab，Cron 表达式触发执行命令：系统 shell 或 php:// 内嵌 phpgo 脚本）
type TaskConfig struct {
	Name    string        `yaml:"name"`    // 任务名称（标识用途）
	Enabled bool          `yaml:"enabled"` // 是否启用
	Group   string        `yaml:"group"`   // 分组（仅用于前端列表分类展示，扁平结构）
	Cron    string        `yaml:"cron"`    // Cron 表达式（标准 5 段：分 时 日 月 周）
	Command string        `yaml:"command"` // 要执行的命令：系统 shell 命令，或 php://xxx.php（内嵌 phpgo 执行 docroot 脚本）
	Timeout time.Duration `yaml:"timeout"` // 单次执行超时（0 = 不限）
	Notes   string        `yaml:"notes"`   // 备注（可选，仅展示说明）
}

// AuthConfig 授权 token 配置
type AuthConfig struct {
	TokensEnabled  bool         `yaml:"tokens_enabled"`   // 是否启用 token
	TokenParamName string       `yaml:"token_param_name"` // token 参数名
	DynamicTokens  DynamicToken `yaml:"dynamic_tokens"`   // 动态 token 配置
	StaticTokens   StaticToken  `yaml:"static_tokens"`    // 静态 token 列表
}

// DynamicTokenConfig 动态 token 配置
type DynamicToken struct {
	EnableDynamic bool          `yaml:"enable_dynamic"` // 是否启用动态 token
	DynamicTTL    time.Duration `yaml:"dynamic_ttl"`    // 动态 token 有效期，例如 1h
	Secret        string        `yaml:"secret"`         // AES key
	Salt          string        `yaml:"salt"`           // salt
}

// StaticToken 静态 token 配置
type StaticToken struct {
	Token        string        `yaml:"token"`         // token 值
	ExpireHours  time.Duration `yaml:"expire_hours"`  // 例如 30s, 24h
	EnableStatic bool          `yaml:"enable_static"` // 是否启用静态 token
}
type JXConfig struct {
	Path      string                          `yaml:"path"`       // 视频解析路径
	DefaultID string                          `yaml:"default_id"` // 默认视频ID
	APIGroups map[string]*VideoAPIGroupConfig `yaml:"api_groups"` // 视频API组配置
}

// VideoAPIGroupConfig 视频解析接口组配置
type VideoAPIGroupConfig struct {
	Endpoints     []string          `yaml:"endpoints"`      // API接口列表
	Timeout       time.Duration     `yaml:"timeout"`        // 请求超时
	QueryTemplate string            `yaml:"query_template"` // 查询模板
	Primary       bool              `yaml:"primary"`        // 主API标记
	Weight        int               `yaml:"weight"`         // 权重
	Fallback      bool              `yaml:"fallback"`       // 备用API标记
	MaxRetries    int               `yaml:"max_retries"`    // 最大重试次数
	Filters       map[string]string `yaml:"filters"`        // 过滤条件
}

// ProxyGroupConfig 代理组配置
type ProxyGroupConfig struct {
	Proxies     []*ProxyConfig   `yaml:"proxies"`        // 代理服务器列表（pool 模式下可省略）
	Domains     []string         `yaml:"domains"`        // 域名和IP规则列表(包含IPv4和IPv6)
	IPv6        bool             `yaml:"ipv6"`           // IPv6 开关
	Interval    time.Duration    `yaml:"interval"`       // 检查间隔时间(秒)
	LoadBalance string           `yaml:"loadbalance"`    // 负载均衡方式
	MaxRetries  int              `yaml:"max_retries"`    // 最大重试次数
	RetryDelay  time.Duration    `yaml:"retry_delay"`    // 重试延迟(秒)
	MaxRT       time.Duration    `yaml:"max_rt"`         // 最大响应时间
	Resolve     string           `yaml:"resolve"`        // DNS 模式: remote(默认) / local
	ProbeUA     string           `yaml:"probe_ua"`       // 探测/测速用 User-Agent；为空回退 player.ua，再为空则不发送
	Pool        *ProxyPoolConfig `yaml:"pool,omitempty"` // 动态代理池（可选）
	Stats       *GroupStats      `yaml:"-"`              // 运行时统计信息
	GroupName   string           `yaml:"-"`              // 运行时组名（用于访问缓存按组清理）

	// activeProxies / poolNodes 是 pool 探测后的运行时节点，不参与 YAML 序列化。
	// 保护锁在 pool.go 中（包级），避免在可被复制的配置结构里直接放 mutex。
	activeProxies []*ProxyConfig
	poolNodes     []*ProxyConfig
}

// GroupStats 代理组运行时统计
type GroupStats struct {
	LastCheck       time.Time
	ProxyStats      map[string]*ProxyStats
	RoundRobinIndex int
	CurrentIndex    int // 可用于未来其他策略
	sync.RWMutex
}

// ProxyConfig 代理服务器配置
type ProxyConfig struct {
	Name     string            `yaml:"name"`     // 代理名称
	Type     string            `yaml:"type"`     // 代理类型 (http, https, socks5, socks4)
	Server   string            `yaml:"server"`   // 代理地址 (IP或域名)
	Port     int               `yaml:"port"`     // 代理端口
	UDP      bool              `yaml:"udp"`      // UDP支持 (仅socks5)
	Username string            `yaml:"username"` // 代理用户名 (可选)
	Password string            `yaml:"password"` // 代理密码 (可选)
	Headers  map[string]string `yaml:"headers"`  // 添加自定义headers支持
	Resolve  string            `yaml:"resolve"`  // DNS 模式: remote(默认) / local
}

// ProxyPoolConfig 动态代理池配置
type ProxyPoolConfig struct {
	Servers           []string      `yaml:"servers"`             // 网关列表: host:start-end / host:port / scheme://[user:pass@]host:start-end
	Protocol          string        `yaml:"protocol"`            // socks5 | http | https | socks4a | auto
	ProbeEnabled      *bool         `yaml:"probe_enabled"`       // 定时探测开关，默认 true
	ProbeInterval     time.Duration `yaml:"probe_interval"`      // 深度探测间隔（完整分片后段采样）
	ProbeFullInterval time.Duration `yaml:"probe_full_interval"` // 全端口扫描间隔（发现新端口）
	ProbeURL          string        `yaml:"probe_url"`           // 探测地址；为空则不做定时探测
	ProbeTimeout      time.Duration `yaml:"probe_timeout"`       // 单次探测超时
	ProbeRetries      int           `yaml:"probe_retries"`       // 单轮失败后的立即重试次数（0=不重试）
	ProbeConcurrency  int           `yaml:"probe_concurrency"`   // 并发探测数
	TopN              int           `yaml:"top_n"`               // 可用节点保留数量
	FailCooldown      time.Duration `yaml:"fail_cooldown"`       // 失败冷却时间
	MaxPorts          int           `yaml:"max_ports"`           // 端口段总端口上限
}

// ProxyStats 代理统计信息
type ProxyStats struct {
	LastCheck     time.Time     // 仅测速时更新
	LastUsed      time.Time     // 代理被用时更新；池探测据此跳过播放中的节点
	ResponseTime  time.Duration // 响应时间（首包/TTFB）
	Throughput    int64         // 探测采样吞吐（字节/秒）：播放中的节点为「可用 + 在用」估算
	Alive         bool          // 代理是否可用
	FailCount     int           // 测速失败次数
	CooldownUntil time.Time     // 冷却时间，防止频繁重试
	StatusCode    int           // 测试返回状态码（HTTP/自定义）
}

// 全局定义测速结果结构体
type TestResult struct {
	Proxy        ProxyConfig
	ResponseTime time.Duration
	Throughput   int64
	Err          error
	StatusCode   int
}

// 重定向缓存 (支持链式存储)
type RedirectChain struct {
	Chain     map[int]string
	ChainHead int
	LastUsed  time.Time
}

var RedirectCache = struct {
	sync.RWMutex
	Mapping map[string]*RedirectChain
}{}

func init() {
	RedirectCache.Mapping = make(map[string]*RedirectChain)
}

//go:embed favicon.ico
var FaviconFile []byte

type CachedGroup struct {
	Group    *ProxyGroupConfig
	LastUsed time.Time
}

var AccessCache = struct {
	sync.RWMutex
	Mapping map[string]*CachedGroup
}{}

func init() {
	AccessCache.Mapping = make(map[string]*CachedGroup)
}

var BufferPools = map[int]*sync.Pool{}

func init() {
	BufferPools = map[int]*sync.Pool{
		8 * 1024: {
			New: func() any { return make([]byte, 8*1024) },
		},
		16 * 1024: {
			New: func() any { return make([]byte, 16*1024) },
		},
		64 * 1024: {
			New: func() any { return make([]byte, 64*1024) },
		},
		128 * 1024: {
			New: func() any { return make([]byte, 128*1024) },
		},
		256 * 1024: {
			New: func() any { return make([]byte, 256*1024) },
		},
		512 * 1024: {
			New: func() any { return make([]byte, 512*1024) },
		},
	}
}

const DefaultDialTimeout = 15 * time.Second

var ErrBrokenPipe = errors.New("broken pipe")

func (c *Config) SetDefaults() {
	// HTTP 默认值
	if c.HTTP.Timeout == 0 {
		c.HTTP.Timeout = 0 // 不限制，适合长连接流
	}
	if c.HTTP.ConnectTimeout == 0 {
		c.HTTP.ConnectTimeout = 10 * time.Second
	}
	if c.HTTP.KeepAlive == 0 {
		c.HTTP.KeepAlive = 10 * time.Second
	}
	if c.HTTP.ResponseHeaderTimeout == 0 {
		c.HTTP.ResponseHeaderTimeout = 10 * time.Second
	}
	if c.HTTP.IdleConnTimeout == 0 {
		c.HTTP.IdleConnTimeout = 30 * time.Second
	}
	if c.HTTP.TLSHandshakeTimeout == 0 {
		c.HTTP.TLSHandshakeTimeout = 10 * time.Second
	}
	if c.HTTP.ExpectContinueTimeout == 0 {
		c.HTTP.ExpectContinueTimeout = 1 * time.Second
	}
	// 连接数默认值放宽：IPTV 网关常有大量并发观看同一源站，
	// 过小的 MaxConnsPerHost/MaxIdleConnsPerHost 会导致第 N 路流断开重连
	if c.HTTP.MaxIdleConns == 0 {
		c.HTTP.MaxIdleConns = 1000
	}
	if c.HTTP.MaxIdleConnsPerHost == 0 {
		c.HTTP.MaxIdleConnsPerHost = 32
	}
	if c.HTTP.MaxConnsPerHost == 0 {
		c.HTTP.MaxConnsPerHost = 64
	}
	if c.HTTP.DisableKeepAlives == nil {
		c.HTTP.DisableKeepAlives = ptr(false)
	}
	if c.HTTP.InsecureSkipVerify == nil {
		c.HTTP.InsecureSkipVerify = ptr(false)
	}
	// Multicast 默认值
	if c.Multicast.FccListenPortMin == 0 {
		c.Multicast.FccListenPortMin = 40000
	}
	if c.Multicast.FccListenPortMax == 0 {
		c.Multicast.FccListenPortMax = 40100
	}
	if c.Multicast.FccCacheSize <= 0 {
		c.Multicast.FccCacheSize = 16384
	}

	//TS 缓存开关
	if c.TS.Enable == nil {
		c.TS.Enable = ptr(false)
	}
	// TS缓存默认值
	if c.TS.CacheSize <= 0 {
		c.TS.CacheSize = 128 // 默认128MB
	}
	if c.TS.CacheTTL <= 0 {
		c.TS.CacheTTL = 2 * time.Minute // 默认2分钟
	}

	// DNS 默认值
	if c.DNS.Timeout == 0 {
		c.DNS.Timeout = 5 * time.Second
	}
	if c.DNS.MaxConns == 0 {
		c.DNS.MaxConns = 10
	}

	// 代理组 DNS / 代理池默认值
	for _, g := range c.ProxyGroups {
		if g == nil {
			continue
		}
		g.Resolve = normalizeResolve(g.Resolve)
		for _, p := range g.Proxies {
			if p != nil {
				if strings.TrimSpace(p.Resolve) == "" {
					p.Resolve = g.Resolve
				} else {
					p.Resolve = normalizeResolve(p.Resolve)
				}
			}
		}
		if g.Pool != nil {
			g.Pool.SetDefaults()
		}
	}

	// GitHub 默认值
	if c.Github.Timeout == 0 {
		c.Github.Timeout = 10 * time.Second
	}
	if c.Github.Retry == 0 {
		c.Github.Retry = 3
	}

	// 仓库同步默认值（每个仓库条目独立设置）
	for i := range c.Sync {
		if c.Sync[i].Type == "" {
			c.Sync[i].Type = "github"
		}
		if c.Sync[i].Branch == "" {
			c.Sync[i].Branch = "main"
		}
		if c.Sync[i].LocalPath == "" {
			c.Sync[i].LocalPath = "tvbox"
		}
		if c.Sync[i].Interval <= 0 {
			c.Sync[i].Interval = 60 * time.Second
		}
		if c.Sync[i].Interval < 10*time.Second {
			c.Sync[i].Interval = 10 * time.Second // 最小 10s
		}
		if c.Sync[i].Timeout <= 0 {
			c.Sync[i].Timeout = 15 * time.Second
		}
		if c.Sync[i].Backup == nil {
			c.Sync[i].Backup = ptr(true)
		}
		if c.Sync[i].Delete == nil {
			c.Sync[i].Delete = ptr(false)
		}
	}

	// PHP 模块默认值
	if c.PHP.Path == "" {
		c.PHP.Path = "/php/"
	}
	if c.PHP.DocRoot == "" {
		c.PHP.DocRoot = "www" // 默认相对路径（相对配置文件所在目录）
	}
	// 解析 ~ / ~/ 家目录写法与相对路径（基准为配置文件所在目录，跨平台一致），
	// 并归一化尾斜杠/多余分隔符：否则 docroot 带尾斜杠时，docroot+"/" 会拼成
	// "/apps/www//" 双斜杠，导致边界判断把正常脚本误判为越权（403/非法路径）。
	// 安全性校验（禁止根目录/系统目录）在 php.Init 与保存接口中执行：
	// SetDefaults 无错误返回值，不能在这里让程序启动失败。
	c.PHP.DocRoot = ResolveDocRoot(c.PHP.DocRoot)
	// 额外代码目录（多目录）：同样按配置文件目录解析并归一化，去掉空值与重复项
	if len(c.PHP.AllowedRoots) > 0 {
		seen := make(map[string]struct{}, len(c.PHP.AllowedRoots))
		roots := make([]string, 0, len(c.PHP.AllowedRoots))
		for _, raw := range c.PHP.AllowedRoots {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			p := ResolveDocRoot(raw)
			if p == "" {
				continue
			}
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
			roots = append(roots, p)
		}
		c.PHP.AllowedRoots = roots
	}
	if len(c.PHP.Index) == 0 {
		c.PHP.Index = []string{"index.php", "index.html"}
	}
	if c.PHP.Workers < 0 {
		c.PHP.Workers = 0
	}

	// H5 播放器默认值
	if c.Player.UpdateInterval <= 0 {
		c.Player.UpdateInterval = 2 * time.Hour
	}

	// 定时任务默认值（每条独立）
	for i := range c.Tasks {
		if c.Tasks[i].Cron == "" {
			c.Tasks[i].Cron = "0 0 * * *" // 默认每天 0 点
		}
		if c.Tasks[i].Timeout <= 0 {
			c.Tasks[i].Timeout = 0 // 0 = 不限制执行时长
		}
	}
}

// InitStartTime 初始化程序启动时间
func InitStartTime() {
	initOnce.Do(func() {
		StartTime = time.Now()
	})
}

func ptr[T any](v T) *T { return &v }

// expandHome 将 ~ 或 ~/ (~\\) 展开为用户家目录。
// 安卓 Termux、移动端环境进程 cwd 不可靠，用户常用 ~ 写路径。
func expandHome(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
