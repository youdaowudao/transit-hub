package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"transithub/backend/internal/config"
	"transithub/backend/internal/modules/admin_accounts"
	"transithub/backend/internal/modules/ai_call"
	"transithub/backend/internal/modules/auth"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/connection_health"
	"transithub/backend/internal/modules/dashboard"
	"transithub/backend/internal/modules/group_rate_campaigns"
	"transithub/backend/internal/modules/group_rates"
	"transithub/backend/internal/modules/health"
	"transithub/backend/internal/modules/leaderboard"
	"transithub/backend/internal/modules/lottery"
	"transithub/backend/internal/modules/mass_email"
	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/notifications"
	"transithub/backend/internal/modules/reports"
	"transithub/backend/internal/modules/sales"
	"transithub/backend/internal/modules/settings"
	"transithub/backend/internal/modules/signup_risk"
	"transithub/backend/internal/modules/system"
	"transithub/backend/internal/modules/tickets"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/modules/user_activity"
	"transithub/backend/internal/modules/users"
	"transithub/backend/internal/modules/vip"
	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/httpjson"
	"transithub/backend/internal/shared/secretbox"
)

const (
	apiPrefix              = "/api"
	upstreamRequestTimeout = 60 * time.Second
)

type Server struct {
	cfg                            config.Config
	mux                            *http.ServeMux
	allowed                        map[string]struct{}
	authService                    *auth.Service
	leaderboardFrameAncestorOrigin func(ctx context.Context, embedToken string) (string, bool)
	lotteryFrameAncestorOrigin     func(ctx context.Context, embedToken string) (string, bool)
	lotteryCancel                  context.CancelFunc
	lotteryWorker                  *lottery.Worker
	connectionHealthService        *connection_health.Service
	userActivityService            *user_activity.Service
	vipService                     *vip.Service
	reportsService                 *reports.Service
	mainAccountCheckSchedule       *my_sites.InventorySchedule
	mainAccountSyncSchedule        *my_sites.MainAccountSyncSchedule
	chanshuiService                *chanshui.Service
	aiCallService                  *ai_call.Service
	signupRiskService              *signup_risk.Service
	upstreamService                interface {
		StopSiteSyncRetries()
		ShutdownGroupCostSampling(context.Context) error
		ShutdownKeyUsage(context.Context) error
	}
}

func New(cfg config.Config, db *pgxpool.Pool, redisClient *redis.Client) *Server {
	credentialBox, err := secretbox.FromConfig(cfg.CredentialEncryptionKey)
	if err != nil {
		panic(err)
	}
	server := &Server{
		cfg:     cfg,
		mux:     http.NewServeMux(),
		allowed: makeAllowedOrigins(cfg.CORSOrigins),
	}

	health.RegisterRoutes(server.mux)
	authService := auth.NewService(auth.NewRepository(db))
	server.authService = authService
	runStorageStartup(cfg, authService.EnsureSchema)

	// 管理员初始化：数据库就绪后、注册路由前执行
	runStorageStartup(cfg, func(ctx context.Context) error {
		return authService.BootstrapAdmin(ctx, cfg.AdminEmail, cfg.AdminPassword)
	})

	auth.RegisterRoutes(server.mux, authService)
	users.RegisterRoutes(server.mux, users.NewService(users.NewRepository(db)))
	adminAccountsService := admin_accounts.NewService(admin_accounts.NewRepository(db))
	upstreamRepository := upstream.NewRepository(db, credentialBox)
	runStorageStartup(cfg, upstreamRepository.EnsureSchema)
	groupRatesService := group_rates.NewService(group_rates.NewRepository(db))
	runStorageStartup(cfg, groupRatesService.EnsureSchema)
	group_rates.RegisterRoutes(server.mux, groupRatesService, adminAccountsService)
	upstreamHTTPClient := &http.Client{Timeout: upstreamRequestTimeout}
	platformService := upstream.NewPlatformService(upstream.NewHTTPClient(upstreamHTTPClient))
	upstreamCache := upstream.NewRedisSiteCache(redisClient, credentialBox)
	upstreamService := upstream.NewService(platformService, upstreamRepository, groupRateSnapshotWriter{service: groupRatesService}, upstreamCache)
	server.upstreamService = upstreamService
	upstreamService.SetBackgroundTasksDisabled(cfg.APIOnly)
	upstreamService.SetAdminAccountResolver(adminAccountsService)
	upstream.RegisterRoutes(server.mux, upstreamService, adminAccountsService)
	mySitesService := my_sites.NewService(my_sites.NewRepository(db, credentialBox), platformService, upstreamService)
	runStorageStartup(cfg, mySitesService.EnsureSchema)
	upstreamService.SetSiteReferenceChecker(mySitesService)
	my_sites.RegisterRoutes(server.mux, mySitesService)
	mySitesService.SetAdminAccountResolver(adminAccountsService)

	// 工单模块：iframe 嵌入配置 + 工单/回复。公开 iframe 接口鉴权完全依赖 embedToken/Sub2API
	// token 换取的 embed session，与 TransitHub 登录态无关，因此不加入 protectedPath（见下方）。
	ticketsRepository := tickets.NewRepository(db)
	runStorageStartup(cfg, ticketsRepository.EnsureSchema)
	ticketsSub2APIClient := tickets.NewSub2APIClient(&http.Client{Timeout: upstreamRequestTimeout})
	ticketsSessions := tickets.NewEmbedSessionStore(redisClient)
	openAttachments := tickets.NewAttachmentStorage
	if cfg.APIOnly {
		openAttachments = tickets.OpenAttachmentStorage
	}
	ticketsStorage, err := openAttachments(cfg.TicketUploadDir)
	if err != nil {
		panic(err)
	}
	ticketsService := tickets.NewService(ticketsRepository, ticketsSessions, ticketsSub2APIClient, ticketsStorage)
	ticketsService.SetAdminAccountResolver(adminAccountsService)
	// Sub2API 用户资料弹窗按当前 workspace 的 admin 会话（mySitesService）实时查询用户详情/余额
	// 历史（platformService），复用已有的会话存储和刷新逻辑，不新增第二套 admin token 存储。
	ticketsService.SetAdminSessionProvider(mySitesService)
	ticketsService.SetSub2APIAdminClient(platformService)
	tickets.RegisterRoutes(server.mux, ticketsService)

	// 排行榜模块：后台接口复用当前 workspace 的 dashboard admin session；公开 embed 接口
	// 不进入 TransitHub 登录态，由独立 embed token + Sub2API viewer token 换取短期 Redis session。
	leaderboardRepository := leaderboard.NewRepository(db)
	leaderboardSessions := leaderboard.NewEmbedSessionStore(redisClient)
	leaderboardSub2APIClient := leaderboard.NewSub2APIClient(&http.Client{Timeout: upstreamRequestTimeout})
	leaderboardService := leaderboard.NewService(leaderboardRepository, leaderboardSessions, leaderboardSub2APIClient, platformService, mySitesService)
	leaderboardService.SetAdminAccountResolver(adminAccountsService)
	runStorageStartup(cfg, leaderboardService.EnsureSchema)
	server.leaderboardFrameAncestorOrigin = leaderboardService.FrameAncestorOrigin
	leaderboard.RegisterRoutes(server.mux, leaderboardService)

	lotteryRepository := lottery.NewRepository(db)
	lotterySessions := lottery.NewEmbedSessionStore(redisClient)
	if cfg.LotteryAllowPrivateSub2APITargets {
		log.Printf("[lottery] WARNING: private Sub2API targets are enabled for local debugging; do not enable this in production")
	}
	lotteryViewerClient := lottery.NewSub2APIViewerClientWithPrivateTargets(&http.Client{Timeout: upstreamRequestTimeout}, cfg.LotteryAllowPrivateSub2APITargets)
	lotteryRewardClient := lottery.NewRewardClientWithPrivateTargets(&http.Client{Timeout: upstreamRequestTimeout}, cfg.LotteryAllowPrivateSub2APITargets)
	lotteryService := lottery.NewService(lotteryRepository, lotterySessions, lotteryViewerClient, lotteryRewardClient, mySitesService)
	lotteryService.SetAdminAccountResolver(adminAccountsService)
	lotteryService.SetSubscriptionGroupProvider(platformService)
	lotteryService.SetAllowPrivateTargets(cfg.LotteryAllowPrivateSub2APITargets)
	runStorageStartup(cfg, lotteryService.EnsureSchema)
	server.lotteryFrameAncestorOrigin = lotteryService.FrameAncestorOrigin
	lottery.RegisterRoutes(server.mux, lotteryService)

	settingsService := settings.NewService(&http.Client{Timeout: upstreamRequestTimeout}, settings.NewRepository(db, credentialBox))
	settingsService.SetAdminAccountResolver(adminAccountsService)
	settingsService.SetDailyReportWritesDisabled(cfg.APIOnly)
	runStorageStartup(cfg, settingsService.EnsureSchema)
	// SMTP_ENCRYPTION_KEY 是可选项：空值不影响启动；显式配置了非法值（非 base64 或非 32 字节）
	// 必须尽早启动失败，避免运行时才发现加密能力不可用。抽成 configureSMTPEncryptionKey
	// 这个窄 seam，便于在不启动真实 DB/Redis 依赖的情况下单元测试这条组装路径。
	if _, err := configureSMTPEncryptionKey(settingsService, cfg.SMTPEncryptionKey); err != nil {
		panic(err)
	}

	// dashboard 指标表必须在 admin_accounts 之前完成 schema，
	// 因为 admin_accounts.EnsureSchema 的 legacy 迁移会 UPDATE dashboard 表。
	metricsRepo := dashboard.NewMetricsRepository(db)
	runStorageStartup(cfg, metricsRepo.EnsureSchema)

	dashboardSessionStore := dashboard.NewRepository(redisClient, credentialBox)
	credentialStores := startupCredentialStores{db: db, box: credentialBox, dashboard: dashboardSessionStore, sites: upstreamCache}
	// EnsureSchema itself assigns legacy ownership, so verify before its first possible rebind.
	// This read-only check also runs in APIOnly and with no configured encryption key.
	if err := credentialStores.Verify(); err != nil {
		panic(err)
	}

	// admin_accounts 最后执行 schema：此时所有业务表和 workspace 字段已存在，
	// legacy 迁移可以安全地 UPDATE 所有业务表的 admin_account_id。
	runStorageStartup(cfg, adminAccountsService.EnsureSchema)
	notificationsRepository := notifications.NewRepository(db)
	runStorageStartup(cfg, notificationsRepository.EnsureSchema)
	runStorageStartup(cfg, mySitesService.BackfillRateNotices)
	upstreamRepository.SetRateNoticeWriter(notificationsRepository)
	notificationService := notifications.NewService(notificationsRepository)
	mySitesService.SetCleanupNoticeWriter(notificationService)
	upstreamService.SetKeyFollower(mySitesService)
	notifications.RegisterRoutes(server.mux, notificationService)
	signupRiskService := signup_risk.NewService(notificationsRepository, mySitesService, platformService)
	server.signupRiskService = signupRiskService
	admin_accounts.RegisterRoutes(server.mux, adminAccountsService)

	// 注入机器人通知能力，供自动调价成功后发送通知。
	mySitesService.SetBotNotifier(settingsService)

	// 批量邮件模块只复用已保存的模板/SMTP 配置和当前 workspace 的 Sub2API admin 会话；
	// 创建批次时只解析收件人，真正 SMTP 发送由 Postgres-backed worker 异步执行。
	massEmailService := mass_email.NewService(
		mass_email.NewRepository(db),
		mySitesService,
		platformService,
		settingsService,
	)
	runStorageStartup(cfg, massEmailService.EnsureSchema)
	mass_email.RegisterRoutes(server.mux, massEmailService, adminAccountsService)
	massEmailWorker := mass_email.NewWorker(massEmailService)

	// 活动调价中心：批量修改 admin 自有分组倍率的独立模块，不复用/不污染 my_sites 的自动调价逻辑。
	// mySitesService 提供 admin 会话与分组倍率读写能力，groupRatesService 提供分组类型标签查询，
	// settingsService 提供机器人通知发送能力。
	campaignsService := group_rate_campaigns.NewService(
		group_rate_campaigns.NewRepository(db),
		mySitesService,
		settingsService,
		groupRatesService,
		group_rate_campaigns.Config{
			NotifyEnabledDefault: cfg.GroupRateCampaignNotifyEnabled,
			DefaultNotifyBotIDs:  cfg.GroupRateCampaignDefaultNotifyBots,
			StartTemplateDefault: cfg.GroupRateCampaignStartTemplate,
			EndTemplateDefault:   cfg.GroupRateCampaignEndTemplate,
			SchedulerInterval:    cfg.GroupRateCampaignSchedulerInterval,
		},
	)
	runStorageStartup(cfg, campaignsService.EnsureSchema)
	campaignsService.SetAdminAccountResolver(adminAccountsService)
	group_rate_campaigns.RegisterRoutes(server.mux, campaignsService, adminAccountsService)

	// 分组健康探活模块：数据源为 real_connections（通过 mySitesService 只读接口），
	// upstreamService 提供站点 base_url/平台类型查询，platformService 提供 new-api 远端降级/恢复能力。
	// 不新增手动配置的探活目标，也不改变 my_sites/upstream 现有数据语义。
	connHealthService := connection_health.NewServiceWithBackgroundTasks(
		connection_health.NewRepository(db),
		mySitesService,
		upstreamService,
		platformService,
		!cfg.APIOnly,
	)
	connHealthService.SetProbeGlobalConcurrency(cfg.ProbeGlobalConcurrency)
	connHealthService.SetNoticePublisher(notificationService)
	runStorageStartup(cfg, connHealthService.EnsureSchema)
	connHealthService.SetAdminAccountResolver(adminAccountsService)
	connHealthService.SetUpstreamSyncCoordinator(upstreamService)
	if !cfg.APIOnly {
		upstreamService.SetSiteLoginSuccessCallback(connHealthService.NotifySiteLoginSucceeded)
	}
	connHealthService.SetGroupCostReader(upstreamService)
	// 注入平台中性的分组/账号读取能力：admin 分组健康主列表用它拉取 admin 全量分组及
	// 分组下账号/渠道，叠加 real_connections 探活状态。platformService 已实现所需方法。
	connHealthService.SetPlatformGroupReader(platformService)
	mySitesService.SetConnectionRuntimeCleaner(connHealthService)
	mySitesService.SetGroupObservationReader(connHealthService)
	mySitesService.SetSafeAdminAccountDeletion(connHealthService)
	mySitesService.SetManagedAccountGroupChanger(connHealthService)
	mySitesService.SetManagedAccountCredentialChanger(connHealthService)
	connection_health.RegisterRoutes(server.mux, connHealthService)
	server.connectionHealthService = connHealthService
	server.chanshuiService = chanshui.NewService(cfg, adminAccountsService, connHealthService)
	server.chanshuiService.SetSessionAuthenticator(authService)
	server.chanshuiService.SetReportDB(db)
	chanshui.RegisterRoutes(server.mux, server.chanshuiService)
	server.aiCallService = ai_call.New(db, adminAccountsService, server.chanshuiService, cfg.ChanshuiEnabled && !cfg.APIOnly)
	server.aiCallService.SetUpstreamRead(db, mySitesService, platformService, upstreamService)
	server.aiCallService.SetCaddySources(cfg.CaddySourcesJSON)
	server.aiCallService.SetReviewIdentityRoot(cfg.ReviewIdentityRoot)
	server.aiCallService.SetGroupRateHistory(groupRatesService)
	ai_call.RegisterRoutes(server.mux, server.aiCallService)

	userActivityRepository := user_activity.NewRepository(db)
	runStorageStartup(cfg, userActivityRepository.EnsureSchema)
	userActivityService := user_activity.NewService(userActivityRepository, mySitesService, platformService, cfg.APIOnly)
	server.userActivityService = userActivityService
	user_activity.RegisterRoutes(server.mux, userActivityService)

	vipRepository := vip.NewRepository(db)
	runStorageStartup(cfg, vipRepository.EnsureSchema)
	vipService := vip.NewService(vipRepository, settingsService, cfg.APIOnly)
	server.vipService = vipService
	vip.RegisterRoutes(server.mux, vipService)

	salesRepository := sales.NewRepository(db)
	runStorageStartup(cfg, salesRepository.EnsureSchema)
	salesService := sales.NewService(salesRepository, cfg.APIOnly)
	sales.RegisterRoutes(server.mux, salesService)

	// 所有 workspace 表 schema 完成后再补 legacy 归属；随后才启动 restore、worker 和 scheduler，
	// 避免后台任务在旧行尚未补齐 workspace 时读取或写回数据。
	if err := credentialStores.Verify(); err != nil {
		panic(err)
	}
	runStorageStartup(cfg, adminAccountsService.AssignLegacyRows, credentialStores.Encrypt, upstreamService.RestoreSavedSites)
	if !cfg.APIOnly {
		if err := userActivityService.Start(); err != nil {
			panic(err)
		}
		vipService.Start()
		signupRiskService.Start(context.Background())
		massEmailWorker.Start(context.Background())
		campaignsService.StartScheduler(context.Background())
		lotteryCtx, lotteryCancel := context.WithCancel(context.Background())
		lotteryWorker := lottery.NewWorker(lotteryService)
		lotteryWorker.Start(lotteryCtx)
		lotteryService.StartScheduler(lotteryCtx)
		server.lotteryCancel = lotteryCancel
		server.lotteryWorker = lotteryWorker
		if err := connHealthService.StartQuestionAnswerScheduleCoordinator(context.Background()); err != nil {
			panic(err)
		}
		connHealthService.StartScheduler(context.Background())
		server.chanshuiService.StartMaintenance()
		server.aiCallService.Start()
	}

	// 策略设置变更时通知上游服务更新定时同步配置。
	applyRefreshConfig := func(userID, adminAccountID string, s settings.StrategySettings) {
		upstreamService.SetWorkspaceRefreshConfig(userID, adminAccountID, upstream.RefreshConfig{
			Enabled:  s.EnableRefreshInterval,
			Interval: time.Duration(s.RefreshInterval) * time.Second,
		})
	}
	if !cfg.APIOnly {
		settingsService.OnStrategyChanged = applyRefreshConfig
	}

	// 启动时恢复所有工作区的策略设置，按各自配置决定是否开启定时同步。
	if !cfg.APIOnly {
		if err := restoreWorkspaceRefreshConfigs(context.Background(), settingsService, upstreamService); err != nil {
			log.Printf("[settings] 恢复工作区刷新配置失败: %v", err)
		}
	}

	settings.RegisterRoutes(server.mux, settingsService)
	mainAccountCheckSchedule := my_sites.NewInventorySchedule(settingsService, mySitesService, redisClient)
	syncSchedule := my_sites.NewMainAccountSyncSchedule(settingsService, mySitesService, redisClient)
	settings.RegisterMainAccountSyncRoutes(server.mux, settingsService, syncSchedule)
	mainAccountCheckSchedule.SetSyncWatchdog(syncSchedule.CheckSyncSilence)
	settings.RegisterMainAccountCheckRoutes(server.mux, settingsService, mainAccountCheckSchedule)
	settings.RegisterNewAPIGroupRegistrationRoutes(server.mux, settingsService, mainAccountCheckSchedule)
	if !cfg.APIOnly {
		syncSchedule.Start()
		server.mainAccountSyncSchedule = syncSchedule
		mainAccountCheckSchedule.Start()
		server.mainAccountCheckSchedule = mainAccountCheckSchedule
	}

	// 仪表盘 admin 登录门禁：复用 sub2api 平台客户端（platformService），会话存于 Redis，
	// 并启动后台协程对临期令牌做自动刷新。
	dashboardService := dashboard.NewService(dashboardSessionStore, platformService)
	dashboardService.SetAdminAccountService(adminAccountsService)
	dashboardService.SetMySiteSync(mySitesService)
	adminAccountsService.SetWorkspaceCleanup(workspaceCleanup{
		dashboardSessions:       dashboardSessionStore,
		ticketSessions:          ticketsSessions,
		leaderboardSessions:     leaderboardSessions,
		lotterySessions:         lotterySessions,
		attachments:             ticketsStorage,
		upstreamSites:           upstreamService,
		questionAnswerSchedules: connHealthService,
	})
	if !cfg.APIOnly {
		adminAccountsService.StartCleanupWorker(context.Background(), time.Minute)
		dashboardService.StartRefresher(context.Background())
	}

	// 仪表盘指标服务：实时计算五项核心指标 + 历史趋势快照。
	// 复用 dashboard 的 Redis 会话存储与 sub2api 平台客户端，
	// 并复用 upstreamService 读取已同步的上游站点数据（无额外 API 调用）。
	metricsService := dashboard.NewMetricsService(dashboardSessionStore, platformService, upstreamService, metricsRepo, adminAccountsService)
	metricsService.SetMySiteSync(mySitesService)
	metricsService.SetRealConnectionReader(mySitesService)
	server.aiCallService.SetUpstreamProfit(metricsService)

	// 站点同步成功后检查余额预警和倍率变更，按配置发送通知。
	if !cfg.APIOnly {
		upstreamService.AfterSync = func(ctx context.Context, userID, adminAccountID, siteID, siteName string, oldMetrics, newMetrics upstream.Metrics, oldStatus, newStatus upstream.Status) {
			// 补查独立排队，不等待历史上游请求，也不依赖通知设置读取成功。
			go func() {
				if err := metricsService.RecoverSiteCostsAfterSync(ctx, userID, adminAccountID, siteID, oldMetrics, newMetrics, oldStatus, newStatus); err != nil {
					log.Printf("dashboard recovery failed user_id=%s workspace_id=%s site_id=%s err=%v", userID, adminAccountID, siteID, err)
				}
			}()
			runSiteSyncWorkspaceActions(ctx, settingsService, settingsService, upstreamService, upstreamRepository,
				mySitesService.ApplyAutoPricingAfterSync, userID, adminAccountID, siteID, siteName, oldMetrics, newMetrics)
		}

		metricsService.StartScheduler(context.Background())
	}
	dashboard.RegisterRoutes(server.mux, dashboardService, metricsService)
	reportsService := reports.NewService(reports.NewRepository(db), metricsRepo, salesService, settingsService, redisClient, cfg.APIOnly)
	server.reportsService = reportsService
	reports.RegisterRoutes(server.mux, reportsService)
	if !cfg.APIOnly {
		reportsService.Start()
	}

	// 系统信息 API：展示版本号及新版本提示，API-only 不启动后台检查。
	systemService := system.NewService(cfg)
	systemService.SetCredentialsVerified(credentialBox != nil)
	server.chanshuiService.SetMaintenanceGuard(systemService.StartOutsideMaintenance)
	if !cfg.APIOnly {
		systemService.StartUpdateCheck(context.Background())
	}
	system.RegisterRoutes(server.mux, systemService)

	return server
}

// runStorageStartup preserves the established default initialization order. An
// API-only instance must bind existing storage without DDL, bootstraps or restore.
func runStorageStartup(cfg config.Config, tasks ...func(context.Context) error) {
	if cfg.APIOnly {
		return
	}
	for _, task := range tasks {
		if err := task(context.Background()); err != nil {
			panic(err)
		}
	}
}

type workspaceStrategyProvider interface {
	ListStrategies(ctx context.Context) ([]settings.WorkspaceStrategy, error)
}

type workspaceRefreshConfigurator interface {
	SetWorkspaceRefreshConfig(userID, adminAccountID string, config upstream.RefreshConfig)
}

func restoreWorkspaceRefreshConfigs(ctx context.Context, provider workspaceStrategyProvider, refresher workspaceRefreshConfigurator) error {
	strategies, err := provider.ListStrategies(ctx)
	if err != nil {
		return err
	}
	for _, item := range strategies {
		refresher.SetWorkspaceRefreshConfig(item.UserID, item.AdminAccountID, upstream.RefreshConfig{
			Enabled:  item.Settings.EnableRefreshInterval,
			Interval: time.Duration(item.Settings.RefreshInterval) * time.Second,
		})
	}
	return nil
}

type groupRateSnapshotWriter struct {
	service *group_rates.Service
}

type dashboardSessionCleaner interface {
	Delete(ctx context.Context, userID string, adminAccountID string) error
}

type ticketEmbedSessionCleaner interface {
	DeleteWorkspace(ctx context.Context, userID string, adminAccountID string) error
}

type leaderboardEmbedSessionCleaner interface {
	DeleteWorkspace(ctx context.Context, userID string, adminAccountID string) error
}

type lotteryEmbedSessionCleaner interface {
	DeleteWorkspace(ctx context.Context, userID string, adminAccountID string) error
}

type attachmentCleaner interface {
	Delete(storagePath string) error
}

type upstreamSiteCleaner interface {
	CleanupDeletedWorkspaceSites(ctx context.Context, userID string, siteIDs []string) error
}

type questionAnswerScheduleWorkspaceCleaner interface {
	CleanupDeletedQuestionAnswerSchedules(context.Context, string, string) error
}

type workspaceCleanup struct {
	questionAnswerSchedules questionAnswerScheduleWorkspaceCleaner
	dashboardSessions       dashboardSessionCleaner
	ticketSessions          ticketEmbedSessionCleaner
	leaderboardSessions     leaderboardEmbedSessionCleaner
	lotterySessions         lotteryEmbedSessionCleaner
	attachments             attachmentCleaner
	upstreamSites           upstreamSiteCleaner
}

func (c workspaceCleanup) CleanupDeletedWorkspace(ctx context.Context, payload admin_accounts.WorkspaceCleanupPayload) error {
	var errs []error
	if c.questionAnswerSchedules != nil {
		if err := c.questionAnswerSchedules.CleanupDeletedQuestionAnswerSchedules(ctx, payload.UserID, payload.AdminAccountID); err != nil {
			errs = append(errs, fmt.Errorf("question answer schedule cleanup: %w", err))
		}
	}
	if c.dashboardSessions != nil {
		if err := c.dashboardSessions.Delete(ctx, payload.UserID, payload.AdminAccountID); err != nil {
			errs = append(errs, fmt.Errorf("dashboard session cleanup: %w", err))
		}
	}
	if c.ticketSessions != nil {
		if err := c.ticketSessions.DeleteWorkspace(ctx, payload.UserID, payload.AdminAccountID); err != nil {
			errs = append(errs, fmt.Errorf("ticket embed session cleanup: %w", err))
		}
	}
	if c.leaderboardSessions != nil {
		if err := c.leaderboardSessions.DeleteWorkspace(ctx, payload.UserID, payload.AdminAccountID); err != nil {
			errs = append(errs, fmt.Errorf("leaderboard embed session cleanup: %w", err))
		}
	}
	if c.lotterySessions != nil {
		if err := c.lotterySessions.DeleteWorkspace(ctx, payload.UserID, payload.AdminAccountID); err != nil {
			errs = append(errs, fmt.Errorf("lottery embed session cleanup: %w", err))
		}
	}
	if c.upstreamSites != nil {
		if err := c.upstreamSites.CleanupDeletedWorkspaceSites(ctx, payload.UserID, payload.UpstreamSiteIDs); err != nil {
			errs = append(errs, fmt.Errorf("upstream site cleanup: %w", err))
		}
	}
	if c.attachments != nil {
		for _, path := range payload.AttachmentStoragePaths {
			if strings.TrimSpace(path) == "" {
				continue
			}
			if err := c.attachments.Delete(path); err != nil {
				errs = append(errs, fmt.Errorf("ticket attachment cleanup %q: %w", path, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (w groupRateSnapshotWriter) SaveSiteSnapshot(ctx context.Context, userID string, adminAccountID string, siteID string, siteName string, sitePlatform upstream.Platform, groups []upstream.SnapshotGroup, lastSyncedAt int64, sourceRowVersion string, allowCleanup bool) error {
	snapshots := make([]group_rates.SnapshotGroup, 0, len(groups))
	for _, group := range groups {
		snapshots = append(snapshots, group_rates.SnapshotGroup{
			ID:             group.ID,
			Name:           group.Name,
			Platform:       group.Platform,
			Multiplier:     group.Multiplier,
			MultiplierMode: group.MultiplierMode,
		})
	}
	return w.service.SaveSiteSnapshot(ctx, userID, adminAccountID, siteID, siteName, string(sitePlatform), snapshots, lastSyncedAt, sourceRowVersion, allowCleanup)
}

func (s *Server) Handler() http.Handler {
	// 非 /api 路径交给静态文件服务，支持 Vue history 路由回退
	static := staticHandler(s.cfg.PublicDir)
	var chanshuiPage http.Handler
	if s.chanshuiService != nil {
		chanshuiPage = s.chanshuiService.StaticHandler()
	}

	return s.logRequests(s.cors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.setSecurityHeaders(w, r)
		if chanshuiPage != nil && (r.URL.Path == "/chanshui" || strings.HasPrefix(r.URL.Path, "/chanshui/")) {
			chanshuiPage.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, apiPrefix) {
			static.ServeHTTP(w, r)
			return
		}
		if s.protectedPath(r.URL.Path) {
			user, err := s.authService.CurrentUser(r.Context(), bearerToken(r.Header.Get("Authorization")))
			if err != nil {
				httpjson.WriteError(w, http.StatusUnauthorized, "auth.errors.unauthorized")
				return
			}
			r = r.WithContext(authctx.WithUserID(r.Context(), user.ID))
		}
		s.mux.ServeHTTP(w, r)
	})))
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s.upstreamService != nil {
		s.upstreamService.StopSiteSyncRetries()
	}
	var shutdownErrors []error
	if s.upstreamService != nil {
		if err := s.upstreamService.ShutdownKeyUsage(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.mainAccountSyncSchedule != nil {
		if err := s.mainAccountSyncSchedule.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.mainAccountCheckSchedule != nil {
		if err := s.mainAccountCheckSchedule.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.reportsService != nil {
		if err := s.reportsService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.vipService != nil {
		if err := s.vipService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.userActivityService != nil {
		if err := s.userActivityService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.aiCallService != nil {
		if err := s.aiCallService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.chanshuiService != nil {
		if err := s.chanshuiService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.signupRiskService != nil {
		if err := s.signupRiskService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.upstreamService != nil {
		if err := s.upstreamService.ShutdownGroupCostSampling(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.connectionHealthService != nil {
		if err := s.connectionHealthService.Shutdown(ctx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if s.lotteryCancel != nil {
		s.lotteryCancel()
	}
	if s.lotteryWorker == nil {
		return errors.Join(shutdownErrors...)
	}
	s.lotteryWorker.Stop()
	done := make(chan struct{})
	go func() {
		s.lotteryWorker.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		shutdownErrors = append(shutdownErrors, ctx.Err())
	case <-done:
	}
	return errors.Join(shutdownErrors...)
}

func (s *Server) protectedPath(path string) bool {
	if path == "/api/chanshui" || strings.HasPrefix(path, "/api/chanshui/") {
		return true
	}
	return strings.HasPrefix(path, "/api/reports") || strings.HasPrefix(path, "/api/sales") || strings.HasPrefix(path, "/api/vip") || strings.HasPrefix(path, "/api/user-activity") || strings.HasPrefix(path, "/api/notifications") || strings.HasPrefix(path, "/api/users") || strings.HasPrefix(path, "/api/admin-accounts") || strings.HasPrefix(path, "/api/upstream-sites") || strings.HasPrefix(path, "/api/group-rates") || strings.HasPrefix(path, "/api/group-rate-campaigns") || strings.HasPrefix(path, "/api/my-sites") || strings.HasPrefix(path, "/api/settings") || strings.HasPrefix(path, "/api/dashboard") || strings.HasPrefix(path, "/api/system") || strings.HasPrefix(path, "/api/connection-health") || strings.HasPrefix(path, "/api/tickets") || strings.HasPrefix(path, "/api/leaderboard") || strings.HasPrefix(path, "/api/lottery") || strings.HasPrefix(path, "/api/mass-email")
}

func (s *Server) setSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if r.Method == http.MethodGet && r.URL.Path == "/embed/leaderboard" {
		w.Header().Set("Referrer-Policy", "no-referrer")
		origin := ""
		if s.leaderboardFrameAncestorOrigin != nil {
			origin, _ = s.leaderboardFrameAncestorOrigin(r.Context(), r.URL.Query().Get("embed_token"))
		}
		if origin == "" {
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			return
		}
		w.Header().Set("Content-Security-Policy", "frame-ancestors "+origin)
	}
	if r.Method == http.MethodGet && r.URL.Path == "/embed/lottery" {
		w.Header().Set("Referrer-Policy", "no-referrer")
		origin := ""
		if s.lotteryFrameAncestorOrigin != nil {
			origin, _ = s.lotteryFrameAncestorOrigin(r.Context(), r.URL.Query().Get("embed_token"))
		}
		if origin == "" {
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			return
		}
		w.Header().Set("Content-Security-Policy", "frame-ancestors "+origin)
	}
}

func bearerToken(header string) string {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedAt := time.Now()
		writer := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(writer, r)
		log.Printf("request method=%s path=%s status=%d duration=%s", r.Method, r.URL.Path, writer.status, time.Since(startedAt))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Flush 透传底层 ResponseWriter 的 Flusher 能力，
// 确保 SSE 等流式响应在经过 logRequests 中间件包装后仍能正常刷新。
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if _, ok := s.allowed[origin]; origin != "" && ok {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-TransitHub-Question-Answer-Contract, X-Chanshui-Workspace, If-Match")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func makeAllowedOrigins(origins []string) map[string]struct{} {
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		allowed[origin] = struct{}{}
	}
	return allowed
}

// balanceAlertTracker 记录每个站点最后一次余额预警发送时间，防止在冷却期内重复通知。
// 冷却期内余额持续低于阈值时不再重复发送；冷却期过后若仍低于阈值则再次通知。
// 余额恢复到阈值以上时自动清除记录，下次跌破可立即触发。
var balanceAlertTracker = struct {
	mu       sync.Mutex
	lastSent map[string]time.Time
}{lastSent: make(map[string]time.Time)}

// balanceAlertCooldown 余额预警冷却时间，同一站点在此时间段内不会重复发送通知。
const balanceAlertCooldown = 1 * time.Hour

type siteNotificationEligibilityReader interface {
	IsSiteNotificationEnabled(context.Context, string, string, string) (bool, error)
}

type siteNotificationSender interface {
	SendFormattedToWorkspaceBots(context.Context, string, string, []string, string, settings.NotificationTemplateFormat)
}

type notificationSiteReader interface {
	GetSite(context.Context, string) (*upstream.Site, error)
}

type workspaceStrategyReader interface {
	GetStrategyForWorkspace(context.Context, string, string) (settings.StrategySettings, error)
}

type syncAutoPricing func(context.Context, string, string, string, string, upstream.Metrics, upstream.Metrics)

// Keep the existing serial order. A skipped notification returns only from its
// check, so persisted site lifecycle cannot short-circuit automatic pricing.
func runSiteSyncWorkspaceActions(ctx context.Context, strategies workspaceStrategyReader, sender siteNotificationSender, sites notificationSiteReader, eligibility siteNotificationEligibilityReader, autoPricing syncAutoPricing, userID, workspaceID, siteID, siteName string, oldMetrics, newMetrics upstream.Metrics) {
	strategy, err := strategies.GetStrategyForWorkspace(ctx, userID, workspaceID)
	if err != nil {
		return
	}
	checkBalanceWarning(ctx, sender, sites, eligibility, strategy, userID, workspaceID, siteID, siteName, oldMetrics, newMetrics)
	checkMultiplierChanges(ctx, sender, eligibility, strategy, userID, workspaceID, siteID, siteName, oldMetrics, newMetrics)
	autoPricing(ctx, userID, workspaceID, siteID, siteName, oldMetrics, newMetrics)
}

func maySendSiteNotification(ctx context.Context, reader siteNotificationEligibilityReader, userID, workspaceID, siteID string, multiplier bool) bool {
	var enabled bool
	var err error
	var reason string
	if reader == nil {
		reason = "服务未装配站点管理状态读取，请维护人员检查启动配置"
	} else {
		enabled, err = reader.IsSiteNotificationEnabled(ctx, userID, workspaceID, siteID)
		if err != nil {
			reason = notifications.SafeStorageCause(err)
		}
	}
	if reason != "" {
		if multiplier {
			log.Printf("倍率提醒资格未能确认 user_id=%s workspace_id=%s site_id=%s：%s；本轮剩余倍率通知未发送且不会自动补发，已保存的站内消息保持", userID, workspaceID, siteID, reason)
		} else {
			log.Printf("余额提醒资格未能确认 user_id=%s workspace_id=%s site_id=%s：%s；本次未发起通知，后续有效同步仍低于阈值时按原冷却重新判断", userID, workspaceID, siteID, reason)
		}
		return false
	}
	if !enabled {
		kind := "余额"
		if multiplier {
			kind = "倍率"
		}
		log.Printf("%s提醒已跳过 user_id=%s workspace_id=%s site_id=%s：站点已停止管理、已删除或不属于当前工作区；本次未发起通知", kind, userID, workspaceID, siteID)
	}
	return enabled
}

// checkBalanceWarning 检测余额是否低于阈值并发送通知。
// 采用冷却机制：首次低于阈值立即通知，之后在冷却期内不再重复；冷却期过后若仍低于阈值再次通知。
// 优先使用站点级 BalanceThreshold 覆盖全局 DefaultBalanceThreshold；站点设置为 nil 时降级到全局。
func checkBalanceWarning(ctx context.Context, svc siteNotificationSender, uSvc notificationSiteReader, eligibility siteNotificationEligibilityReader, strategy settings.StrategySettings, userID, adminAccountID, siteID, siteName string, _ /* oldMetrics */, newMetrics upstream.Metrics) {
	if !strategy.EnableBalanceWarning || len(strategy.BalanceNotifyBotIDs) == 0 {
		return
	}
	if newMetrics.Balance.Value == nil {
		return
	}

	// 获取站点充值倍率，用于将 USD 余额转换为核算金额 后与阈值比较。
	site, err := uSvc.GetSite(ctx, siteID)
	if err != nil {
		log.Printf("余额提醒所需站点资料未能读取 user_id=%s workspace_id=%s site_id=%s：%s；本次未发起通知，后续有效同步仍低于阈值时按原冷却重新判断", userID, adminAccountID, siteID, notifications.SafeStorageCause(err))
		return
	}
	if site == nil || site.ID != siteID || site.UserID != userID || site.AdminAccountID != adminAccountID {
		log.Printf("余额提醒已跳过 user_id=%s workspace_id=%s site_id=%s：未找到当前工作区的站点资料；本次未发起通知", userID, adminAccountID, siteID)
		return
	}
	rechargeRate := site.RechargeRate
	if rechargeRate <= 0 {
		rechargeRate = 1
	}

	convertedBalance := *newMetrics.Balance.Value * rechargeRate

	// 站点级阈值覆盖：有值则用站点配置，否则使用全局默认（均为核算金额）。
	threshold := strategy.DefaultBalanceThreshold
	if site.Settings.BalanceThreshold != nil {
		threshold = *site.Settings.BalanceThreshold
	}

	if convertedBalance >= threshold {
		// 余额恢复到阈值以上，清除冷却记录，下次跌破可立即触发。
		balanceAlertTracker.mu.Lock()
		delete(balanceAlertTracker.lastSent, siteID)
		balanceAlertTracker.mu.Unlock()
		return
	}

	// Persisted lifecycle is checked before touching the existing cooldown.
	if !maySendSiteNotification(ctx, eligibility, userID, adminAccountID, siteID, false) {
		return
	}

	// 冷却期检查：同一站点在冷却期内不重复通知。
	balanceAlertTracker.mu.Lock()
	if last, ok := balanceAlertTracker.lastSent[siteID]; ok && time.Since(last) < balanceAlertCooldown {
		balanceAlertTracker.mu.Unlock()
		return
	}
	balanceAlertTracker.lastSent[siteID] = time.Now()
	balanceAlertTracker.mu.Unlock()

	msg := formatBalanceWarning(siteName, convertedBalance, threshold, strategy.BalanceTemplate)
	log.Printf("[alert] 余额预警触发 site=%s convertedBalance=%.2f threshold=%.2f rechargeRate=%.2f", siteName, convertedBalance, threshold, rechargeRate)
	svc.SendFormattedToWorkspaceBots(ctx, userID, adminAccountID, strategy.BalanceNotifyBotIDs, msg, strategy.BalanceTemplateFormat)
}

// checkMultiplierChanges 对比同步前后的分组倍率，任何变化都发送通知。
// 只受系统设置全局开关 strategy.EnableMultiplierAlert 控制。
func checkMultiplierChanges(ctx context.Context, svc siteNotificationSender, eligibility siteNotificationEligibilityReader, strategy settings.StrategySettings, userID, adminAccountID, siteID, siteName string, oldMetrics, newMetrics upstream.Metrics) {
	if !strategy.EnableMultiplierAlert || len(strategy.MultiplierNotifyBotIDs) == 0 {
		return
	}
	if len(oldMetrics.Groups) == 0 {
		return
	}
	oldMap := make(map[string]float64, len(oldMetrics.Groups))
	for _, g := range oldMetrics.Groups {
		if g.Multiplier != nil {
			oldMap[g.ID+"|"+g.Name] = *g.Multiplier
		}
	}
	for _, g := range newMetrics.Groups {
		if g.Multiplier == nil {
			continue
		}
		key := g.ID + "|" + g.Name
		oldVal, existed := oldMap[key]
		if !existed || oldVal == *g.Multiplier {
			continue
		}
		if !maySendSiteNotification(ctx, eligibility, userID, adminAccountID, siteID, true) {
			return
		}
		msg := formatMultiplierChange(siteName, g.Name, oldVal, *g.Multiplier, strategy.MultiplierTemplate)
		log.Printf("[alert] 倍率变更触发 site=%s group=%s old=%.4f new=%.4f", siteName, g.Name, oldVal, *g.Multiplier)
		svc.SendFormattedToWorkspaceBots(ctx, userID, adminAccountID, strategy.MultiplierNotifyBotIDs, msg, strategy.MultiplierTemplateFormat)
	}
}

const defaultBalanceTemplate = "🔴 余额预警\n🏷️ 站点：{siteName}\n💰 当前余额：{balance}\n⚠️ 预警阈值：{threshold}\n请及时检查并充值，避免服务中断。"
const defaultMultiplierTemplate = "🟠 倍率变更预警\n🏷️ 站点：{siteName}\n📦 分组：{groupName}\n📊 变更：{oldRate}x → {newRate}x（{changeDirection}）\n请及时确认定价与路由策略。"

func formatBalanceWarning(siteName string, balance, threshold float64, customTemplate string) string {
	tpl := customTemplate
	if tpl == "" {
		tpl = defaultBalanceTemplate
	}
	r := strings.NewReplacer(
		"{siteName}", siteName,
		"{balance}", fmt.Sprintf("%.2f", balance),
		"{threshold}", fmt.Sprintf("%.2f", threshold),
	)
	return r.Replace(tpl)
}

func formatMultiplierChange(siteName, groupName string, oldRate, newRate float64, customTemplate string) string {
	tpl := customTemplate
	if tpl == "" {
		tpl = defaultMultiplierTemplate
	}
	changeDirection := "上升"
	if newRate < oldRate {
		changeDirection = "下降"
	}
	r := strings.NewReplacer(
		"{siteName}", siteName,
		"{groupName}", groupName,
		"{oldRate}", fmt.Sprintf("%.4f", oldRate),
		"{newRate}", fmt.Sprintf("%.4f", newRate),
		"{changeDirection}", changeDirection,
	)
	return r.Replace(tpl)
}
