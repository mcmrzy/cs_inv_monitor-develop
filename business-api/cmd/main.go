// Package main is the entry point for inv-api-server, the user-facing REST API service.
//
// Responsibilities:
//   - User authentication (login/register/JWT refresh, SMS & email verification)
//   - Station & device CRUD, binding, and real-time data queries
//   - Alarm management (list/acknowledge/ignore/clear)
//   - OTA firmware & upgrade task management
//   - Dashboard statistics, WebSocket real-time push, SSE notifications
//   - RBAC-based admin endpoints (user/role/permission/tenant management)
//
// Dependencies: PostgreSQL (primary store), Redis (cache/heartbeat/pubsub), inv-device-server (internal)
// Listens on: :8080 (configurable via server.port)
// Health endpoint: GET /health
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"inv-api-server/internal/config"
	"inv-api-server/internal/handler"
	"inv-api-server/internal/job"
	"inv-api-server/internal/middleware"
	"inv-api-server/internal/migration"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/jwt"
	"inv-api-server/pkg/logger"
	"inv-api-server/pkg/response"
	"inv-api-server/pkg/telemetry"
	"inv-api-server/pkg/timezone"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

var configFile string

func init() {
	flag.StringVar(&configFile, "config", "config.yaml", "config file path")
}

func main() {
	flag.Parse()

	cfg, err := config.Load(configFile)
	if err != nil {
		fmt.Printf("Failed to load config: %v\n", err)
		os.Exit(1)
	}

	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "[FATAL] %v\n", err)
		os.Exit(1)
	}

	if err := setTimezone(cfg.Timezone); err != nil {
		fmt.Printf("Failed to set timezone: %v\n", err)
		os.Exit(1)
	}

	if err := initLogger(&cfg.Log); err != nil {
		fmt.Printf("Failed to init logger: %v\n", err)
		os.Exit(1)
	}

	logger.Info("Starting API server...", zap.String("timezone", cfg.Timezone))

	db, err := initDatabase(cfg)
	if err != nil {
		logger.Fatal("Failed to init database", zap.Error(err))
	}
	defer db.Close()

	// Migrations are a startup barrier: consumers must never see a partially
	// migrated schema, and a failed migration must never be reported healthy.
	if cfg.Migration.AutoRun {
		logger.Info("Running database migrations...",
			zap.String("dir", cfg.Migration.Dir),
			zap.String("schema_file", cfg.Migration.SchemaFile))
		if err := migration.Run(context.Background(), db, cfg.Migration.Dir, cfg.Migration.SchemaFile, cfg.Migration.BaselineVersion); err != nil {
			logger.Fatal("Database migration failed", zap.Error(err))
		}
	}

	rdb, err := initRedis(cfg)
	if err != nil {
		logger.Fatal("Failed to init redis", zap.Error(err))
	}
	defer rdb.Close()

	startFullServer(cfg, db, rdb)
}

func startFullServer(cfg *config.Config, db *pgxpool.Pool, rdb *redis.Client) {
	monitorRedis := repository.NewRuntimeMonitorRedis(rdb)
	defer monitorRedis.Close()
	runtimeMonitor := service.NewRuntimeMonitorService(repository.NewRuntimeMonitorRepository(db, monitorRedis))
	_ = telemetry.Init("inv-api-server")
	defer telemetry.Shutdown()

	jwtInstance := jwt.NewJWT(&jwt.JWTConfig{
		Secret:            cfg.JWT.Secret,
		ExpireTime:        cfg.JWT.ExpireTime,
		RefreshExpireTime: cfg.JWT.RefreshExpireTime,
		Issuer:            cfg.JWT.Issuer,
	})

	userRepo := repository.NewUserRepository(db, rdb)
	authorizationRepo := repository.NewAuthorizationRepository(db)
	authorizationService := service.NewAuthorizationService(
		authorizationRepo,
		service.NewResourceObjectResolver("device", authorizationRepo),
	)
	dataPermission := service.NewDataPermissionAdapter(db, authorizationService, service.DataPermissionEnforce, nil)
	stationRepo := repository.NewStationRepository(db)
	deviceRepo := repository.NewDeviceRepository(db, rdb)
	alarmRepo := repository.NewAlarmRepository(db)
	modelRepo := repository.NewModelRepository(db, rdb)
	batteryRepo := repository.NewBatteryRepository(db)
	energyScheduleRepo := repository.NewEnergyScheduleRepository(db)

	userService := service.NewUserService(userRepo, rdb)
	jwtService := service.NewJWTService(jwtInstance, rdb)
	smsProvider, err := service.NewSMSProvider(cfg.SMS.Provider, cfg.SMS.AccessKey, cfg.SMS.SecretKey, cfg.SMS.SignName, cfg.SMS.Template)
	if err != nil {
		logger.Warn("Failed to create SMS provider, using mock", zap.Error(err))
		smsProvider = &service.MockSMSProvider{}
	}
	smsService := service.NewSMSService(rdb, smsProvider)
	configService := service.NewConfigService(db, rdb, *cfg)
	emailTemplateRepo := repository.NewEmailTemplateRepository(db)
	emailService := service.NewEmailService(rdb, cfg.Email, configService, cfg.Backends.FrontendURL, emailTemplateRepo)
	jpushService := service.NewJPushService(&cfg.JPush, rdb)
	jverifyService, err := service.NewJVerifyService(&cfg.JVerify)
	if err != nil {
		logger.Warn("Failed to create JVerify service", zap.Error(err))
		jverifyService = service.NewDisabledJVerifyService()
	}
	stationService := service.NewStationService(stationRepo)
	permChecker := service.NewPermChecker(rdb, userRepo)
	deviceService := service.NewDeviceService(deviceRepo, rdb, modelRepo, permChecker, cfg.Backends.DeviceServer, cfg.Backends.InternalKey, db)
	alarmService := service.NewAlarmService(alarmRepo)
	modelService := service.NewModelService(modelRepo)
	batteryService := service.NewBatteryService(batteryRepo)
	energyScheduleService := service.NewEnergyScheduleService(energyScheduleRepo, deviceService, userRepo)
	// 单设备调试模式：30 秒采样周期切换 + 会话状态机 + 曲线样本查询
	debugService := service.NewDeviceDebugService(deviceRepo, permChecker, cfg.Backends.DeviceServer, cfg.Backends.InternalKey)
	debugHandler := handler.NewDeviceDebugHandler(debugService)

	// Initialize RBAC cache if enabled
	var rbacCache *service.RBACCache
	if cfg.RBAC.Enabled {
		ttl := cfg.RBAC.TTLDuration
		if ttl == 0 {
			ttl = 5 * time.Minute // default
		}
		rbacCache = service.NewRBACCache(rdb, ttl)
		logger.Info("RBAC cache initialized", zap.Duration("ttl", ttl))
	} else {
		logger.Info("RBAC caching disabled")
	}

	otaRepo := repository.NewOTARepository(db)
	otaService := service.NewOTAService(otaRepo, rdb, cfg.Backends.DeviceServer, cfg.Backends.InternalKey, cfg.Backends.UploadDir, cfg.Backends.ServerURL, cfg.Backends.DownloadURL, cfg.Backends.AppDownloadURL, db, jpushService)
	hardwareRegistryService := service.NewHardwareRegistryService(repository.NewHardwareRegistryRepository(db))
	hardwareRegistryHandler := handler.NewHardwareRegistryHandler(hardwareRegistryService, otaService)
	// 下载域接入运行时域名配置：管理后台「域名配置」保存后立即生效
	otaService.AttachConfigService(configService)

	captchaHandler := handler.NewCaptchaHandler(rdb)
	authHandler := handler.NewAuthHandler(userService, jwtService, smsService, emailService, rbacCache, captchaHandler, jverifyService)
	authHandler.SetAuthorizationContextResolver(authorizationRepo)
	stationHandler := handler.NewStationHandler(stationService, deviceService, userService, db, cfg.Backends.AmapAPIKey)
	weatherHandler := handler.NewWeatherHandler(stationService, cfg.Backends.WeatherAPI, cfg.Backends.AmapAPIKey, cfg.Backends.WeatherSource)
	geocodeHandler := handler.NewGeocodeHandler(stationService, cfg.Backends.AmapAPIKey)
	deviceHandler := handler.NewDeviceHandler(deviceService, alarmService, stationService, modelService, otaService, userService, db)
	alarmHandler := handler.NewAlarmHandler(alarmService)
	notifyPrefsRepo := repository.NewNotifyPrefsRepository(db)
	notificationHandler := handler.NewNotificationHandler(db, jpushService, notifyPrefsRepo)
	notifyPrefsHandler := handler.NewNotifyPrefsHandler(notifyPrefsRepo)
	wsHandler := handler.NewWSHandler(rdb, jwtService, authorizationRepo, dataPermission, cfg.CORS.AllowedOrigins)
	modelHandler := handler.NewModelHandler(modelService)
	batteryHandler := handler.NewBatteryHandler(batteryService)
	energyWeatherEndpoint := os.Getenv("ENERGY_WEATHER_API")
	if energyWeatherEndpoint == "" {
		energyWeatherEndpoint = cfg.Backends.WeatherAPI
	}
	energyAdvisor := service.NewEnergyScheduleAdvisor(deviceService, stationService, energyWeatherEndpoint, os.Getenv("ENERGY_WEATHER_API_KEY"), nil)
	energyScheduleHandler := handler.NewEnergyScheduleHandler(energyScheduleService, deviceService, energyAdvisor)
	adminHandler := handler.NewAdminHandler(userRepo, modelRepo, permChecker, db, rdb, configService, userService)
	otaHandler := handler.NewOTAHandler(otaService, db, jpushService, notifyPrefsRepo, emailService, userService)
	var esaPurger service.CachePurger = service.NoopCachePurger{}
	if cfg.ESA.Enabled {
		esaPurger = service.NewESACachePurgerFromConfig(
			cfg.ESA.AccessKey, cfg.ESA.SecretKey, cfg.ESA.SiteID, cfg.Backends.AppDownloadURL, cfg.ESA.RefreshAPIHost,
		)
		otaHandler.SetCachePurger(esaPurger)
		if esaPurger.Enabled() {
			logger.Info("ESA cache integration enabled",
				zap.String("site_id", cfg.ESA.SiteID),
				zap.String("host", cfg.Backends.AppDownloadURL),
				zap.Bool("auto_rules", cfg.ESA.AutoRules),
			)
			if cfg.ESA.AutoRules {
				esaPurger.EnsureCacheRulesAsync()
			}
		} else {
			logger.Info("ESA cache integration skipped (set ALIYUN_ACCESS_KEY_ID, ALIYUN_ACCESS_KEY_SECRET, ESA_SITE_ID)")
		}
	}
	dashboardHandler := handler.NewDashboardHandler(db, rdb)
	alertRuleHandler := handler.NewAlertRuleHandler(db)
	workOrderHandler := handler.NewWorkOrderHandler(db)
	configHandler := handler.NewConfigHandler(configService)
	endpointMigration := handler.NewEndpointMigrationHandler(repository.NewEndpointMigrationRepository(db),
		os.Getenv("ENDPOINT_MIGRATION_SIGNING_SEED"), cfg.Backends.DeviceServer, cfg.Backends.InternalKey)
	emailTemplateHandler := handler.NewEmailTemplateHandler(emailTemplateRepo, emailService)
	userOpLogHandler := handler.NewUserOpLogHandler(db)
	parallelRepo := repository.NewParallelRepository(db)
	parallelService := service.NewParallelService(parallelRepo)
	parallelHandler := handler.NewParallelHandler(parallelService, deviceService)

	// Initialize invitation handler with email service
	organizationRepo := repository.NewOrganizationRepository(db)
	invitationRepo := repository.NewInvitationRepository()
	invitationHandler := handler.NewInvitationHandler(
		db,
		userRepo,
		organizationRepo,
		invitationRepo,
		jwtService,
		rbacCache,
		permChecker,
		authorizationRepo,
		emailService,
		userService,
	)

	organizationHandler := handler.NewOrganizationHandler(db)
	jobStore := job.NewJobStore(rdb)
	memberLifecycleRepo := repository.NewMemberLifecycleRepository(db, rdb, userRepo)
	memberLifecycleService := service.NewMemberLifecycleService(memberLifecycleRepo, jobStore)
	memberLifecycleHandler := handler.NewMemberLifecycleHandler(memberLifecycleService)
	deviceClaimTransferHandler := handler.NewDeviceClaimTransferHandler(db, permChecker, jwtService, cfg.Backends.DeviceServer, cfg.Backends.InternalKey)

	// Task 11 & 12: Pipeline health and DLQ handlers
	pipelineHealthHandler := handler.NewPipelineHealthHandler(rdb, db)
	dlqHandler := handler.NewDLQHandler(rdb)
	uploadHandler := handler.NewUploadHandler(cfg.Backends.ServerURL)

	heartbeatDone := make(chan struct{})
	defer close(heartbeatDone)
	energyScheduleCtx, stopEnergySchedule := context.WithCancel(context.Background())
	defer stopEnergySchedule()
	go energyScheduleService.RunWorker(energyScheduleCtx)
	go energyScheduleService.RunSmartChargeWorker(energyScheduleCtx, energyAdvisor)
	// 浜嬩欢椹卞姩锛氱洃鍚?Redis Keyspace Notification锛屽績璺?key 杩囨湡鏃剁珛鍗虫爣璁拌澶囩绾?
	go runHeartbeatExpiryListener(rdb, deviceRepo, db, heartbeatDone)
	// 鍏滃簳锛氭瘡 5 鍒嗛挓鍏ㄩ噺鎵弿涓€娆★紝澶勭悊鐩戝惉鍣ㄥ彲鑳介仐婕忕殑鎯呭喌
	go runHeartbeatCheck(deviceRepo, db, heartbeatDone)

	// Pipeline health ping: write API server status to Redis every 30s
	go runPipelineHealthPing(rdb, heartbeatDone)

	// OTA 鍗囩骇瓒呮椂娓呯悊锛氭瘡 5 鍒嗛挓鎵弿鍗′綇鐨勫崌绾ц褰曞苟鏇存柊鍏宠仈浠诲姟缁熻
	go runOTATimeoutCleanup(db, otaRepo, cfg.OTA.RecordTimeoutMinutes, heartbeatDone)
	// OTA 瀹氭椂浠诲姟锛氶鍙栧苟鎵ц鍒版湡浠诲姟锛岄噸鍚悗涔熶細鎭㈠宸插埌鏈熶絾鏈墽琛岀殑浠诲姟銆?
	go runOTAScheduler(db, otaService, heartbeatDone)
	go runOTADeliveryRetry(otaService, heartbeatDone)
	// OTA 升级任务超时收口：后台定时扫描卡住的 pending/running 任务并置为 failed
	otaService.SetTaskTimeout(time.Duration(cfg.OTA.TaskTimeoutMinutes) * time.Minute)
	go runOTATaskTimeoutWatcher(otaService, time.Duration(cfg.OTA.TaskScanIntervalSeconds)*time.Second, heartbeatDone)
	// 启动收口：取消未运行的旧 package 任务（幂等）
	if n, err := otaRepo.RetirePendingPackageTasks(context.Background()); err == nil && n > 0 {
		logger.Info("retired pending package tasks", zap.Int64("count", n))
	}
	// 每日统计报告：每 60 秒轮询，向到达推送时间（用户时区）的用户推送当日发电统计摘要
	dailyReportSvc := service.NewDailyReportService(db, notifyPrefsRepo, jpushService, emailService)
	go dailyReportSvc.Start(heartbeatDone)
	// 调试会话收口：样本新鲜度刷新、starting 超时、active 中断、到期补发停止命令
	go debugService.RunCoordinator(context.Background(), heartbeatDone)

	router := setupRouter(cfg, &RouterDeps{
		DB:                            db,
		RDB:                           rdb,
		RuntimeMonitor:                runtimeMonitor,
		JWTInstance:                   jwtInstance,
		JWTService:                    jwtService,
		AuthHandler:                   authHandler,
		CaptchaHandler:                captchaHandler,
		StationHandler:                stationHandler,
		DeviceHandler:                 deviceHandler,
		DebugHandler:                  debugHandler,
		DebugService:                  debugService,
		DeviceClaimTransferHandler:    deviceClaimTransferHandler,
		AlarmHandler:                  alarmHandler,
		NotificationHandler:           notificationHandler,
		NotifyPrefsHandler:            notifyPrefsHandler,
		WeatherHandler:                weatherHandler,
		GeocodeHandler:                geocodeHandler,
		ModelHandler:                  modelHandler,
		BatteryHandler:                batteryHandler,
		EnergyScheduleHandler:         energyScheduleHandler,
		PermChecker:                   permChecker,
		AdminHandler:                  adminHandler,
		OTAHandler:                    otaHandler,
		HardwareRegistryHandler:       hardwareRegistryHandler,
		OTAService:                    otaService,
		JPushService:                  jpushService,
		DashboardHandler:              dashboardHandler,
		AlertRuleHandler:              alertRuleHandler,
		WorkOrderHandler:              workOrderHandler,
		ConfigHandler:                 configHandler,
		EndpointMigration:             endpointMigration,
		EmailTemplateHandler:          emailTemplateHandler,
		UserOpLogHandler:              userOpLogHandler,
		ParallelHandler:               parallelHandler,
		OrganizationHandler:           organizationHandler,
		MemberLifecycleHandler:        memberLifecycleHandler,
		InvitationHandler:             invitationHandler,
		PipelineHealthHandler:         pipelineHealthHandler,
		DLQHandler:                    dlqHandler,
		UploadHandler:                 uploadHandler,
		NotifyPrefsRepo:               notifyPrefsRepo,
		EmailService:                  emailService,
		AuthorizationContextValidator: authorizationRepo,
	})
	router.GET("/ws/device/:sn", wsHandler.DeviceRealtime)
	serve(cfg, router)
}

// runHeartbeatExpiryListener 监听 Redis Keyspace Notification，当 device:heartbeat:{sn} key 过期时
// 立即将设备标记为离线，实现事件驱动的离线检测，延迟从分钟级降到秒级
func runHeartbeatExpiryListener(rdb *redis.Client, deviceRepo *repository.DeviceRepository, db *pgxpool.Pool, done chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 绛夊緟 Redis 杩炴帴灏辩华
	time.Sleep(2 * time.Second)

	// 鍚敤 keyspace notifications for expired events (Ex)
	// 閲嶈瘯 3 娆★紝纭繚閰嶇疆鎴愬姛
	var configErr error
	for i := 0; i < 3; i++ {
		configErr = rdb.ConfigSet(ctx, "notify-keyspace-events", "Ex").Err()
		if configErr == nil {
			break
		}
		logger.Warn("Failed to enable Redis keyspace notifications, retrying...",
			zap.Int("attempt", i+1), zap.Error(configErr))
		time.Sleep(2 * time.Second)
	}
	if configErr != nil {
		logger.Error("Failed to enable Redis keyspace notifications after 3 retries, "+
			"event-driven offline detection disabled. Please ensure Redis config has --notify-keyspace-events Ex",
			zap.Error(configErr))
		return
	}
	logger.Info("Redis keyspace notifications enabled for event-driven offline detection")

	// 璁㈤槄 key 杩囨湡浜嬩欢: __keyspace@<db>__:device:heartbeat:*
	pubsub := rdb.PSubscribe(ctx, "__keyspace@*__:device:heartbeat:*")
	defer pubsub.Close()

	// 绛夊緟璁㈤槄灏辩华
	time.Sleep(500 * time.Millisecond)

	ch := pubsub.Channel()
	logger.Info("Heartbeat expiry listener started, waiting for key expiry events")
	for {
		select {
		case <-done:
			logger.Info("Heartbeat expiry listener stopped")
			return
		case msg, ok := <-ch:
			if !ok {
				logger.Warn("Heartbeat expiry listener channel closed unexpectedly")
				return
			}
			// 鍙鐞?expired 浜嬩欢
			if msg.Payload != "expired" {
				continue
			}
			// 浠?channel 鍚嶇О鎻愬彇璁惧 SN: __keyspace@0__:device:heartbeat:{sn}
			channel := msg.Channel
			prefix := "device:heartbeat:"
			idx := strings.LastIndex(channel, prefix)
			if idx < 0 {
				continue
			}
			sn := channel[idx+len(prefix):]
			if sn == "" {
				continue
			}

			logger.Info("Device heartbeat key expired, marking offline", zap.String("sn", sn))
			// 鏍囪璁惧绂荤嚎锛堜娇鐢ㄦ柊鐨?context 閬垮厤瓒呮椂锛?
			offlineCtx, offlineCancel := context.WithTimeout(context.Background(), 5*time.Second)
			offlineResult, err := deviceRepo.MarkDeviceOffline(offlineCtx, sn)
			offlineCancel()
			if err != nil {
				logger.Error("Failed to mark device offline on heartbeat expiry", zap.String("sn", sn), zap.Error(err))
				continue
			}
			if offlineResult.Changed {
				logger.Info("Device marked offline via keyspace notification", zap.String("sn", sn))
				// 发送离线通知
				sendOfflineNotification(context.Background(), db, sn, offlineResult.UserID, offlineResult.StationID)
			}
		}
	}
}

func runHeartbeatCheck(deviceRepo *repository.DeviceRepository, db *pgxpool.Pool, done chan struct{}) {
	// 兜底扫描：每60秒扫描一次，阈值设为360秒（心跳间隔180秒的2倍，避免误判）
	// 设备正常上报间隔为180秒，360秒未上报才判定为离线
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			logger.Info("Heartbeat check stopped")
			return
		case <-ticker.C:
			// 使用统一的设备离线处理函数，逐个处理设备
			sns, err := deviceRepo.MarkStaleDevicesOffline(context.Background(), 270)
			if err != nil {
				logger.Error("Heartbeat fallback scan failed", zap.Error(err))
			} else if len(sns) > 0 {
				logger.Info("Heartbeat fallback scan: marked stale devices offline",
					zap.Int("count", len(sns)), zap.Strings("sns", sns))
				// 逐个处理设备离线，插入通知记录
				for _, sn := range sns {
					offlineCtx, offlineCancel := context.WithTimeout(context.Background(), 5*time.Second)
					offlineResult, err := deviceRepo.MarkDeviceOffline(offlineCtx, sn)
					offlineCancel()
					if err == nil && offlineResult.Changed {
						sendOfflineNotification(context.Background(), db, sn, offlineResult.UserID, offlineResult.StationID)
					}
				}
			}
			// 周期性对账：把电站状态收敛到站内设备实况。事件驱动的联动会
			// 漏掉"设备早已离线、电站却停在历史值"的存量数据，这里兜底自愈
			// （SQL 仅更新状态不一致的行，无变化时不产生写入）。
			if err := deviceRepo.SyncStationStatus(context.Background()); err != nil {
				logger.Error("Station status reconciliation failed", zap.Error(err))
			}
		}
	}
}

// sendOfflineNotification 发送设备离线通知
// 检查通知冷却期，插入通知记录
// userID 和 stationID 由 MarkDeviceOffline 返回，无需再次查询
func sendOfflineNotification(ctx context.Context, db *pgxpool.Pool, sn string, userID, stationID int64) {
	// 没有绑定用户，不发送通知
	if userID <= 0 {
		logger.Debug("sendOfflineNotification: no user bound to device, skipping",
			zap.String("sn", sn))
		return
	}

	// 检查通知冷却期：120秒内同一设备同类型通知不重复写入
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM notifications WHERE device_sn=$1 AND notify_type=$2 AND created_at > NOW() - INTERVAL '120 seconds')`,
		sn, "device_offline",
	).Scan(&exists); err != nil {
		logger.Warn("sendOfflineNotification: failed to check notification dedup",
			zap.String("sn", sn), zap.Error(err))
		return
	}
	if exists {
		logger.Debug("sendOfflineNotification: notification already sent within cooldown period",
			zap.String("sn", sn))
		return
	}

	// 插入通知记录
	title := "设备离线"
	content := "设备 " + sn + " 已离线"
	if _, err := db.Exec(ctx, `
		INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
	`, sn, stationID, userID, "device_offline", title, content); err != nil {
		logger.Warn("sendOfflineNotification: failed to insert notification",
			zap.String("sn", sn), zap.Error(err))
		return
	}

	logger.Info("sendOfflineNotification: notification inserted",
		zap.String("sn", sn),
		zap.Int64("user_id", userID),
		zap.Int64("station_id", stationID))

	// TODO: 如果需要实时推送（SSE/JPush），需要传递相关服务依赖
	// 当前只插入数据库通知记录，前端轮询时会读取
}

// runOTATimeoutCleanup 定期清理卡住的 OTA 升级记录。
// 每 5 分钟扫描一次 downloading/upgrading 且 updated_at 超过 timeoutMinutes
// 无任何更新的记录，将其标记为 failed，并更新关联 upgrade_tasks 的统计数据与状态。
//
// 判据用 updated_at 而非 started_at：设备每次上报进度都会刷新 updated_at，
// 因此仍在正常推进的升级不会被误判；started_at 只在首次置位、永不刷新，用它
// 判超时会让慢速升级（arm/dsp 走 9600 baud IAP 串口）在中途被判失败，而失败后
// 设备的成功回报会被活跃状态守卫静默丢弃。
//
// downloading 也必须纳入清理：设备在下载阶段掉电/重启后不会再上报终态，
// 而该记录会作为"同设备进行中"阻塞后续所有 pending 升级，表现为新任务永远
// 停在「待执行」且错误信息为空。
func runOTATimeoutCleanup(db *pgxpool.Pool, repo *repository.OTARepository, timeoutMinutes int, done chan struct{}) {
	if timeoutMinutes < 1 {
		timeoutMinutes = 20
	}
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			logger.Info("OTA timeout cleanup stopped")
			return
		case <-ticker.C:
			// 1. 查找并收口所有下载/写入阶段长时间无进度更新的记录。
			staleRecords, err := repo.FailStaleUpgradeRecords(
				context.Background(),
				time.Duration(timeoutMinutes)*time.Minute,
				"升级超时，设备可能已断连",
			)
			if err != nil {
				logger.Warn("OTA timeout cleanup failed", zap.Error(err))
				continue
			}

			if len(staleRecords) == 0 {
				continue
			}
			for _, r := range staleRecords {
				logger.Info("OTA upgrade marked as timed out",
					zap.Int64("id", r.ID), zap.String("status", r.Status))
			}

			// 2. 更新关联任务统计
			taskIDs := map[int64]bool{}
			for _, r := range staleRecords {
				if r.TaskID > 0 {
					taskIDs[r.TaskID] = true
				}
			}
			for taskID := range taskIDs {
				db.Exec(context.Background(), `
					UPDATE upgrade_tasks SET
						success_count = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'success'),
						failed_count  = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'failed'),
						updated_at = NOW()
					WHERE id = $1`, taskID)

				// 妫€鏌ユ槸鍚﹀叏閮ㄥ畬鎴?
				var total, success, failed int
				if err := db.QueryRow(context.Background(), `
					SELECT total_devices, success_count, failed_count FROM upgrade_tasks WHERE id = $1
				`, taskID).Scan(&total, &success, &failed); err == nil && total > 0 {
					if success+failed >= total {
						newStatus := "completed"
						if failed > 0 {
							newStatus = "partial_success"
						}
						db.Exec(context.Background(), `
							UPDATE upgrade_tasks SET status = $2, completed_at = NOW(), updated_at = NOW()
							WHERE id = $1`, taskID, newStatus)
						logger.Info("Upgrade task auto-completed after timeout",
							zap.Int64("task_id", taskID), zap.String("status", newStatus))
					}
				}
			}

			logger.Info("OTA timeout cleanup completed", zap.Int("stale_records", len(staleRecords)))
		}
	}
}

// runOTADeliveryRetry recovers pending deliveries at startup and after reconnects.
func runOTADeliveryRetry(otaService *service.OTAService, done <-chan struct{}) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		if err := otaService.RetryPendingUpgradeCommands(ctx); err != nil {
			logger.Warn("OTA pending delivery retry failed", zap.Error(err))
		}
		cancel()
		select {
		case <-done:
			return
		case <-ticker.C:
		}
	}
}

// runOTATaskTimeoutWatcher 周期性收口已下发且长时间无回报的 OTA 升级任务。
func runOTATaskTimeoutWatcher(otaService *service.OTAService, interval time.Duration, done chan struct{}) {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			logger.Info("OTA task timeout watcher stopped")
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if _, err := otaService.FailTimedOutUpgradeTasks(ctx); err != nil {
				logger.Error("OTA task timeout sweep failed", zap.Error(err))
			}
			cancel()
		}
	}
}

// runOTAScheduler atomically claims due scheduled tasks. A task left pending
// by a process crash is reclaimable after five minutes.
func runOTAScheduler(db *pgxpool.Pool, otaService *service.OTAService, done chan struct{}) {
	run := func() {
		rows, err := db.Query(context.Background(), `
			WITH due AS (
				SELECT id FROM upgrade_tasks
				WHERE execute_mode = 'scheduled'
				  AND scheduled_at IS NOT NULL
				  AND scheduled_at <= NOW()
				  AND (status = 'scheduled' OR (status = 'pending' AND updated_at < NOW() - INTERVAL '5 minutes'))
				ORDER BY scheduled_at, id
				FOR UPDATE SKIP LOCKED
				LIMIT 20
			)
			UPDATE upgrade_tasks t
			SET status = 'pending', updated_at = NOW()
			FROM due
			WHERE t.id = due.id
			RETURNING t.id
		`)
		if err != nil {
			logger.Warn("OTA scheduler claim failed", zap.Error(err))
			return
		}
		var taskIDs []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err == nil {
				taskIDs = append(taskIDs, id)
			}
		}
		rows.Close()
		for _, taskID := range taskIDs {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			err := otaService.ExecuteTask(ctx, taskID)
			cancel()
			if err != nil {
				logger.Error("Scheduled OTA task execution failed", zap.Int64("task_id", taskID), zap.Error(err))
				_, _ = db.Exec(context.Background(), `
					UPDATE upgrade_tasks SET status = 'failed', notes = CONCAT_WS(E'\n', NULLIF(notes, ''), $2),
					completed_at = NOW(), updated_at = NOW() WHERE id = $1 AND status IN ('pending','running')
				`, taskID, "定时执行失败: "+err.Error())
			}
		}
		if len(taskIDs) > 0 {
			logger.Info("OTA scheduled tasks dispatched", zap.Int("count", len(taskIDs)))
		}
	}

	run()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			logger.Info("OTA scheduler stopped")
			return
		case <-ticker.C:
			run()
		}
	}
}

func startMinimalServer(cfg *config.Config) {
	router := setupRouterMinimal(cfg)
	serve(cfg, router)
}

func serve(cfg *config.Config, router *gin.Engine) {
	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.Server.Port),
		Handler:      router,
		ReadTimeout:  cfg.Server.ReadTimeout,
		WriteTimeout: cfg.Server.WriteTimeout,
	}

	go func() {
		logger.Info("HTTP server started", zap.Int("port", cfg.Server.Port))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatal("HTTP server error", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("Shutting down server...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("Server shutdown error", zap.Error(err))
	}

	logger.Info("Server stopped")
}

func initLogger(cfg *config.LogConfig) error {
	level := "info"
	if cfg != nil && cfg.Level != "" {
		level = cfg.Level
	}

	zapCfg := zap.NewProductionConfig()
	lvl, err := zap.ParseAtomicLevel(level)
	if err != nil {
		return err
	}
	zapCfg.Level = lvl
	zapCfg.OutputPaths = []string{"stdout"}
	zapCfg.ErrorOutputPaths = []string{"stderr"}

	return logger.Init(zapCfg)
}

func initDatabase(cfg *config.Config) (*pgxpool.Pool, error) {
	dsn := fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s timezone=UTC",
		cfg.Database.Host, cfg.Database.Port, cfg.Database.User,
		cfg.Database.Password, cfg.Database.Database, cfg.Database.SSLMode,
	)

	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}

	poolConfig.ConnConfig.Database = cfg.Database.Database
	poolConfig.MaxConns = int32(cfg.Database.MaxOpenConns)
	poolConfig.MinConns = int32(cfg.Database.MaxIdleConns)
	poolConfig.MaxConnLifetime = cfg.Database.ConnMaxLifetime
	poolConfig.MaxConnIdleTime = cfg.Database.ConnMaxIdleTime

	const maxRetries = 10
	for attempt := 1; attempt <= maxRetries; attempt++ {
		logger.Info("Database connecting",
			zap.String("host", cfg.Database.Host),
			zap.Int("port", cfg.Database.Port),
			zap.String("database", cfg.Database.Database),
			zap.String("user", cfg.Database.User),
			zap.String("sslmode", cfg.Database.SSLMode),
			zap.Int("attempt", attempt),
			zap.Int("maxRetries", maxRetries),
		)

		pool, err := pgxpool.NewWithConfig(context.Background(), poolConfig)
		if err != nil {
			logger.Warn("Database pool creation failed", zap.Error(err), zap.Int("attempt", attempt))
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := pool.Ping(ctx); err != nil {
			cancel()
			pool.Close()
			logger.Warn("Database ping failed", zap.Error(err), zap.Int("attempt", attempt))
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
			continue
		}

		var dbName string
		err = pool.QueryRow(ctx, "SELECT current_database()").Scan(&dbName)
		cancel()
		if err != nil {
			logger.Warn("Failed to get database name", zap.Error(err))
		} else {
			logger.Info("Database connected", zap.String("dbname", dbName))
		}
		return pool, nil
	}

	return nil, fmt.Errorf("database connection failed after %d attempts", maxRetries)
}

func initRedis(cfg *config.Config) (*redis.Client, error) {
	rdb := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})

	const maxRetries = 10
	for attempt := 1; attempt <= maxRetries; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := rdb.Ping(ctx).Err(); err != nil {
			cancel()
			logger.Warn("Redis ping failed", zap.Error(err), zap.Int("attempt", attempt))
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
			continue
		}
		cancel()
		logger.Info("Redis connected")
		return rdb, nil
	}

	rdb.Close()
	return nil, fmt.Errorf("redis connection failed after %d attempts", maxRetries)
}

type RouterDeps struct {
	RuntimeMonitor                *service.RuntimeMonitorService
	DB                            *pgxpool.Pool
	RDB                           *redis.Client
	JWTInstance                   *jwt.JWT
	JWTService                    *service.JWTService
	AuthHandler                   *handler.AuthHandler
	CaptchaHandler                *handler.CaptchaHandler
	StationHandler                *handler.StationHandler
	DeviceHandler                 *handler.DeviceHandler
	DebugHandler                  *handler.DeviceDebugHandler
	DebugService                  *service.DeviceDebugService
	DeviceClaimTransferHandler    *handler.DeviceClaimTransferHandler
	AlarmHandler                  *handler.AlarmHandler
	NotificationHandler           *handler.NotificationHandler
	NotifyPrefsHandler            *handler.NotifyPrefsHandler
	WeatherHandler                *handler.WeatherHandler
	GeocodeHandler                *handler.GeocodeHandler
	ModelHandler                  *handler.ModelHandler
	BatteryHandler                *handler.BatteryHandler
	EnergyScheduleHandler         *handler.EnergyScheduleHandler
	PermChecker                   *service.PermChecker
	AdminHandler                  *handler.AdminHandler
	OTAHandler                    *handler.OTAHandler
	HardwareRegistryHandler       *handler.HardwareRegistryHandler
	OTAService                    *service.OTAService
	JPushService                  *service.JPushService
	DashboardHandler              *handler.DashboardHandler
	AlertRuleHandler              *handler.AlertRuleHandler
	WorkOrderHandler              *handler.WorkOrderHandler
	ConfigHandler                 *handler.ConfigHandler
	EndpointMigration             *handler.EndpointMigrationHandler
	EmailTemplateHandler          *handler.EmailTemplateHandler
	UserOpLogHandler              *handler.UserOpLogHandler
	ParallelHandler               *handler.ParallelHandler
	OrganizationHandler           *handler.OrganizationHandler
	MemberLifecycleHandler        *handler.MemberLifecycleHandler
	InvitationHandler             *handler.InvitationHandler
	PipelineHealthHandler         *handler.PipelineHealthHandler
	DLQHandler                    *handler.DLQHandler
	UploadHandler                 *handler.UploadHandler
	NotifyPrefsRepo               *repository.NotifyPrefsRepository
	EmailService                  *service.EmailService
	AuthorizationContextValidator middleware.AuthorizationContextValidator
}

func setupRouter(cfg *config.Config, deps *RouterDeps) *gin.Engine {
	if cfg.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	router.MaxMultipartMemory = 8 << 20
	runtimeMonitor := deps.RuntimeMonitor
	if runtimeMonitor == nil {
		runtimeMonitor = service.NewRuntimeMonitorService(repository.NewRuntimeMonitorRepository(deps.DB, nil))
	}
	router.Use(middleware.RuntimeMonitor(runtimeMonitor))
	router.Use(customRecovery())
	router.Use(requestBodyLimit())
	router.Use(middleware.CORS(cfg.CORS.AllowedOrigins))
	router.Use(tracingMiddleware())
	// NOTE: RateLimit is NOT applied globally; internal routes are registered
	// before the rate-limited public group so device ingestion is never throttled.

	router.GET("/health", func(c *gin.Context) {
		status := gin.H{"status": "ok"}
		httpStatus := http.StatusOK
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		if deps.DB != nil {
			if err := deps.DB.Ping(ctx); err != nil {
				status["db"] = "error"
				httpStatus = http.StatusServiceUnavailable
			} else {
				status["db"] = "ok"
			}
		}
		if deps.RDB != nil {
			if err := deps.RDB.Ping(ctx).Err(); err != nil {
				status["redis"] = "error"
				httpStatus = http.StatusServiceUnavailable
			} else {
				status["redis"] = "ok"
			}
		}

		if httpStatus != http.StatusOK {
			status["status"] = "degraded"
		}
		c.JSON(httpStatus, status)
	})

	// ── Internal routes (NO rate limit) ──────────────────────────────
	// Device communication service calls these endpoints synchronously.
	// They must never be throttled, even under burst load.
	internalHandler := handler.NewInternalHandler(deps.DB, deps.RDB, deps.OTAService, deps.JPushService, nil, nil, deps.NotifyPrefsRepo, deps.EmailService)
	internalHandler.SetOTARecordTimeout(time.Duration(cfg.OTA.RecordTimeoutMinutes) * time.Minute)
	if deps.DebugService != nil {
		// 命令回执推进调试会话状态机（starting→active / stopping→stopped）
		internalHandler.SetDebugService(deps.DebugService)
	}

	internal := router.Group("/api/v1/internal").Use(middleware.InternalAuth(cfg.Backends.InternalKey))
	factoryCatalogToken := os.Getenv("FACTORY_CATALOG_TOKEN")
	factoryCatalogURL := os.Getenv("FACTORY_CATALOG_URL")
	router.POST("/api/v1/internal/factory-catalog/model", deps.ModelHandler.SyncFactoryModel(factoryCatalogToken))
	{
		internal.POST("/device-status", internalHandler.DeviceStatus)
		internal.POST("/device-info", internalHandler.DeviceInfo)
		internal.POST("/device-data", internalHandler.DeviceData)
		internal.POST("/device-data-batch", internalHandler.DeviceDataBatch)
		internal.POST("/device-cmd-status", internalHandler.DeviceCmdStatus)
		internal.POST("/device-cmd-result", internalHandler.DeviceCmdResult)
		internal.POST("/device-alarm", internalHandler.IngestAlarmV1)
		internal.POST("/parallel-state", internalHandler.IngestParallelV1)
		internal.POST("/three-phase", internalHandler.IngestThreePhaseV1)
		internal.POST("/ota-status", internalHandler.OTAStatus)
		internal.POST("/ota-cmd-ack", internalHandler.OTACmdAck)
		internal.POST("/ota-catalog", internalHandler.PanelOTACatalog)
		internal.POST("/panel-weather", internalHandler.PanelWeather)
	}

	// 固件文件下载（无需认证，设备直接访问 /firmware/xxx.bin）
	// 浣跨敤 http.ServeContent 鏇夸唬 Gin Static锛屼紭鍖栧ぇ鏂囦欢浼犺緭
	firmwareDir := config.FirmwareDataDir()
	if err := os.MkdirAll(firmwareDir, 0755); err != nil {
		panic("create firmware directory: " + err.Error())
	}
	firmwareRoot, err := os.OpenRoot(firmwareDir)
	if err != nil {
		panic("open firmware directory: " + err.Error())
	}
	// Gin 不为 GET 路由自动注册 HEAD，只注册 GET 时 HEAD 会落到 Gin 默认 404，
	// 使 curl -I / 客户端探测误判固件不存在；两者共用 handler（ServeContent 支持 HEAD）。
	serveFirmwareFile := func(c *gin.Context) {
		f, err := openFirmwareFile(firmwareRoot, c.Param("filepath"))
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil || stat.IsDir() {
			c.Status(http.StatusNotFound)
			return
		}
		c.Header("Content-Type", "application/octet-stream")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", stat.Name()))
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Accept-Ranges", "bytes")
		http.ServeContent(c.Writer, c.Request, stat.Name(), stat.ModTime(), f)
	}
	router.GET("/firmware/*filepath", serveFirmwareFile)
	router.HEAD("/firmware/*filepath", serveFirmwareFile)

	api := router.Group("/api/v1")
	// 动态 API 一律禁止缓存（浏览器/CDN），防止边缘缓存吐旧数据
	api.Use(middleware.NoStore)
	{
		// 防暴力破解：仅对认证类公开接口施加 IP 限流（rate=10/s, burst=20）。
		// 不再对整个 /api/v1 组限流——网关层已提供全局限流(100/s, burst=200)
		// 与 login 等路由级限流，此处对普通业务接口限流会造成正常流量被击穿。
		authRateLimit := middleware.RateLimitWith(10, 20)
		api.POST("/auth/login", authRateLimit, deps.AuthHandler.Login)
		api.POST("/auth/register", authRateLimit, deps.AuthHandler.Register)
		api.POST("/auth/send-code", authRateLimit, deps.AuthHandler.SendCode)
		api.POST("/auth/reset-password", authRateLimit, deps.AuthHandler.ResetPassword)
		api.POST("/auth/email-reset-password", authRateLimit, deps.AuthHandler.EmailResetPassword)
		api.POST("/auth/email-register", authRateLimit, deps.AuthHandler.EmailRegister)
		api.POST("/auth/email-login", authRateLimit, deps.AuthHandler.EmailLogin)
		api.POST("/auth/send-email-code", authRateLimit, deps.AuthHandler.SendEmailCode)
		api.POST("/auth/phone-code-login", authRateLimit, deps.AuthHandler.PhoneCodeLogin)
		api.POST("/auth/jverify-login", authRateLimit, deps.AuthHandler.JVerifyLogin)
		api.POST("/auth/email-code-login", authRateLimit, deps.AuthHandler.EmailCodeLogin)
		// refresh/context 需要已登录令牌，非暴力破解面，不限流（网关层已有保护）
		api.POST("/auth/refresh", deps.AuthHandler.RefreshToken)
		api.POST("/auth/context", deps.AuthHandler.AuthorizationContext)

		// 鍏叡鍙傝€冩暟鎹?(鏃犻渶璁よ瘉)
		api.GET("/timezones", func(c *gin.Context) {
			response.Success(c, timezone.GetTimezoneList())
		})
		api.GET("/geo/detect-region", deps.GeocodeHandler.DetectRegion)

		// 楠岃瘉鐮?API锛堟棤闇€璁よ瘉锛?
		captchaLimit := middleware.RateLimitWith(2, 5)
		api.GET("/captcha/generate", captchaLimit, deps.CaptchaHandler.GenerateCaptcha)
		api.POST("/captcha/verify", captchaLimit, deps.CaptchaHandler.VerifyCaptcha)

		// Invitation endpoints (accept is public, others require auth)
		api.POST("/invite/accept", deps.InvitationHandler.Accept)

		auth := api.Group("")
		auth.Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			if deps.HardwareRegistryHandler != nil {
				hardware := auth.Group("/hardware")
				hardware.GET("/board-types", deps.HardwareRegistryHandler.ListBoardTypes)
				hardware.POST("/board-types", deps.HardwareRegistryHandler.CreateBoardType)
				hardware.GET("/devices/:sn", deps.HardwareRegistryHandler.Get)
				hardware.GET("/devices/:sn/history", deps.HardwareRegistryHandler.History)
				hardware.POST("/devices/:sn/verify", deps.HardwareRegistryHandler.Verify)
				hardware.POST("/devices/:sn/corrections", deps.HardwareRegistryHandler.Correct)
				hardware.POST("/devices/:sn/service-changes", deps.HardwareRegistryHandler.ServiceChange)
				hardware.POST("/devices/:sn/freeze", deps.HardwareRegistryHandler.Freeze)
				hardware.POST("/imports", deps.HardwareRegistryHandler.StageImport)
				hardware.GET("/imports/:id", deps.HardwareRegistryHandler.GetImport)
				hardware.POST("/imports/:id/commit", deps.HardwareRegistryHandler.CommitImport)
			}
			authInv := auth.Group("/invitations")
			{
				authInv.POST("/create", deps.InvitationHandler.Create)
				authInv.POST("/accept", deps.InvitationHandler.Accept)
				authInv.GET("/list", deps.InvitationHandler.List)
				authInv.DELETE("/:id/revoke", deps.InvitationHandler.Revoke)
				authInv.GET("/:id/details", deps.InvitationHandler.Details)
				authInv.GET("/:id/copy-link", deps.InvitationHandler.CopyLink)
			}

			auth.POST("/auth/logout", deps.AuthHandler.Logout)
			auth.POST("/auth/change-password", deps.AuthHandler.ChangePassword)
			auth.GET("/auth/profile", deps.AuthHandler.GetProfile)
			auth.PUT("/auth/profile", deps.AuthHandler.UpdateProfile)
			auth.POST("/auth/send-phone-code", deps.AuthHandler.SendPhoneChangeCode)
			auth.POST("/auth/send-email-change-code", deps.AuthHandler.SendEmailChangeCode)
			auth.PUT("/auth/change-phone", deps.AuthHandler.ChangePhone)
			auth.PUT("/auth/change-email", deps.AuthHandler.ChangeEmail)

			auth.POST("/stations", deps.StationHandler.Create)
			auth.GET("/stations", deps.StationHandler.List)
			auth.GET("/stations/summary", deps.StationHandler.GetSummary)
			auth.GET("/stations/:id", deps.StationHandler.GetByID)
			auth.GET("/stations/:id/weather", deps.WeatherHandler.GetStationWeather)
			auth.PUT("/stations/:id", deps.StationHandler.Update)
			auth.PUT("/stations/:id/assign", deps.StationHandler.Assign)
			auth.DELETE("/stations/:id", deps.StationHandler.Delete)
			auth.GET("/stations/:id/statistics", deps.StationHandler.GetStatistics)
			auth.PUT("/stations/:id/devices/reorder", deps.DeviceHandler.ReorderDevices)
			// 电站排序：只能用 POST（PUT 树中 /stations/:id 通配符与静态段冲突）
			auth.POST("/stations/reorder", deps.StationHandler.ReorderStations)

			auth.GET("/geocode", deps.GeocodeHandler.Geocode)
			auth.GET("/geocode/reverse", deps.GeocodeHandler.ReverseGeocode)

			// ── Devices: static (collection-level) routes ──
			// All :sn wildcard routes are under /devices/by-sn/ to prevent
			// Gin wildcard-vs-static conflicts at the same path level.
			auth.GET("/devices", deps.DeviceHandler.List)
			auth.POST("/devices", deps.DeviceHandler.Create)
			auth.PUT("/devices/reorder", deps.DeviceHandler.ReorderDevicesGlobal)
			auth.POST("/devices/bind", deps.DeviceHandler.Bind)
			auth.POST("/devices/offline-logs", deps.DeviceHandler.UploadOfflineLogs)
			auth.POST("/devices/batch/control", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.DeviceHandler.BatchControl)
			auth.POST("/devices/add-to-station", deps.DeviceHandler.AddToStation)
			auth.GET("/devices/scan/local", deps.DeviceHandler.ScanLocal)
			auth.GET("/devices/unbind-requests", deps.DeviceHandler.GetUnbindRequests)
			auth.POST("/devices/unbind-requests/:id/approve", deps.DeviceHandler.ApproveUnbind)
			auth.POST("/devices/unbind-requests/:id/reject", deps.DeviceHandler.RejectUnbind)
			auth.POST("/devices/claim-code/generate", deps.DeviceClaimTransferHandler.GenerateClaimCode)
			auth.POST("/devices/claim-code/verify", deps.DeviceClaimTransferHandler.VerifyClaimCode)
			auth.GET("/devices/transfers/list", deps.DeviceClaimTransferHandler.ListTransfers)
			auth.POST("/devices/transfers/:id/approve", deps.DeviceClaimTransferHandler.ApproveTransfer)
			auth.POST("/devices/transfers/:id/reject", deps.DeviceClaimTransferHandler.RejectTransfer)
			auth.POST("/devices/transfers/:id/cancel", deps.DeviceClaimTransferHandler.CancelTransfer)
			auth.POST("/devices/batch-assign-installer", deps.DeviceHandler.BatchAssignInstaller)
			auth.POST("/devices/import-excel", deps.DeviceHandler.ImportExcel)
			auth.GET("/battery-profiles", deps.BatteryHandler.ListProfiles)
			auth.GET("/battery-profiles/:id", deps.BatteryHandler.GetProfile)
			auth.POST("/battery-profiles", deps.BatteryHandler.CreateProfile)

			// ── Devices: per-device (:sn wildcard) routes ──
			devBySN := auth.Group("/devices/by-sn")
			{
				devBySN.GET("/:sn", deps.DeviceHandler.GetDetail)
				devBySN.GET("/:sn/ip-location", deps.DeviceHandler.IPLocation)
				devBySN.GET("/:sn/realtime", deps.DeviceHandler.GetRealtimeData)
				devBySN.POST("/:sn/unbind", deps.DeviceHandler.Unbind)
				devBySN.DELETE("/:sn/unbind", deps.DeviceHandler.Unbind)
				devBySN.POST("/:sn/request-unbind", deps.DeviceHandler.RequestUnbind)
				devBySN.DELETE("/:sn", deps.DeviceHandler.DeleteDevice)
				devBySN.PUT("/:sn", deps.DeviceHandler.Update)
				devBySN.POST("/:sn/control", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.DeviceHandler.Control)
				devBySN.GET("/:sn/control-fields", deps.DeviceHandler.GetControlFields)
				devBySN.GET("/:sn/control-capabilities", deps.DeviceHandler.GetControlCapabilities)
				devBySN.GET("/:sn/control-state", deps.DeviceHandler.GetControlState)
				devBySN.GET("/:sn/commands", deps.DeviceHandler.GetCommands)
				devBySN.GET("/:sn/commands/history", deps.DeviceHandler.GetCommands)
				devBySN.GET("/:sn/telemetry", deps.DeviceHandler.GetTelemetry)
				devBySN.GET("/:sn/telemetry/export", deps.DeviceHandler.ExportTelemetry)
				devBySN.GET("/:sn/telemetry/export-excel", deps.DeviceHandler.ExportTelemetryExcel)
				devBySN.GET("/:sn/lifecycle", deps.DeviceHandler.GetLifecycleHistory)
				devBySN.GET("/:sn/history", deps.DeviceHandler.GetHistory)
				devBySN.GET("/:sn/alarms", deps.DeviceHandler.GetAlarms)
				devBySN.GET("/:sn/alarm-events", internalHandler.GetAlarmEvents)
				devBySN.GET("/:sn/parallel-state", internalHandler.GetParallelState)
				devBySN.GET("/:sn/diagnostics", deps.DeviceHandler.GetDiagnostics)
				devBySN.GET("/:sn/health-history", deps.DeviceHandler.GetHealthHistory)
				devBySN.GET("/:sn/config-schema", deps.DeviceHandler.GetConfigSchema)
				devBySN.GET("/:sn/three-phase", internalHandler.GetThreePhaseHistory)
				devBySN.GET("/:sn/statistics", deps.DeviceHandler.GetStatistics)
				devBySN.POST("/:sn/remove-from-station", deps.DeviceHandler.RemoveFromStation)
				devBySN.POST("/:sn/claim", deps.DeviceClaimTransferHandler.ClaimDevice)
				devBySN.POST("/:sn/request-transfer", deps.DeviceClaimTransferHandler.RequestTransfer)
				devBySN.POST("/:sn/assign-installer", deps.DeviceHandler.AssignInstaller)
				devBySN.DELETE("/:sn/installer", deps.DeviceHandler.RemoveInstaller)
				devBySN.GET("/:sn/battery-config", deps.BatteryHandler.GetDeviceConfig)
				devBySN.PUT("/:sn/battery-config", deps.BatteryHandler.BindDeviceConfig)
				devBySN.GET("/:sn/energy-schedule", deps.EnergyScheduleHandler.GetSchedule)
				devBySN.GET("/:sn/energy-schedule/advice", deps.EnergyScheduleHandler.GetAdvice)
				devBySN.GET("/:sn/energy-schedule/runs", deps.EnergyScheduleHandler.GetRuns)
				devBySN.PUT("/:sn/energy-schedule", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.EnergyScheduleHandler.UpdateSchedule)
				devBySN.POST("/:sn/control-overrides", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.EnergyScheduleHandler.CreateOverride)
				devBySN.GET("/:sn/control-overrides", deps.EnergyScheduleHandler.ListOverrides)
				devBySN.DELETE("/:sn/control-overrides/:id", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.EnergyScheduleHandler.CancelOverride)
				// ── 单设备调试模式 ──
				// 查看沿用设备数据归属；开关沿用 devices:control（与 /control 一致）
				devBySN.GET("/:sn/debug-session", deps.DebugHandler.GetSession)
				devBySN.POST("/:sn/debug-session", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.DebugHandler.StartSession)
				devBySN.DELETE("/:sn/debug-session/:id", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.DebugHandler.StopSession)
				devBySN.GET("/:sn/debug-samples", deps.DebugHandler.GetSamples)
			}

			auth.GET("/alarm-events/:id", internalHandler.GetAlarmEventDetail)

			auth.GET("/alarms", deps.AlarmHandler.List)
			auth.GET("/alarms/stats", deps.AlarmHandler.GetStats)
			auth.GET("/alarms/:id", deps.AlarmHandler.GetByID)
			auth.PUT("/alarms/:id/handle", deps.AlarmHandler.MarkHandled)
			auth.POST("/alarms/:id/acknowledge", deps.AlarmHandler.Acknowledge)
			auth.POST("/alarms/:id/ignore", deps.AlarmHandler.Ignore)
			auth.DELETE("/alarms/:id", deps.AlarmHandler.Delete)
			// Renamed to avoid wildcard conflict with DELETE /alarms/:id
			auth.DELETE("/alarms/clear-all", deps.AlarmHandler.ClearAll)
			// Renamed to avoid wildcard conflict with PUT /alarms/:id/handle
			auth.PUT("/alarms/mark-read", deps.AlarmHandler.MarkRead)

			// 閫氱煡绠＄悊
			auth.GET("/notifications", deps.NotificationHandler.List)
			auth.GET("/notifications/stats", deps.NotificationHandler.GetStats)
			// SSE 瀹炴椂鎺ㄩ€佺鐐癸紙蹇呴』鍦ㄥ弬鏁拌矾鐢变箣鍓嶆敞鍐岋級
			auth.GET("/notifications/stream", internalHandler.NotificationStream)
			auth.DELETE("/notifications/clear-all", deps.NotificationHandler.ClearAll)
			auth.DELETE("/notifications/:id", deps.NotificationHandler.Delete)

			// 用户通知偏好设置（分类×渠道×频率模型），推送前按此偏好过滤
			auth.GET("/notify-settings", deps.NotifyPrefsHandler.Get)
			auth.PUT("/notify-settings", deps.NotifyPrefsHandler.Update)

			registerModelRoutes(auth, deps.ModelHandler, deps.PermChecker)
			factoryCatalogView := middleware.RequirePermission(deps.PermChecker, "models", "view")
			auth.GET("/models/factory-catalog", factoryCatalogView, handler.FactoryCatalogRead(factoryCatalogURL, factoryCatalogToken, false))
			auth.GET("/models/factory-catalog/files/:fileId", factoryCatalogView, handler.FactoryCatalogRead(factoryCatalogURL, factoryCatalogToken, true))

			auth.GET("/dashboard/statistics", deps.DashboardHandler.GetStatistics)
			auth.GET("/dashboard/device-distribution", deps.DashboardHandler.GetDeviceDistribution)
			auth.GET("/dashboard/trend", deps.DashboardHandler.GetTrend)
			auth.GET("/dashboard/big-screen", deps.DashboardHandler.GetBigScreen)
			auth.GET("/dashboard/compare", deps.DashboardHandler.CompareDevices)
			auth.GET("/dashboard/energy-stats", deps.DashboardHandler.GetEnergyStats)
			auth.GET("/dashboard/energy-flow", deps.DashboardHandler.GetEnergyFlow)
			auth.GET("/dashboard/station-ranking", deps.DashboardHandler.GetStationRanking)
			auth.GET("/dashboard/sse", deps.DashboardHandler.SSE)

			auth.GET("/alert-rules", deps.AlertRuleHandler.List)
			auth.GET("/alert-rules/:id", deps.AlertRuleHandler.GetByID)
			auth.POST("/alert-rules", deps.AlertRuleHandler.Create)
			auth.PUT("/alert-rules/:id", deps.AlertRuleHandler.Update)
			auth.DELETE("/alert-rules/:id", deps.AlertRuleHandler.Delete)

			auth.GET("/work-orders", deps.WorkOrderHandler.List)
			// 帮助中心配置（system_configs 表 help_center key，登录即可）
			auth.GET("/config/help-center", deps.ConfigHandler.GetHelpCenter)
			// 用户操作历史聚合端点（user_operation_logs + device_cmd_logs + device_upgrades）
			auth.GET("/op-logs", deps.UserOpLogHandler.List)
			// Renamed to avoid wildcard conflict with GET /work-orders/:id
			auth.GET("/work-order-stats", deps.WorkOrderHandler.GetStatistics)
			auth.GET("/work-order-templates", deps.WorkOrderHandler.ListTemplates)
			auth.POST("/work-orders", deps.WorkOrderHandler.Create)
			auth.GET("/work-orders/:id", deps.WorkOrderHandler.GetByID)
			auth.PUT("/work-orders/:id", deps.WorkOrderHandler.Update)
			auth.PATCH("/work-orders/:id", deps.WorkOrderHandler.Update)
			auth.PATCH("/work-orders/:id/status", deps.WorkOrderHandler.Update)
			auth.POST("/work-orders/:id/escalate", deps.WorkOrderHandler.Escalate)
			auth.POST("/work-orders/:id/attachments", deps.WorkOrderHandler.UploadAttachments)
			auth.GET("/work-orders/:id/attachments/:attachmentId", deps.WorkOrderHandler.DownloadAttachment)
			auth.DELETE("/work-orders/:id", deps.WorkOrderHandler.Delete)

			// 文件上传
			auth.POST("/upload/avatar", deps.UploadHandler.UploadAvatar)
			auth.POST("/upload/station-image", deps.UploadHandler.UploadStationImage)
		}

		requireAdmin := middleware.RequirePermission(deps.PermChecker, "admin", "manage")
		adminGroup := api.Group("/admin").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator), requireAdmin)
		{
			adminGroup.GET("/users", deps.AdminHandler.ListUsers)
			adminGroup.GET("/users/:id", deps.AdminHandler.GetUser)
			adminGroup.PUT("/users/:id/toggle", deps.AdminHandler.ToggleUserStatus)

			adminGroup.GET("/models", deps.AdminHandler.ListAllModels)

			adminGroup.GET("/logs", deps.AdminHandler.GetAuditLogs)
			adminGroup.GET("/logs/export", deps.AdminHandler.ExportAuditLogs)
			adminGroup.GET("/system-health", deps.AdminHandler.GetSystemHealth)
			adminGroup.GET("/runtime-monitor", handler.RuntimeMonitorHandler(runtimeMonitor))
			adminGroup.GET("/system-config", deps.AdminHandler.GetSystemConfig)
			adminGroup.PATCH("/system-config", deps.AdminHandler.UpdateSystemConfig)
			if deps.EndpointMigration != nil {
				deps.EndpointMigration.RegisterAdmin(adminGroup)
			}
			adminGroup.POST("/push-announcement", deps.NotificationHandler.PushAnnouncement)

			adminGroup.GET("/metrics", deps.AdminHandler.GetMetrics)
			adminGroup.GET("/operation-stats", deps.AdminHandler.GetOperationStats)

			// Organization-based role permission management
			adminGroup.GET("/permission-codes", deps.AdminHandler.ListAllPermissionCodes)
			adminGroup.GET("/organizations/:orgId/roles", deps.AdminHandler.ListOrgRoles)
			adminGroup.GET("/organizations/:orgId/role-permissions/:roleCode", deps.AdminHandler.ListOrgRolePermissions)
			adminGroup.PUT("/organizations/:orgId/role-permissions/:roleCode", deps.AdminHandler.UpdateOrgRolePermissions)
		}

		// 系统邮件模板管理（仅系统管理员）
		emailGroup := api.Group("/email").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator), requireAdmin)
		{
			emailGroup.GET("/templates", deps.EmailTemplateHandler.List)
			emailGroup.PUT("/templates/:key", deps.EmailTemplateHandler.Update)
			emailGroup.POST("/test", deps.EmailTemplateHandler.SendTest)
		}

		usersGroup := api.Group("/users").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			usersGroup.GET("", middleware.RequirePermission(deps.PermChecker, "users", "view"), deps.AdminHandler.ListUsers)
			usersGroup.POST("", middleware.RequirePermission(deps.PermChecker, "users", "create"), deps.AdminHandler.CreateUser)
			usersGroup.GET("/:id", deps.AdminHandler.GetUser)
			usersGroup.PATCH("/:id", middleware.RequirePermission(deps.PermChecker, "users", "edit"), deps.AdminHandler.UpdateUser)
			usersGroup.DELETE("/:id", middleware.RequirePermission(deps.PermChecker, "users", "delete"), deps.AdminHandler.DeleteUser)
			usersGroup.PUT("/:id/toggle", middleware.RequirePermission(deps.PermChecker, "users", "edit"), deps.AdminHandler.ToggleUserStatus)
			usersGroup.PUT("/:id/password", middleware.RequirePermission(deps.PermChecker, "users", "edit"), deps.AdminHandler.ResetUserPassword)
		}

		parallelGroup := api.Group("/parallel-groups").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			parallelGroup.GET("", deps.ParallelHandler.List)
			parallelGroup.GET("/:id", deps.ParallelHandler.Get)
			parallelGroup.POST("", deps.ParallelHandler.Create)
			parallelGroup.PUT("/:id", deps.ParallelHandler.Update)
			parallelGroup.PATCH("/:id", deps.ParallelHandler.Update)
			parallelGroup.DELETE("/:id", deps.ParallelHandler.Delete)
			parallelGroup.POST("/:id/sync", deps.ParallelHandler.Sync)
		}

		orgGroup := api.Group("/organizations").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			orgGroup.POST("", deps.OrganizationHandler.Create)
			orgGroup.GET("", deps.OrganizationHandler.List)
			orgGroup.GET("/hierarchy", deps.OrganizationHandler.GetOrgHierarchy)
			orgGroup.GET("/:id", deps.OrganizationHandler.GetByID)
			orgGroup.PUT("/:id", deps.OrganizationHandler.Update)
			orgGroup.DELETE("/:id", deps.OrganizationHandler.Delete)
			orgGroup.POST("/:id/move", deps.OrganizationHandler.Move)
			orgGroup.PATCH("/:id/status", deps.OrganizationHandler.ToggleStatus)
			orgGroup.GET("/:id/tree", deps.OrganizationHandler.GetTree)
			orgGroup.GET("/:id/members", deps.MemberLifecycleHandler.ListMembers)
			orgGroup.GET("/:id/quota", deps.OrganizationHandler.GetOrgQuota)
			orgGroup.PUT("/:id/quota", deps.OrganizationHandler.SetOrgQuota)
			orgGroup.POST("/:id/join", deps.OrganizationHandler.JoinOrg)
			orgGroup.POST("/:id/approve-join", deps.OrganizationHandler.ApproveJoin)
		}

		// My organizations (current user's org memberships)
		myGroup := api.Group("/my").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			myGroup.GET("/organizations", deps.OrganizationHandler.MyOrganizations)
		}

		// Member Lifecycle Management APIs
		authMembers := api.Group("/members").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			// Member management (authenticated users with org permissions)
			authMembers.POST("/add", deps.MemberLifecycleHandler.AddMember)
			authMembers.PUT("/memberships/:id/update", deps.MemberLifecycleHandler.UpdateMembership)
			authMembers.DELETE("/memberships/:id/remove", deps.MemberLifecycleHandler.RemoveMember)
			authMembers.PATCH("/memberships/:id/deactivate", deps.MemberLifecycleHandler.DeactivateMember)
			authMembers.PATCH("/memberships/:id/reactivate", deps.MemberLifecycleHandler.ReactivateMember)
			authMembers.PUT("/memberships/:id/role", deps.MemberLifecycleHandler.UpdateMemberRole)

			// Cross-organization transfer (approval-based)
			authMembers.POST("/transfer/initiate", deps.MemberLifecycleHandler.TransferInitiate)
			authMembers.POST("/transfer/accept", deps.MemberLifecycleHandler.TransferAccept)
			authMembers.POST("/transfer/reject", deps.MemberLifecycleHandler.TransferReject)
			authMembers.GET("/transfers/list", deps.MemberLifecycleHandler.ListTransfers)
			authMembers.POST("/transfers/batch-accept", deps.MemberLifecycleHandler.BatchAcceptTransfers)
			authMembers.POST("/transfers/batch-reject", deps.MemberLifecycleHandler.BatchRejectTransfers)

			// Look up registered users by email (for member add/transfer flows)
			authMembers.GET("/users/by-email", deps.MemberLifecycleHandler.GetUserByEmail)

			// Bulk operations (admin privileges recommended)
			authMembers.POST("/bulk-add", deps.MemberLifecycleHandler.BulkAdd)
			authMembers.POST("/bulk-transfer", deps.MemberLifecycleHandler.BulkTransfer)
		}

		// APP version checks must work before a user session exists. Keep this
		// endpoint outside the authenticated OTA management group.
		api.GET("/ota/app/check", deps.OTAHandler.CheckAppUpdate)
		// 公开下载页展示最新已发布版本；同样不允许携带用户上下文。
		api.GET("/ota/app/latest", deps.OTAHandler.GetLatestAppRelease)
		// 公开站点配置：客户端/下载页启动时拉取域名等部署相关信息，
		// 避免在构建期硬编码，便于迁移部署环境。
		api.GET("/config/public", deps.ConfigHandler.GetPublicConfig)
		if deps.EndpointMigration != nil {
			deps.EndpointMigration.RegisterPublic(api)
		}

		otaGroup := api.Group("/ota").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			otaGroup.GET("/devices/:sn/preflight", middleware.RequirePermission(deps.PermChecker, "devices", "view"), deps.OTAHandler.Preflight)
			if deps.HardwareRegistryHandler != nil {
				otaGroup.GET("/firmware/:id/board-types", deps.HardwareRegistryHandler.GetFirmwareBoards)
				otaGroup.PUT("/firmware/:id/board-types", deps.HardwareRegistryHandler.SetFirmwareBoards)
				otaGroup.GET("/compatibility-windows", deps.HardwareRegistryHandler.ListCompatibilityWindows)
				otaGroup.POST("/compatibility-windows", deps.HardwareRegistryHandler.CreateCompatibilityWindow)
			}
			otaGroup.GET("/hardware-versions", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.ListHardwareVersions)
			otaGroup.POST("/hardware-versions", middleware.RequirePermission(deps.PermChecker, "ota", "create"), deps.OTAHandler.CreateHardwareVersion)
			otaGroup.PUT("/firmware/:id/hardware-versions", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.UpdateFirmwareHardwareVersions)
			// 闇€瑕佹潈闄愮殑绠＄悊鎺ュ彛
			otaGroup.GET("/firmware", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.ListFirmware)
			otaGroup.GET("/firmware/:id", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetFirmware)
			otaGroup.POST("/firmware", middleware.RequirePermission(deps.PermChecker, "ota", "create"), deps.OTAHandler.CreateFirmware)
			otaGroup.DELETE("/firmware/:id", middleware.RequirePermission(deps.PermChecker, "ota", "delete"), deps.OTAHandler.DeleteFirmwareDraft)
			// 发布生命周期
			otaGroup.POST("/firmware/:id/publish", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.PublishFirmware)
			otaGroup.PUT("/firmware/:id/rollout", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.UpdateFirmwareRollout)
			otaGroup.POST("/firmware/:id/disable", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.DisableFirmware)
			// 鍗囩骇绠＄悊锛堟浛浠ｆ棫 /tasks锛?
			otaGroup.GET("/upgrades/dashboard", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetUpgradeDashboard)
			otaGroup.POST("/upgrades/push", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.GET("/upgrades/firmware/:firmwareId", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetFirmwareUpgradeDetails)
			otaGroup.POST("/upgrades/retry", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.RetryUpgrade)
			otaGroup.POST("/upgrades/cancel", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.CancelUpgrade)
			otaGroup.DELETE("/upgrades/firmware/:firmwareId", deps.OTAHandler.LegacyPackageRetired)

			// 鍗囩骇鍖呯鐞?
			otaGroup.GET("/packages", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.ListUpgradePackages)
			otaGroup.GET("/packages/:id", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetUpgradePackage)
			otaGroup.POST("/packages", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.PUT("/packages/:id", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.DELETE("/packages/:id", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.PATCH("/packages/:id/publish", deps.OTAHandler.LegacyPackageRetired)
			// NOTE: POST /packages (collection create) conflicts with any static
			// sub-route at POST method, so push is at /upgrades/push-package.
			otaGroup.POST("/upgrades/push-package", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.POST("/packages/:id/rollback", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.GET("/packages/:id/details", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetPackageUpgradeDetails)

			// 鍗囩骇浠诲姟绠＄悊锛堟柊缁熶竴鎺ュ彛锛?
			otaGroup.GET("/tasks", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.ListUpgradeTasks)
			otaGroup.POST("/tasks", middleware.RequirePermission(deps.PermChecker, "ota", "create"), deps.OTAHandler.CreateUpgradeTask)
			// NOTE: /tasks/:id wildcard conflicts with static sub-routes,
			// so stats uses /task-stats at the ota group level.
			otaGroup.GET("/task-stats", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetTaskStats)
			otaGroup.GET("/tasks/:id", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetUpgradeTask)
			otaGroup.POST("/tasks/:id/execute", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.ExecuteUpgradeTask)
			otaGroup.POST("/tasks/:id/cancel", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.CancelUpgradeTask)
			otaGroup.POST("/tasks/:id/retry", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.RetryUpgradeTask)
			otaGroup.DELETE("/tasks/:id", middleware.RequirePermission(deps.PermChecker, "ota", "delete"), deps.OTAHandler.DeleteUpgradeTask)
			otaGroup.GET("/tasks/:id/devices", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetUpgradeTaskDevices)

			// NOTE: /firmware/:id wildcard conflicts with static sub-routes,
			// so device/package queries use /by-device and /by-package.
			otaGroup.GET("/firmware/by-device", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetDevicesByFirmware)
			otaGroup.GET("/firmware/by-package", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.GetUpgradePackageDevices)
			otaGroup.GET("/firmware/:id/task-candidates", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.ListFirmwareTaskCandidates)

			// APP绔帴鍙ｏ紙鎵€鏈夌櫥褰曠敤鎴峰彲璁块棶锛?
			otaGroup.GET("/check/:sn", deps.OTAHandler.CheckUpdate)
			// APP端本地 OTA 固件元数据（路由仅传 firmware_id，页面按 ID 拉取）
			otaGroup.GET("/firmware-info/:id", deps.OTAHandler.GetFirmwareInfoForApp)
			// 独立模块固件升级
			otaGroup.GET("/devices/:sn/firmware-overview", middleware.RequirePermission(deps.PermChecker, "devices", "view"), deps.OTAHandler.GetDeviceFirmwareOverview)
			otaGroup.GET("/devices/:sn/firmware-resources", middleware.RequirePermission(deps.PermChecker, "devices", "view"), deps.OTAHandler.GetPublishedFirmwareResources)
			otaGroup.POST("/trigger", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.OTAHandler.TriggerIndependentOTA)
			otaGroup.POST("/firmware/rollback", middleware.RequirePermission(deps.PermChecker, "devices", "control"), deps.OTAHandler.RollbackIndependentFirmware)
			otaGroup.POST("/resend/:sn", deps.OTAHandler.ResendUpgradeCommand)
			otaGroup.GET("/devices/:sn/status", deps.OTAHandler.GetDeviceOTAStatus)
			otaGroup.GET("/history", middleware.RequirePermission(deps.PermChecker, "devices", "view"), deps.OTAHandler.GetAuthorizedUpgradeHistory)
			otaGroup.GET("/devices/:sn/history", middleware.RequirePermission(deps.PermChecker, "devices", "view"), deps.OTAHandler.GetDeviceFirmwareHistory)
			otaGroup.POST("/devices/:sn/local-ota-result", deps.OTAHandler.ReportLocalOTAResult)
			otaGroup.GET("/app/packages", deps.OTAHandler.AppListUpgradePackages)
			otaGroup.POST("/app/packages/install", deps.OTAHandler.LegacyPackageRetired)
			otaGroup.GET("/devices/:sn/package-upgrade/:packageId", deps.OTAHandler.GetDevicePackageUpgradeInfo)
			otaGroup.GET("/devices/:sn/upgrade-packages", deps.OTAHandler.ListDeviceUpgradePackages)
			otaGroup.GET("/available-packages/:sn", deps.OTAHandler.GetAvailablePackages)
			otaGroup.POST("/rollback", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.LegacyPackageRetired)
			otaGroup.POST("/rollback-to-published", deps.OTAHandler.LegacyPackageRetired)

			// App鐗堟湰绠＄悊
			otaGroup.GET("/app/versions", middleware.RequirePermission(deps.PermChecker, "ota", "view"), deps.OTAHandler.ListAppVersions)
			otaGroup.POST("/app/versions", middleware.RequirePermission(deps.PermChecker, "ota", "create"), deps.OTAHandler.CreateAppVersion)
			otaGroup.DELETE("/app/versions/:id", middleware.RequirePermission(deps.PermChecker, "ota", "delete"), deps.OTAHandler.DeleteAppVersion)
			otaGroup.PUT("/app/versions/:id/rollout", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.UpdateAppVersionRollout)
			otaGroup.POST("/app/versions/:id/rollback", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.RollbackAppVersion)
			otaGroup.POST("/app/versions/:id/restore", middleware.RequirePermission(deps.PermChecker, "ota", "control"), deps.OTAHandler.RestoreAppVersion)
		}

		// Pipeline Health & DLQ Management APIs (Task 11, 12, 13)
		pipelineHealthGroup := api.Group("/system").Use(middleware.Auth(deps.JWTService, deps.AuthorizationContextValidator))
		{
			// Task 11: Pipeline health aggregation endpoints
			pipelineHealthGroup.GET("/pipeline-health", deps.PipelineHealthHandler.GetPipelineHealth)
			pipelineHealthGroup.GET("/pipeline-metrics", deps.PipelineHealthHandler.GetPipelineMetrics)

			// Task 12: DLQ management endpoints
			// NOTE: wildcard :id routes are under /dlq/messages/ to avoid
			// Gin wildcard vs static segment conflict (e.g. :id vs retry-all).
			pipelineHealthGroup.GET("/dlq", deps.DLQHandler.List)
			pipelineHealthGroup.GET("/dlq/stats", deps.DLQHandler.Stats)
			pipelineHealthGroup.POST("/dlq/retry-all", deps.DLQHandler.RetryAll)
			pipelineHealthGroup.DELETE("/dlq/all", deps.DLQHandler.Clear)
			pipelineHealthGroup.POST("/dlq/messages/:id/retry", deps.DLQHandler.Retry)
			pipelineHealthGroup.DELETE("/dlq/messages/:id", deps.DLQHandler.Delete)

			// Task 13: SSE pipeline health stream (implemented in ws_handler.go)
			// SSE 由 EventSource 访问，无法携带 Authorization 头，故该路由单独
			// 使用 AuthWithQueryToken（额外接受 token 查询参数）；
			// 其余 /system 路由仍走组级 Auth，鉴权行为不变。
			pipelineHealthSSE := api.Group("/system")
			pipelineHealthSSE.GET("/pipeline-health/stream",
				middleware.AuthWithQueryToken(deps.JWTService, deps.AuthorizationContextValidator),
				deps.PipelineHealthHandler.PipelineHealthSSE())
		}

		// 调试采样 SSE（EventSource 同样带不了 Authorization 头）：
		// 单独注册在 auth 组之外并显式挂 AuthWithQueryToken——组级 Auth 会先执行并 401，
		// 因此不能放进 devBySN 组。设备数据归属校验由服务层 authorize 兜住，与
		// GET /devices/by-sn/:sn/debug-samples 一致。
		debugStream := api.Group("/devices/by-sn")
		debugStream.GET("/:sn/debug-stream",
			middleware.AuthWithQueryToken(deps.JWTService, deps.AuthorizationContextValidator),
			deps.DebugHandler.StreamSamples)
	}

	// Static file serving for uploads
	uploadDir := "/data/uploads"
	os.MkdirAll(uploadDir, 0755)
	router.Static("/uploads", uploadDir)

	return router
}

// firmwareStagingDir 是上传过程中的暂存目录（相对固件根目录）。
// 其中的文件尚未通过校验，绝不可对外提供。
const firmwareStagingDir = ".staging"

func openFirmwareFile(root *os.Root, requestPath string) (*os.File, error) {
	name := strings.TrimPrefix(strings.TrimSpace(requestPath), "/")
	if name == "" {
		return nil, os.ErrNotExist
	}
	if name == firmwareStagingDir || strings.HasPrefix(name, firmwareStagingDir+"/") {
		return nil, os.ErrNotExist
	}
	return root.Open(name)
}

func requestBodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		const (
			defaultLimit          = int64(2 << 20)
			firmwareUploadLimit   = int64(201 << 20)
			appPackageUploadLimit = int64(201 << 20)
			workOrderUploadLimit  = int64(51 << 20)
		)
		limit := defaultLimit
		path := c.Request.URL.Path
		if c.Request.Method == http.MethodPost && path == "/api/v1/ota/firmware" {
			limit = firmwareUploadLimit
		} else if c.Request.Method == http.MethodPost && path == "/api/v1/hardware/imports" {
			limit = int64(32 << 20) // JSON staging, capped independently at 10,000 rows.
		} else if c.Request.Method == http.MethodPost && path == "/api/v1/ota/app/versions" {
			// App 安装包上传：版本号与摘要由服务端解析，文件体积可达上百 MB。
			limit = appPackageUploadLimit
		} else if c.Request.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/work-orders/") && strings.HasSuffix(path, "/attachments") {
			limit = workOrderUploadLimit
		}
		if c.Request.ContentLength > limit {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"code": -1, "message": "request body too large"})
			return
		}
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

func setTimezone(tz string) error {
	// 缁熶竴浣跨敤 UTC 浣滀负鏈嶅姟绔椂鍖? 鍓嶇鏍规嵁绔欑偣 timezone 鍋氭湰鍦板寲鏄剧ず
	loc, err := time.LoadLocation("UTC")
	if err != nil {
		return fmt.Errorf("invalid timezone UTC: %w", err)
	}
	time.Local = loc
	os.Setenv("TZ", "UTC")
	return nil
}

func customRecovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if r := recover(); r != nil {
				c.Set("runtime_panic", true)
				logger.Error("Request panic recovered", zap.String("request_id", c.GetString("request_id")),
					zap.String("route", c.FullPath()), zap.ByteString("stack", debug.Stack()))
				c.AbortWithStatus(http.StatusInternalServerError)
			}
		}()
		c.Next()
	}
}

func tracingMiddleware() gin.HandlerFunc {
	spanFn := telemetry.GinMiddleware("inv-api-server")
	return func(c *gin.Context) {
		ctx, end := spanFn(c.Request.Context(), c.Request.Method, c.FullPath())
		c.Request = c.Request.WithContext(ctx)
		c.Next()
		end(c.Writer.Status())
	}
}

func setupRouterMinimal(cfg *config.Config) *gin.Engine {
	if cfg.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	router.Use(gin.Recovery())
	// 浣跨敤閰嶇疆鐨?CORS origins锛屾垨榛樿浠呭厑璁?localhost
	corsOrigins := cfg.CORS.AllowedOrigins
	if len(corsOrigins) == 0 {
		corsOrigins = []string{"http://localhost:5173", "http://localhost:3000"}
	}
	router.Use(middleware.CORS(corsOrigins))

	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "db": false})
	})

	router.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": -1, "message": "Database not available, please ensure PostgreSQL and Redis are running"})
	})

	return router
}

// runPipelineHealthPing writes the API server health status to Redis every 30 seconds
func runPipelineHealthPing(rdb *redis.Client, done chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Wait for Redis connection to be ready
	time.Sleep(2 * time.Second)

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	logger.Info("Pipeline health ping started for API server")
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if err := rdb.Set(ctx, "pipeline:health:api", "ok", 60*time.Second).Err(); err != nil {
				logger.Warn("Failed to write pipeline health ping", zap.Error(err))
			}
		}
	}
}
