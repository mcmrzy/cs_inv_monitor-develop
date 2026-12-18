// Package main is the entry point for inv-device-server, the device communication service.
//
// Responsibilities:
//   - MQTT client management (connect/disconnect, command sending, OTA status relay)
//   - Kafka consumer for protocol parsing (telemetry) and alert processing
//   - Device online/offline status synchronization via Redis heartbeat
//   - Internal API for inv-api-server to query device status and send commands
//   - Model metadata loading for protocol field mapping
//
// Dependencies: PostgreSQL, Redis, MQTT Broker (EMQX), Kafka
// Listens on: :8081
// Health endpoint: GET /health (includes Redis & MQTT status)
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"inv-device-server/internal/config"
	"inv-device-server/internal/mqtt"
	"inv-device-server/internal/repository"
	"inv-device-server/internal/service"
	"inv-device-server/pkg/logger"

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

	// 环境变量覆盖 config.yaml 中的空值（viper 优先级问题）
	if broker := os.Getenv("MQTT_BROKER"); broker != "" {
		cfg.MQTT.Broker = broker
	}
	if port := os.Getenv("MQTT_PORT"); port != "" {
		if p, err := strconv.Atoi(port); err == nil {
			cfg.MQTT.Port = p
		}
	}
	if cid := os.Getenv("MQTT_CLIENT_ID"); cid != "" {
		cfg.MQTT.ClientID = cid
	}
	if u := os.Getenv("MQTT_USERNAME"); u != "" {
		cfg.MQTT.Username = u
	}
	if p := os.Getenv("MQTT_PASSWORD"); p != "" {
		cfg.MQTT.Password = p
	}
	if insecure := os.Getenv("MQTT_TLS_INSECURE"); insecure == "true" {
		cfg.MQTT.TLSInsecure = true
	}
	if skipVerify := os.Getenv("MQTT_TLS_SKIP_VERIFY"); skipVerify == "true" {
		cfg.MQTT.TLSSkipVerify = true
	}

	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "[FATAL] %v\n", err)
		os.Exit(1)
	}

	if err := setTimezone(cfg.Timezone); err != nil {
		fmt.Printf("Failed to set timezone: %v\n", err)
		os.Exit(1)
	}

	if err := logger.Init(&cfg.Log); err != nil {
		fmt.Printf("Failed to init logger: %v\n", err)
		os.Exit(1)
	}
	defer logger.Sync()

	logger.Info("Starting device server...", zap.String("timezone", cfg.Timezone))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Kafka consumer graceful shutdown WaitGroup (assigned when Kafka is enabled)
	var kafkaWaitGroupRef *sync.WaitGroup

	db, err := initDatabase(cfg)
	if err != nil {
		logger.Fatal("Failed to init database", zap.Error(err))
	}
	defer db.Close()

	rdb, err := initRedis(cfg)
	if err != nil {
		logger.Fatal("Failed to init redis", zap.Error(err))
	}
	defer rdb.Close()

	hub := mqtt.NewHub(rdb)

	// 创建共享的设备状态管理器：MQTT 层和 Kafka 消费层使用同一实例
	// 必须在 Hub 初始化之前创建，以便注入到 Hub 中作为状态查询的唯一数据源
	stateManager := service.NewDeviceStateManager(rdb, cfg.Backends.APIServer, cfg.Backends.InternalKey)

	// 将状态管理器注入到 Hub：统一状态写入路径（MQTT 层通过 stateManager 而非直接操作 Redis）
	hub.SetStateManager(stateManager)
	hub.SetOnlineSNsFunc(stateManager.GetOnlineDeviceSNs)

	// Initialize Redis health monitor for degradation mode and auto-recovery
	redisHealthMonitor := service.NewRedisHealthMonitor(rdb, func() {
		logger.Info("Redis recovered, triggering heartbeat rebuild...")
		go stateManager.RebuildOnlineSet(ctx)
	})
	redisHealthMonitor.Start()
	defer redisHealthMonitor.Stop()

	// Rebuild online device set from existing heartbeat keys (startup reconciliation)
	if err := stateManager.RebuildOnlineSet(ctx); err != nil {
		logger.Warn("Failed to rebuild online set on startup", zap.Error(err))
	}

	var mqttClient *mqtt.Client
	if cfg.MQTT.Broker != "" {
		mqttClient = mqtt.NewClient(&cfg.MQTT, hub)
		bindingKey, keyErr := service.BindingSigningKey(os.Getenv("BINDING_SIGNING_KEY_HEX"))
		if keyErr != nil {
			logger.Fatal("Invalid binding signing configuration", zap.Error(keyErr))
		}
		if bindingKey != nil {
			bindingService := service.NewDeviceBindingStateService(repository.NewDeviceRepository(db), mqttClient, bindingKey)
			bindingService.Start(ctx)
			mqttClient.SetBindingQueryHandler(bindingService.Enqueue)
			logger.Info("Signed binding state responder enabled", zap.Int("key_id", 1))
		}
		catalogService := service.NewPanelRPCService(cfg.Backends.APIServer, cfg.Backends.InternalKey, mqttClient)
		catalogService.Start(ctx)
		mqttClient.SetPanelQueryHandler(catalogService.Enqueue)
		if err := mqttClient.Connect(ctx); err != nil {
			logger.Fatal("Failed to connect MQTT", zap.Error(err))
		}
		defer mqttClient.Disconnect()
	} else {
		logger.Info("MQTT broker not configured, skipping MQTT connection (command channel disabled)")
	}

	deviceRepo := repository.NewDeviceRepository(db)
	if cfg.Kafka.Enabled {
		schemaCtx, schemaCancel := context.WithTimeout(ctx, 5*time.Second)
		err := deviceRepo.CheckTelemetryDerivedSchema(schemaCtx)
		schemaCancel()
		if err != nil {
			logger.Fatal("Telemetry database schema is not ready", zap.Error(err))
		}
	}
	metaRepo := repository.NewMetadataRepository(deviceRepo)
	dataService := service.NewDataService(deviceRepo, metaRepo, hub, rdb, cfg.Backends.APIServer, cfg.Backends.InternalKey)

	// 启动健康心跳 ping（每 30s 发布一次）
	go stateManager.PublishHealthPing(ctx)

	// 创建告警消费者（MQTT 直连告警也需要此实例，即使 Kafka 未启用）
	var alertConsumer *service.AlertConsumer
	if cfg.Kafka.Enabled && len(cfg.Kafka.Brokers) > 0 {
		alertConsumer = service.NewAlertConsumer(
			cfg.Kafka.Brokers, cfg.Kafka.AlarmTopic, "inv-device-server-alerts", rdb, deviceRepo, cfg.Backends.APIServer, cfg.Backends.InternalKey)
	}

	// 注册 OTA 状态回调：MQTT 收到设备 OTA 状态后转发给 API Server
	if mqttClient != nil {
		mqttClient.SetOtaStatusHandler(dataService.HandleOTAStatus)
		mqttClient.SetOtaCmdAckHandler(dataService.HandleOTACmdAck)
		// 设备状态变更统一通过 DeviceStateManager 处理（内置防抖、状态转换、LWT 竞态条件处理）
		mqttClient.SetStatusChangeHandler(func(sn string, online bool) {
			if online {
				// 设备上线时，检查并下发离线命令队列中的积压命令
				go dataService.FlushPendingCommands(ctx, sn)
			}
			// 通过状态管理器统一处理状态变更（防抖 + 状态转换 + API 通知）
			if err := stateManager.HandleMQTTStatusChange(ctx, sn, online); err != nil {
				logger.Warn("Failed to handle MQTT status change",
					zap.String("sn", sn), zap.Bool("online", online), zap.Error(err))
			}
		})
		endpointRepo := repository.NewDeviceRepository(db)
		mqttClient.SetCmdResultHandler(func(sn string, payload []byte) {
			if receipt, ok := mqtt.DecodeEndpointReceipt(sn, payload); ok {
				storeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				if err := endpointRepo.RecordEndpointMigration(storeCtx, sn, receipt.Revision, receipt.Status); err != nil {
					logger.Warn("Endpoint migration receipt failed", zap.Error(err))
				}
				return
			}
			dataService.HandleCmdResult(sn, payload)
		})

		// 注册 MQTT 直连告警处理：alarm 主题消息直接 POST 到 api-server
		if alertConsumer != nil {
			mqttClient.SetAlarmHandler(func(sn string, payload []byte) {
				alertConsumer.HandleMQTTAlarm(sn, payload)
			})
		}
	}
	dataService.StartMetadataRefresh(ctx)

	// Start periodic online set reconciler (every 5 min, cleans stale entries)
	go stateManager.StartOnlineSetReconciler(ctx)

	if cfg.Kafka.Enabled {
		// 共享的 WaitGroup 用于 Kafka 消费者优雅关闭
		var kafkaWG sync.WaitGroup

		// 支持通过配置文件指定消费者组 ID，默认为 inv-device-server-parser
		consumerGroup := cfg.Kafka.ConsumerGroup
		if consumerGroup == "" {
			consumerGroup = "inv-device-server-parser"
		}

		protocolParser := service.NewProtocolParserWithWorkers(
			cfg.Kafka.Brokers, cfg.Kafka.TelemetryTopic, consumerGroup,
			deviceRepo, metaRepo, rdb, hub, cfg.Backends.APIServer, cfg.Backends.InternalKey,
			cfg.Kafka.WorkerCount)
		// 注入共享的状态管理器实例，确保 MQTT 层和 Kafka 消费层使用同一状态机
		protocolParser.SetStateManager(stateManager)
		protocolParser.SetWaitGroup(&kafkaWG)
		protocolParser.Start(ctx)
		go stateManager.PublishPipelineSamples(ctx, cfg.Kafka.Brokers, consumerGroup, cfg.Kafka.TelemetryTopic, cfg.Kafka.AlarmTopic)

		if alertConsumer != nil {
			alertConsumer.WithMetrics(stateManager.GetIngestMetrics())
			alertConsumer.SetWaitGroup(&kafkaWG)
			alertConsumer.Start(ctx)
		}

		// 将 kafkaWG 通过闭包传递给 shutdown 逻辑（下面使用）
		kafkaWaitGroupRef = &kafkaWG

		logger.Info("Kafka consumers started (protocol parser + alert consumer)",
			zap.Strings("brokers", cfg.Kafka.Brokers),
			zap.String("telemetry_topic", cfg.Kafka.TelemetryTopic),
			zap.String("alarm_topic", cfg.Kafka.AlarmTopic))
	} else {
		logger.Warn("Kafka is disabled! No data will be processed. Enable Kafka to use EMQX Bridge mode.")
	}

	if metaRepo != nil {
		if err := metaRepo.LoadAllModels(ctx); err != nil {
			logger.Error("Failed to load model metadata", zap.Error(err))
		} else {
			logger.Info("Model metadata loaded successfully")
		}
	}

	router := setupRouter(cfg, dataService, stateManager, rdb, mqttClient)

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

	cancel()

	// 等待 Kafka 消费者完成当前消息处理（最多等待 15s）
	if kafkaWaitGroupRef != nil {
		logger.Info("Waiting for Kafka consumers to finish (max 15s)...")
		done := make(chan struct{})
		go func() {
			kafkaWaitGroupRef.Wait()
			close(done)
		}()
		select {
		case <-done:
			logger.Info("Kafka consumers stopped gracefully")
		case <-time.After(15 * time.Second):
			logger.Warn("Kafka consumer shutdown timed out after 15s, proceeding with server stop")
		}
	}

	logger.Info("Server stopped")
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

	poolConfig.MaxConns = int32(cfg.Database.MaxOpenConns)
	poolConfig.MinConns = int32(cfg.Database.MaxIdleConns)
	poolConfig.MaxConnLifetime = cfg.Database.ConnMaxLifetime
	poolConfig.MaxConnIdleTime = cfg.Database.ConnMaxIdleTime

	var pool *pgxpool.Pool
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

		pool, err = pgxpool.NewWithConfig(context.Background(), poolConfig)
		if err != nil {
			logger.Warn("Database pool creation failed",
				zap.Int("attempt", attempt),
				zap.Int("maxRetries", maxRetries),
				zap.Error(err))
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := pool.Ping(ctx); err != nil {
			cancel()
			pool.Close()
			logger.Warn("Database ping failed",
				zap.Int("attempt", attempt),
				zap.Int("maxRetries", maxRetries),
				zap.Error(err))
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
			continue
		}
		cancel()

		logger.Info("Database connected successfully")
		return pool, nil
	}

	return nil, fmt.Errorf("database connection failed after %d attempts: %w", maxRetries, err)
}

func initRedis(cfg *config.Config) (*redis.Client, error) {
	rdb := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.Redis.Host, cfg.Redis.Port),
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := rdb.Ping(ctx).Err(); err != nil {
		return nil, err
	}

	logger.Info("Redis connected")
	return rdb, nil
}

func setupRouter(cfg *config.Config, dataService *service.DataService, stateManager *service.DeviceStateManager, rdb *redis.Client, mqttClients ...*mqtt.Client) *gin.Engine {
	if cfg.Server.Mode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	router.Use(gin.Recovery())

	router.GET("/health", func(c *gin.Context) {
		status := gin.H{"status": "ok"}
		httpStatus := http.StatusOK
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		if rdb != nil {
			if err := rdb.Ping(ctx).Err(); err != nil {
				status["redis"] = "error"
				httpStatus = http.StatusServiceUnavailable
			} else {
				status["redis"] = "ok"
			}
			mqttStatus, err := rdb.Get(ctx, "mqtt:broker:health").Result()
			if err != nil || mqttStatus != "ok" {
				status["mqtt"] = "error"
				status["status"] = "degraded"
				httpStatus = http.StatusServiceUnavailable
			} else {
				status["mqtt"] = "ok"
			}
		}

		stats := dataService.GetMQTTStats()
		status["mqtt_clients"] = stats.OnlineClients

		// Add extended health metrics
		healthMetrics := stateManager.GetHealthMetrics(ctx)
		if healthMetrics.KafkaLag >= 0 {
			status["kafka_lag"] = healthMetrics.KafkaLag
		} else {
			status["kafka_lag"] = nil
		}
		status["dlq_pending"] = healthMetrics.DLQPending
		status["uptime_seconds"] = int64(healthMetrics.UptimeSecs)

		c.JSON(httpStatus, status)
	})

	router.GET("/metrics", func(c *gin.Context) {
		stats := dataService.GetMQTTStats()
		c.Header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

		var builder strings.Builder

		// Write MQTT stats
		builder.WriteString("# HELP inv_device_mqtt_online_clients Number of online MQTT device clients\n")
		builder.WriteString("# TYPE inv_device_mqtt_online_clients gauge\n")
		builder.WriteString(fmt.Sprintf("inv_device_mqtt_online_clients %d\n", stats.OnlineClients))

		builder.WriteString("# HELP inv_device_mqtt_cmd_sent Total MQTT commands sent\n")
		builder.WriteString("# TYPE inv_device_mqtt_cmd_sent counter\n")
		builder.WriteString(fmt.Sprintf("inv_device_mqtt_cmd_sent %d\n", stats.CmdSent))

		// Write IngestMetrics in Prometheus format
		ingestMetrics := stateManager.GetIngestMetrics()
		if ingestMetrics != nil {
			builder.WriteString(ingestMetrics.PrometheusFormat())
		}

		// Write Kafka consumer lag and DLQ metrics
		healthMetrics := stateManager.GetHealthMetrics(c.Request.Context())
		builder.WriteString("# HELP inv_kafka_consumer_lag_total Total Kafka consumer lag across all partitions\n")
		builder.WriteString("# TYPE inv_kafka_consumer_lag_total gauge\n")
		if healthMetrics.KafkaLag >= 0 {
			builder.WriteString(fmt.Sprintf("inv_kafka_consumer_lag_total %d\n", healthMetrics.KafkaLag))
		}

		builder.WriteString("# HELP inv_dlq_pending_messages_total Pending messages in dead letter queue\n")
		builder.WriteString("# TYPE inv_dlq_pending_messages_total gauge\n")
		builder.WriteString(fmt.Sprintf("inv_dlq_pending_messages_total %d\n", healthMetrics.DLQPending))

		builder.WriteString("# HELP inv_service_uptime_seconds Service uptime in seconds\n")
		builder.WriteString("# TYPE inv_service_uptime_seconds counter\n")
		builder.WriteString(fmt.Sprintf("inv_service_uptime_seconds %.0f\n", healthMetrics.UptimeSecs))

		c.String(http.StatusOK, builder.String())
	})

	// 内部认证中间件：校验 X-Internal-Key
	internalAuth := func() gin.HandlerFunc {
		key := cfg.Backends.InternalKey
		return func(c *gin.Context) {
			if key == "" {
				c.Next()
				return
			}
			if c.GetHeader("X-Internal-Key") != key {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
				return
			}
			c.Next()
		}
	}

	api := router.Group("/api/v1").Use(internalAuth())
	{
		api.POST("/device/:sn/endpoint-migration", func(c *gin.Context) {
			if cfg.Backends.InternalKey == "" || len(mqttClients) == 0 || mqttClients[0] == nil {
				c.Status(http.StatusServiceUnavailable)
				return
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
			var envelope mqtt.EndpointEnvelope
			if c.ShouldBindJSON(&envelope) != nil {
				c.Status(http.StatusBadRequest)
				return
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
			defer cancel()
			if err := mqttClients[0].PublishEndpointMigration(ctx, c.Param("sn"), envelope); err != nil {
				c.Status(http.StatusBadGateway)
				return
			}
			c.Status(http.StatusAccepted)
		})
		api.GET("/device/:sn/online", func(c *gin.Context) {
			sn := c.Param("sn")
			online := dataService.IsDeviceOnline(sn)
			c.JSON(http.StatusOK, gin.H{
				"sn":     sn,
				"online": online,
			})
		})

		api.GET("/device/:sn/data", func(c *gin.Context) {
			ctx := c.Request.Context()
			sn := c.Param("sn")

			data, err := dataService.GetRealtimeFromRedis(ctx, sn)
			if err != nil || data == nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "device not found or no data"})
				return
			}
			c.JSON(http.StatusOK, data)
		})

		api.POST("/device/:sn/command", func(c *gin.Context) {
			sn := c.Param("sn")

			// 读取完整 body，OTA 命令需要原始 JSON 直接转发
			rawBody, err := io.ReadAll(c.Request.Body)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "failed to read body"})
				return
			}

			var req struct {
				Command        string                 `json:"command"`
				Action         string                 `json:"action"`
				Params         map[string]interface{} `json:"params"`
				QueueIfOffline *bool                  `json:"queue_if_offline"`
			}
			if err := json.Unmarshal(rawBody, &req); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}

			// OTA 命令使用 "action" 字段，兼容处理
			cmdType := req.Command
			if cmdType == "" {
				cmdType = req.Action
			}

			if !dataService.IsDeviceOnline(sn) {
				// 设备离线时，将 OTA 命令入队，设备上线后自动发送
				if mqtt.IsOtaCommand(cmdType) && (req.QueueIfOffline == nil || *req.QueueIfOffline) {
					if err := dataService.QueueCommand(sn, cmdType, rawBody); err != nil {
						logger.Error("Failed to queue offline OTA command",
							zap.String("sn", sn), zap.String("cmd", cmdType), zap.Error(err))
						c.JSON(http.StatusInternalServerError, gin.H{"error": "设备离线且命令入队失败"})
						return
					}
					logger.Info("OTA command queued for offline device",
						zap.String("sn", sn), zap.String("cmd", cmdType))
					c.JSON(http.StatusAccepted, gin.H{
						"sn":      sn,
						"command": cmdType,
						"status":  "queued",
						"message": "设备离线，命令已入队等待设备上线",
					})
					return
				}
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "设备离线"})
				return
			}

			if err := dataService.SendCommand(sn, cmdType, req.Params, rawBody); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}

			c.JSON(http.StatusOK, gin.H{
				"sn":      sn,
				"command": cmdType,
				"status":  "sent",
			})
		})

		api.GET("/stats/mqtt", func(c *gin.Context) {
			stats := dataService.GetMQTTStats()
			c.JSON(http.StatusOK, stats)
		})
	}

	return router
}

func setTimezone(tz string) error {
	// 统一使用 UTC 作为服务端时区, 前端根据站点 timezone 做本地化显示
	loc, err := time.LoadLocation("UTC")
	if err != nil {
		return fmt.Errorf("invalid timezone UTC: %w", err)
	}
	time.Local = loc
	os.Setenv("TZ", "UTC")
	return nil
}
