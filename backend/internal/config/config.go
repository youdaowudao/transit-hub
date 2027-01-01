package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort      = "10621"
	defaultRedisURL  = "redis://127.0.0.1:6379/0"
	defaultPublicDir = "/app/public"
	// 升级、回滚脚本的 read_app_version 和新版本检查都按行首读这一行；
	// 不要改这一行的格式，否则已部署的旧版本收不到新版本提示。
	defaultAppVersion = "V3.3.29"
)

type Config struct {
	// 基础运行配置
	Port        string
	DatabaseURL string
	RedisURL    string
	CORSOrigins []string
	PublicDir   string // 前端静态文件目录，生产默认 /app/public
	// APIOnly 仅复用已经初始化的存储，禁止本实例执行启动初始化或后台任务。
	// 必须显式设置 TRANSITHUB_API_ONLY=1；正常运行默认关闭。
	APIOnly bool
	// Optional deployment-owned Caddy log sources and workspace grants.
	ReviewIdentityRoot string
	CaddySourcesJSON   string

	// 初始化管理员
	AdminEmail    string
	AdminPassword string

	// 抽奖模块本地调试开关。默认禁止访问回环和私网 Sub2API，避免公开嵌入接口被用于 SSRF；
	// 仅在受控的本地开发环境中临时开启。
	LotteryAllowPrivateSub2APITargets bool

	// 版本展示：后端白天每小时读一次 GitHub 上的版本号，只用于新版本提示。
	// 发布版本号由代码内置，不能由部署环境变量覆盖，避免部署用户随意修改后台展示版本。
	AppVersion string

	// 活动调价（group_rate_campaigns）默认值，仅作为创建活动时未填字段的兜底，不强制覆盖用户在页面上的选择。
	GroupRateCampaignNotifyEnabled     bool
	GroupRateCampaignDefaultNotifyBots []string
	GroupRateCampaignStartTemplate     string
	GroupRateCampaignEndTemplate       string
	GroupRateCampaignSchedulerInterval time.Duration

	// 工单图片附件本地存储目录：只存文件本身，metadata 落库；目录不存在时自动创建。
	TicketUploadDir string

	// SMTP 密码加密密钥：base64 编码的 32 字节 AES-256-GCM key，由 settings 模块解析和校验。
	// 应用启动时是可选项，缺失不影响启动；这里只原样读取环境变量原值，不做任何解析或校验。
	SMTPEncryptionKey string
	// 管理凭据使用独立可选密钥；不复用 SMTP 密钥、不自动生成文件。
	CredentialEncryptionKey string

	ProbeGlobalConcurrency int

	ChanshuiEnabled                 bool
	ChanshuiBinaryPath              string
	ChanshuiWebDir                  string
	ChanshuiDataDir                 string
	ChanshuiSystemdManager          string
	ChanshuiTestAllowPrivateTargets bool
}

func Load() Config {
	loadEnvFiles(
		envFile{path: "backend/.env"},
		envFile{path: ".env"},
	)

	return Config{
		Port:        envOrDefault("PORT", defaultPort),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		// 仪表盘 admin 会话与令牌刷新调度依赖 Redis。未显式配置时回退到本地默认地址，
		// 便于开发环境直接通过 docker-compose 中的 redis 服务连通。
		RedisURL:           envOrDefault("REDIS_URL", defaultRedisURL),
		CORSOrigins:        splitOrigins(os.Getenv("CORS_ORIGINS")),
		PublicDir:          envOrDefault("PUBLIC_DIR", defaultPublicDir),
		APIOnly:            os.Getenv("TRANSITHUB_API_ONLY") == "1",
		ReviewIdentityRoot: os.Getenv("TRANSITHUB_AI_REVIEW_IDENTITY_DIR"),
		CaddySourcesJSON:   os.Getenv("TRANSITHUB_CADDY_SOURCES_JSON"),

		AdminEmail:    os.Getenv("ADMIN_EMAIL"),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),

		LotteryAllowPrivateSub2APITargets: envOrDefault("LOTTERY_ALLOW_PRIVATE_SUB2API_TARGETS", "false") == "true",

		AppVersion: defaultAppVersion,

		GroupRateCampaignNotifyEnabled:     envOrDefault("GROUP_RATE_CAMPAIGN_NOTIFY_ENABLED", "false") == "true",
		GroupRateCampaignDefaultNotifyBots: splitOrigins(os.Getenv("GROUP_RATE_CAMPAIGN_DEFAULT_NOTIFY_BOT_IDS")),
		GroupRateCampaignStartTemplate:     os.Getenv("GROUP_RATE_CAMPAIGN_START_NOTIFY_TEMPLATE"),
		GroupRateCampaignEndTemplate:       os.Getenv("GROUP_RATE_CAMPAIGN_END_NOTIFY_TEMPLATE"),
		GroupRateCampaignSchedulerInterval: envDuration("GROUP_RATE_CAMPAIGN_SCHEDULER_INTERVAL", 60*time.Second),

		TicketUploadDir: envOrDefault("TICKET_UPLOAD_DIR", "data/ticket-uploads"),

		SMTPEncryptionKey:               os.Getenv("SMTP_ENCRYPTION_KEY"),
		CredentialEncryptionKey:         os.Getenv("CREDENTIAL_ENCRYPTION_KEY"),
		ProbeGlobalConcurrency:          envPositiveInt("TRANSITHUB_PROBE_GLOBAL_CONCURRENCY", 12),
		ChanshuiEnabled:                 true,
		ChanshuiBinaryPath:              os.Getenv("CHANSHUI_BINARY_PATH"),
		ChanshuiWebDir:                  os.Getenv("CHANSHUI_WEB_DIR"),
		ChanshuiDataDir:                 os.Getenv("CHANSHUI_DATA_DIR"),
		ChanshuiSystemdManager:          os.Getenv("CHANSHUI_SYSTEMD_MANAGER"),
		ChanshuiTestAllowPrivateTargets: os.Getenv("CHANSHUI_TEST_ALLOW_PRIVATE_TARGETS") == "true",
	}
}

type envFile struct {
	path         string
	overrideKeys map[string]struct{}
}

func loadEnvFiles(files ...envFile) {
	for _, envFile := range files {
		file, err := os.Open(envFile.path)
		if err != nil {
			continue
		}

		func() {
			defer file.Close()
			scanner := bufio.NewScanner(file)
			for scanner.Scan() {
				setEnvLine(scanner.Text(), envFile.overrideKeys)
			}
		}()
	}
}

func setEnvLine(line string, overrideKeys map[string]struct{}) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return
	}

	key, value, ok := strings.Cut(trimmed, "=")
	if !ok {
		return
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	_, shouldOverride := overrideKeys[key]
	if _, exists := os.LookupEnv(key); exists && !shouldOverride {
		return
	}
	os.Setenv(key, strings.Trim(strings.TrimSpace(value), `"'`))
}

func envOrDefault(key string, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	return value
}

// envDuration 解析形如 "60s"、"5m" 的环境变量；缺失或不合法时回退到 fallback，不中断启动。
func envDuration(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func splitOrigins(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		origin := strings.TrimSpace(part)
		if origin != "" {
			origins = append(origins, origin)
		}
	}
	return origins
}

func envPositiveInt(key string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}
