package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/logger"
	"inv-api-server/pkg/response"
	"inv-api-server/pkg/timezone"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

type internalDeviceStatusRequest struct {
	SN     string `json:"sn"`
	Status int    `json:"status"`
}

type internalDeviceInfoRequest struct {
	SN              string  `json:"sn"`
	Model           string  `json:"model"`
	Manufacturer    string  `json:"manufacturer"`
	FirmwareARM     string  `json:"firmware_arm"`
	FirmwareESP     string  `json:"firmware_esp"`
	FirmwareDSP     string  `json:"firmware_dsp"`
	FirmwareBMS     string  `json:"firmware_bms"`
	Type            string  `json:"device_type"`
	RatedPower      int     `json:"rated_power"`
	RatedPowerW     int     `json:"rated_power_w"` // V2.1：协议原值 W（rated_power 列仅派生 kW）
	RatedVoltage    int     `json:"rated_voltage"`
	RatedFreq       float64 `json:"rated_frequency"`
	BatteryVoltage  float64 `json:"battery_nominal_voltage"`
	BatteryType     string  `json:"battery_type"`
	CellCount       int     `json:"cell_count"`
	TempSensorCount int     `json:"temp_sensor_count"`
	// V2.1 新增只读字段（096 迁移落库列，见 V2.1 文档第 7 节）
	Phase             string     `json:"phase"`
	InverterModule    string     `json:"inverter_module"`
	HardwareVersion   string     `json:"hardware_version"`
	BootloaderVersion string     `json:"bootloader_version"`
	AuthenticatedSN   string     `json:"authenticated_sn"`
	ReportedScope     string     `json:"reported_scope"`
	ReportedBoardCode string     `json:"reported_board_code"`
	ReportedBoardUID  string     `json:"reported_board_uid"`
	ReportedAt        *time.Time `json:"reported_at"`
}

type internalDeviceDataRequest struct {
	SN             string                 `json:"sn"`
	Topic          string                 `json:"topic"`
	Data           map[string]interface{} `json:"data"`
	DailyPV        float64                `json:"daily_pv"`
	TotalPV        float64                `json:"total_pv"`
	DailyCharge    float64                `json:"daily_charge"`
	TotalCharge    float64                `json:"total_charge"`
	DailyDischarge float64                `json:"daily_discharge"`
	TotalDischarge float64                `json:"total_discharge"`
	DailyLoad      float64                `json:"daily_load"`
	TotalLoad      float64                `json:"total_load"`
	RuntimeHours   float64                `json:"runtime_hours"`
	StationID      int64                  `json:"station_id"`
	Timestamp      int64                  `json:"timestamp"`
}

type internalDeviceCmdStatusRequest struct {
	SN        string `json:"sn"`
	Result    string `json:"result"`
	Cmd       string `json:"cmd"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

// NotificationService 通知服务接口，由 service 层实现。
// 在真实实现就绪前可传入 nil 以禁用通知回填和已读追踪。
type NotificationService interface {
	ListUnread(ctx context.Context, userID int64, limit int) ([]map[string]interface{}, error)
	MarkRead(ctx context.Context, userID int64, notificationID int64) error
}

// NotificationConfig SSE 推送配置
type NotificationConfig struct {
	SSEBufferSize     int // 每个客户端 channel 缓冲区大小
	MaxClientsPerUser int // 每用户最大连接数，超出时踢掉最早的
	CatchupLimit      int // 历史通知回填条数
}

func extractFloat(m map[string]interface{}, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch val := v.(type) {
			case float64:
				return val
			case float32:
				return float64(val)
			case int:
				return float64(val)
			case int64:
				return float64(val)
			case json.Number:
				f, _ := val.Float64()
				return f
			}
		}
	}
	return 0
}

func extractString(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

// defaultNotificationConfig 默认配置
func defaultNotificationConfig() *NotificationConfig {
	return &NotificationConfig{
		SSEBufferSize:     32,
		MaxClientsPerUser: 10,
		CatchupLimit:      20,
	}
}

// sseHubEvent SSE Hub 内部事件
type sseHubEvent struct {
	subscribe bool
	userID    int64
	clientID  string
	ch        chan<- string
}

// sseClientEntry SSE 客户端条目
type sseClientEntry struct {
	id string
	ch chan<- string
}

// sseNotification SSE 通知载荷
type sseNotification struct {
	ID        int64                  `json:"id,omitempty"`
	Type      string                 `json:"type"`
	Title     string                 `json:"title"`
	Content   string                 `json:"content"`
	DeviceSN  string                 `json:"deviceSn,omitempty"`
	CreatedAt string                 `json:"createdAt"`
	Data      map[string]interface{} `json:"data,omitempty"`
}

type InternalHandler struct {
	db               internalHandlerDB
	hardwareRegistry *repository.HardwareRegistryRepository
	protocolV1       protocolV1Store
	rdb              *redis.Client
	otaService       *service.OTAService
	jpushService     *service.JPushService
	notifyPrefs      *repository.NotifyPrefsRepository
	emailService     *service.EmailService
	// SSE multi-client broadcast: map[user_id][]sseClientEntry
	sseClientsByUser map[int64][]sseClientEntry
	sseClientsMu     sync.RWMutex
	sseHub           chan sseHubEvent
	notifySvc        NotificationService
	notifyCfg        *NotificationConfig
	// otaRecordTimeout 单条升级记录(device_upgrades)的静默超时阈值，按 updated_at
	// 判定。默认 20 分钟，可由 main 按 ota.record_timeout_minutes 覆盖。
	otaRecordTimeout time.Duration
	// debugService 单设备调试会话状态机：set_debug_telemetry 命令回执推进
	// starting→active / stopping→stopped；可为 nil（调试功能未装配时）。
	debugService *service.DeviceDebugService
}

func NewInternalHandler(db *pgxpool.Pool, rdb *redis.Client, otaService *service.OTAService, jpushService *service.JPushService, notifySvc NotificationService, notifyCfg *NotificationConfig, notifyPrefs *repository.NotifyPrefsRepository, emailService *service.EmailService) *InternalHandler {
	if notifyCfg == nil {
		notifyCfg = defaultNotificationConfig()
	}
	var handlerDB internalHandlerDB
	if db != nil {
		handlerDB = db
	}
	h := &InternalHandler{
		db:               handlerDB,
		rdb:              rdb,
		otaService:       otaService,
		jpushService:     jpushService,
		notifyPrefs:      notifyPrefs,
		emailService:     emailService,
		sseClientsByUser: make(map[int64][]sseClientEntry),
		sseHub:           make(chan sseHubEvent, 256),
		notifySvc:        notifySvc,
		notifyCfg:        notifyCfg,
		otaRecordTimeout: defaultOTARecordTimeout,
	}
	if db != nil {
		h.protocolV1 = &postgresProtocolV1Store{db: db}
		h.hardwareRegistry = repository.NewHardwareRegistryRepository(db)
	}
	go h.runSSEHub()
	return h
}

// defaultOTARecordTimeout 单条升级记录的默认静默超时。
// 采集器↔主控 UART 仅 9600 baud，arm/dsp 走 IAP 串口升级本身就要 5–8 分钟
// （256KB 约 4.6 分钟纯传输 + 擦除/握手重试），阈值必须留足余量。
const defaultOTARecordTimeout = 20 * time.Minute

// SetOTARecordTimeout 覆盖单条升级记录的静默超时阈值（<=0 保持默认）。
func (h *InternalHandler) SetOTARecordTimeout(d time.Duration) {
	if d > 0 {
		h.otaRecordTimeout = d
	}
}

// SetDebugService 注入调试会话状态机（命令回执推进）。
func (h *InternalHandler) SetDebugService(ds *service.DeviceDebugService) {
	h.debugService = ds
}

// isOTAUpgradeRecordStale 判定一条 upgrading 记录是否已静默超时。
//
// 依据 updated_at 而非 started_at：设备每次上报进度都会刷新 updated_at，因此
// 仍在正常推进的升级不会被误判；started_at 只在首次置位、永不刷新（重试时还会
// 被清空），拿它判超时会让 arm/dsp 这类慢速 IAP 升级在中途被判失败，而记录一旦
// 变成 failed，设备随后的成功回报会被 `WHERE status='upgrading'` 守卫静默丢弃
// —— 表现为「设备已升级成功、后台永久显示失败」。
func isOTAUpgradeRecordStale(updatedAt time.Time, timeout time.Duration, now time.Time) bool {
	if timeout <= 0 {
		return false
	}
	return now.Sub(updatedAt) > timeout
}

// runSSEHub SSE Hub 主循环，单 goroutine 串行处理订阅/退订，避免 map 并发竞争
func (h *InternalHandler) runSSEHub() {
	for event := range h.sseHub {
		h.sseClientsMu.Lock()
		if event.subscribe {
			clients := h.sseClientsByUser[event.userID]

			// 踢掉最早的同类型客户端（防止僵尸连接堆积）
			if len(clients) >= h.notifyCfg.MaxClientsPerUser {
				evicted := clients[0]
				clients = clients[1:]
				// 向被踢掉的客户端发送断开信号（非阻塞）
				select {
				case evicted.ch <- "event: disconnect\ndata: {\"reason\":\"too_many_connections\"}\n\n":
				default:
				}
			}

			h.sseClientsByUser[event.userID] = append(clients, sseClientEntry{
				id: event.clientID,
				ch: event.ch,
			})
		} else {
			clients := h.sseClientsByUser[event.userID]
			for i, c := range clients {
				if c.id == event.clientID {
					clients[i] = clients[len(clients)-1]
					h.sseClientsByUser[event.userID] = clients[:len(clients)-1]
					break
				}
			}
			if len(h.sseClientsByUser[event.userID]) == 0 {
				delete(h.sseClientsByUser, event.userID)
			}
		}
		h.sseClientsMu.Unlock()
	}
}

// subscribeSSE 向 Hub 注册客户端（非阻塞）
func (h *InternalHandler) subscribeSSE(userID int64, clientID string, ch chan<- string) {
	select {
	case h.sseHub <- sseHubEvent{subscribe: true, userID: userID, clientID: clientID, ch: ch}:
	default:
		log.Printf("[SSE] Hub channel full, dropping subscribe for user %d", userID)
	}
}

// unsubscribeSSE 从 Hub 移除客户端（非阻塞）
func (h *InternalHandler) unsubscribeSSE(userID int64, clientID string) {
	select {
	case h.sseHub <- sseHubEvent{subscribe: false, userID: userID, clientID: clientID}:
	default:
		log.Printf("[SSE] Hub channel full, dropping unsubscribe for user %d", userID)
	}
}

func (h *InternalHandler) DeviceStatus(c *gin.Context) {
	var req internalDeviceStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" {
		response.Error(c, 400, "sn is required")
		return
	}

	logger.Info("DeviceStatus called",
		zap.String("sn", req.SN),
		zap.Int("status", req.Status),
		zap.Bool("internal_authenticated", c.GetHeader("X-Internal-Key") != ""),
		zap.String("ua", c.GetHeader("User-Agent")))

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 查询设备当前状态，判断是否发生状态变化
	var oldStatus int
	var userID int64
	var stationID sql.NullInt64
	if err := h.db.QueryRow(ctx,
		`SELECT COALESCE(status, 0), user_id, station_id FROM devices WHERE sn = $1`, req.SN,
	).Scan(&oldStatus, &userID, &stationID); err != nil {
		logger.Warn("DeviceStatus: failed to query device state, using defaults",
			zap.String("sn", req.SN), zap.Error(err))
	}

	// 状态转换决策已由 inv_device_server 的 DeviceStateManager 处理
	// 此处直接使用请求中的状态值
	newStatus := req.Status

	_, err := h.db.Exec(ctx, `
		UPDATE devices SET
			status = $2::smallint,
			last_online_at = CASE WHEN $2::smallint = 1 THEN NOW() ELSE last_online_at END,
			updated_at = NOW()
		WHERE sn = $1
	`, req.SN, newStatus)
	if err != nil {
		logger.Error("InternalDeviceStatus failed", zap.String("sn", req.SN), zap.Error(err))
		response.Error(c, 500, "update device status failed")
		return
	}

	// 电站状态按站内设备实况推导（有在线/故障设备为 1，否则为 0）：
	// 设备上报离线时不能把电站强写为 1，否则全离线电站会永远卡在"正常"
	if _, err := h.db.Exec(ctx, `
		UPDATE stations SET
			status = CASE WHEN EXISTS (
				SELECT 1 FROM devices d
				WHERE d.station_id = stations.id AND d.deleted_at IS NULL AND d.status IN (1, 2)
			) THEN 1 ELSE 0 END,
			updated_at = NOW()
		WHERE deleted_at IS NULL
		AND id IN (SELECT station_id FROM devices WHERE sn = $1 AND station_id IS NOT NULL)
	`, req.SN); err != nil {
		logger.Warn("DeviceStatus: failed to sync station status", zap.String("sn", req.SN), zap.Error(err))
	}

	// 设备状态变化时，插入通知记录（带 120 秒冷却期，防止状态抖动产生大量重复通知）
	if oldStatus != newStatus && userID > 0 {
		logger.Info("DeviceStatus: state change detected",
			zap.String("sn", req.SN),
			zap.Int("old_status", oldStatus),
			zap.Int("new_status", newStatus),
			zap.Int64("user_id", userID),
			zap.Int64("station_id", stationID.Int64))

		notifyType := "device_online"
		title := "设备重新上线"
		content := "设备 " + req.SN + " 已上线"
		if newStatus == 0 {
			notifyType = "device_offline"
			title = "设备离线"
			content = "设备 " + req.SN + " 已离线"
		} else if newStatus == 2 || (newStatus == 1 && oldStatus == 2) {
			// 故障和故障恢复通知由 DeviceAlarm 路径统一生成（通过 alarms 表 + SSE 广播）
			// 此处只更新设备状态，不插入 notifications 表，避免与 DeviceAlarm 路径重复
			notifyType = ""
		}

		logger.Info("DeviceStatus: notification type determined",
			zap.String("sn", req.SN),
			zap.String("notify_type", notifyType),
			zap.String("title", title),
			zap.String("content", content))

		// notifyType 为空时表示不生成通知（如故障恢复由 DeviceAlarm 路径统一处理）
		if notifyType != "" {
			// 冷却期检查：120 秒内同一设备同类型通知不重复写入
			var exists bool
			if err := h.db.QueryRow(ctx,
				`SELECT EXISTS(SELECT 1 FROM notifications WHERE device_sn=$1 AND notify_type=$2 AND created_at > NOW() - INTERVAL '120 seconds')`,
				req.SN, notifyType,
			).Scan(&exists); err != nil {
				logger.Warn("DeviceStatus: failed to check notification dedup",
					zap.String("sn", req.SN), zap.Error(err))
			}
			logger.Info("DeviceStatus: dedup check result",
				zap.String("sn", req.SN),
				zap.String("notify_type", notifyType),
				zap.Bool("exists", exists))
			if exists {
				response.Success(c, gin.H{"status": "ok", "notify_dedup": true})
				return
			}

			var sid int64
			if stationID.Valid {
				sid = stationID.Int64
			}
			if _, err := h.db.Exec(ctx, `
				INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, NOW())
			`, req.SN, sid, userID, notifyType, title, content); err != nil {
				logger.Warn("DeviceStatus: failed to insert notification",
					zap.String("sn", req.SN), zap.String("notify_type", notifyType), zap.Error(err))
			} else {
				logger.Info("DeviceStatus: notification inserted to database",
					zap.String("sn", req.SN),
					zap.String("notify_type", notifyType),
					zap.Int64("user_id", userID),
					zap.Int64("station_id", sid))
			}

			// 通过 SSE 实时推送通知给前端
			logger.Info("DeviceStatus: broadcasting SSE notification",
				zap.String("sn", req.SN),
				zap.String("notify_type", notifyType),
				zap.Int64("user_id", userID))
			h.broadcastNotification(userID, notifyType, title, content, req.SN)

			// JPush/邮件 推送通知给 APP 端（按用户通知偏好过滤，通知入库与 SSE 不受偏好影响）
			pushTitle := "设备上线"
			pushContent := fmt.Sprintf("设备 %s 已上线", req.SN)
			if notifyType == "device_offline" {
				pushTitle = "设备离线"
				pushContent = fmt.Sprintf("设备 %s 已离线", req.SN)
			}
			logger.Info("DeviceStatus: sending push notification",
				zap.String("sn", req.SN),
				zap.String("notify_type", notifyType),
				zap.String("push_title", pushTitle),
				zap.String("push_content", pushContent))
			h.sendPushNotification(ctx, notifyType, req.SN, pushTitle, pushContent, 0, nil)
		}
	}

	response.Success(c, gin.H{"status": "ok"})
}

func (h *InternalHandler) pushRealtimeData(ctx context.Context, sn string, data map[string]interface{}) {
	if h.rdb == nil {
		return
	}

	data["_sn"] = sn
	data["_updated_at"] = time.Now().UTC().Format(time.RFC3339)

	payload, err := json.Marshal(data)
	if err != nil {
		return
	}

	cacheKey := "realtime:latest:" + sn
	hashKey := "realtime:fields:" + sn
	pipe := h.rdb.Pipeline()
	pipe.Set(ctx, cacheKey, payload, 10*time.Minute)

	// Field-level cache: use HSET for O(1) retrieval via HGETALL (replaces per-field SET keys)
	fieldValues := make([]interface{}, 0, len(data)*2)
	now := time.Now().UTC().Unix()
	for k, v := range data {
		if k == "_sn" || k == "_updated_at" {
			continue
		}
		fieldBytes, _ := json.Marshal(map[string]interface{}{"v": v, "ts": now})
		fieldValues = append(fieldValues, k, string(fieldBytes))
	}
	if len(fieldValues) > 0 {
		pipe.HSet(ctx, hashKey, fieldValues...)
		pipe.Expire(ctx, hashKey, 10*time.Minute)
	}

	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("ERROR: Redis pipeline failed: %v", err)
	}

	pubChannel := "realtime:channel:" + sn
	_ = h.rdb.Publish(ctx, pubChannel, string(payload)).Err()

	// 通知 Dashboard SSE 订阅者：设备数据更新，触发仪表盘刷新
	_ = h.rdb.Publish(ctx, "dashboard:events", sn).Err()
}

func (h *InternalHandler) DeviceInfo(c *gin.Context) {
	var req internalDeviceInfoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" {
		response.Error(c, 400, "sn is required")
		return
	}
	if req.AuthenticatedSN != "" && req.AuthenticatedSN != req.SN {
		if h.hardwareRegistry != nil {
			ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
			err := h.hardwareRegistry.RecordIdentityConflict(ctx, req.AuthenticatedSN, "payload SN differs from authenticated session", "device_info payload_sn="+req.SN)
			cancel()
			if err != nil {
				logger.Error("record authenticated SN conflict failed", zap.Error(err))
				response.InternalError(c, "record identity conflict failed")
				return
			}
		}
		response.BadRequest(c, "authenticated device identity differs from payload SN")
		return
	}
	if req.ReportedScope == "" {
		req.ReportedScope = "legacy_system"
	}
	if req.ReportedScope != "legacy_system" && !model.HardwareTargetValid(req.ReportedScope) {
		response.BadRequest(c, "invalid reported_scope")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	reportedAt := time.Now().UTC()
	if req.ReportedAt != nil {
		reportedAt = req.ReportedAt.UTC()
	}
	boardCode := req.ReportedBoardCode
	if req.ReportedScope == "legacy_system" {
		boardCode = req.HardwareVersion
	}
	if h.hardwareRegistry == nil {
		response.InternalError(c, "hardware observation store unavailable")
		return
	}
	if err := h.hardwareRegistry.Observe(ctx, model.HardwareObservation{
		SN: req.SN, ReportedModel: req.Model, Scope: req.ReportedScope, ReportedBoardCode: boardCode,
		ReportedBoardUID: req.ReportedBoardUID, Source: "device_info", ReportedAt: reportedAt,
	}); err != nil {
		logger.Error("write device hardware observation failed", zap.String("sn", req.SN), zap.Error(err))
		response.Error(c, 500, "write device hardware observation failed")
		return
	}

	// 升级前基线必须在下面 upsert 之前读取：upsert 之后 devices 里已是设备本次
	// 上报的新版本，reconcile 的「版本是否变化」判定会退化成恒假而失效。
	oldARM, oldESP, oldDSP, oldBMS := h.deviceFirmwareVersions(ctx, req.SN)

	// 首次 INFO 也应写入型号 ID。面板初次绑定时同步旧的型号文本供现有查询使用。
	_, err := h.db.Exec(ctx, `
		INSERT INTO devices (
			sn, model, reported_model, model_id, manufacturer, firmware_arm, firmware_esp, firmware_dsp, firmware_bms, device_type,
			rated_power, rated_power_w, rated_voltage, rated_freq, battery_voltage, battery_type, cell_count, temp_sensor_count,
			phase, inverter_module, reported_hardware_version, bootloader_version, info_reported_at,
			user_id, status, last_online_at, created_at, updated_at
		)
		VALUES ($1, $2, $2,
			(SELECT id FROM device_models WHERE model_code = NULLIF($2::varchar, '') AND is_active AND lifecycle_status != 'retired'),
			$3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, NOW(), 0, 1, NOW(), NOW(), NOW())
		ON CONFLICT (sn) DO UPDATE SET
			reported_model = COALESCE(NULLIF(EXCLUDED.reported_model, ''), devices.reported_model),
			model = CASE
				WHEN devices.deleted_at IS NULL AND devices.model_id IS NULL AND EXCLUDED.model_id IS NOT NULL
					AND EXCLUDED.model IN ('PWR2KH12H1', '3KU', '6KU', '12KU') THEN EXCLUDED.model
				ELSE devices.model END,
			manufacturer = COALESCE(NULLIF(EXCLUDED.manufacturer, ''), devices.manufacturer),
			firmware_arm = COALESCE(NULLIF(EXCLUDED.firmware_arm, ''), devices.firmware_arm),
			firmware_esp = COALESCE(NULLIF(EXCLUDED.firmware_esp, ''), devices.firmware_esp),
			firmware_dsp = COALESCE(NULLIF(EXCLUDED.firmware_dsp, ''), devices.firmware_dsp),
			firmware_bms = COALESCE(NULLIF(EXCLUDED.firmware_bms, ''), devices.firmware_bms),
			device_type = COALESCE(NULLIF(EXCLUDED.device_type, ''), devices.device_type),
			rated_power = CASE
				WHEN devices.rated_power > 0 THEN devices.rated_power -- 已有值（含手工录入）：不覆盖
				WHEN EXCLUDED.rated_power_w > 0 THEN EXCLUDED.rated_power_w / 1000.0 -- V2.1：协议 W 派生 kW
				WHEN EXCLUDED.rated_power > 0 THEN EXCLUDED.rated_power -- 旧固件回退
				ELSE devices.rated_power END,
			rated_power_w = CASE WHEN EXCLUDED.rated_power_w > 0 THEN EXCLUDED.rated_power_w ELSE devices.rated_power_w END,
			rated_voltage = CASE WHEN EXCLUDED.rated_voltage > 0 THEN EXCLUDED.rated_voltage ELSE devices.rated_voltage END,
			rated_freq = CASE WHEN EXCLUDED.rated_freq > 0 THEN EXCLUDED.rated_freq ELSE devices.rated_freq END,
			battery_voltage = CASE WHEN EXCLUDED.battery_voltage > 0 THEN EXCLUDED.battery_voltage ELSE devices.battery_voltage END,
			battery_type = COALESCE(NULLIF(EXCLUDED.battery_type, ''), devices.battery_type),
			cell_count = CASE WHEN EXCLUDED.cell_count > 0 THEN EXCLUDED.cell_count ELSE devices.cell_count END,
			temp_sensor_count = CASE WHEN EXCLUDED.temp_sensor_count > 0 THEN EXCLUDED.temp_sensor_count ELSE devices.temp_sensor_count END,
			phase = COALESCE(NULLIF(EXCLUDED.phase, ''), devices.phase),
			inverter_module = COALESCE(NULLIF(EXCLUDED.inverter_module, ''), devices.inverter_module),
			reported_hardware_version = COALESCE(NULLIF(EXCLUDED.reported_hardware_version, ''), devices.reported_hardware_version),
			bootloader_version = COALESCE(NULLIF(EXCLUDED.bootloader_version, ''), devices.bootloader_version),
			info_reported_at = NOW(),
			model_id = CASE WHEN devices.deleted_at IS NULL THEN COALESCE(devices.model_id, EXCLUDED.model_id) ELSE devices.model_id END,
			status = CASE WHEN devices.status = 2 AND EXISTS (
				SELECT 1 FROM alarms WHERE alarms.device_sn = $1 AND alarms.alarm_level = 3 AND alarms.status = 0
			) THEN 2 ELSE 1 END,
			last_online_at = NOW(),
			updated_at = NOW()
	`, req.SN, req.Model, req.Manufacturer, req.FirmwareARM, req.FirmwareESP, req.FirmwareDSP, req.FirmwareBMS, req.Type,
		req.RatedPower, req.RatedPowerW, req.RatedVoltage, req.RatedFreq, req.BatteryVoltage, req.BatteryType, req.CellCount, req.TempSensorCount,
		req.Phase, req.InverterModule, req.HardwareVersion, req.BootloaderVersion)
	if err != nil {
		logger.Error("InternalDeviceInfo failed", zap.String("sn", req.SN), zap.Error(err))
		response.Error(c, 500, "upsert device info failed")
		return
	}

	// OTA 升级状态校验：设备上报新固件版本后，检查是否有进行中的升级。
	h.reconcileOTAStatus(ctx, req.SN, req.FirmwareARM, req.FirmwareESP, req.FirmwareDSP, req.FirmwareBMS, oldARM, oldESP, oldDSP, oldBMS)

	response.Success(c, gin.H{"status": "ok"})
}

// deviceFirmwareVersions 读取 devices 表当前记录的各芯片固件版本（升级前的基线）。
// 设备首次上报（该 SN 尚无记录）时返回空串：基线未知按空处理。
func (h *InternalHandler) deviceFirmwareVersions(ctx context.Context, sn string) (armV, espV, dspV, bmsV string) {
	err := h.db.QueryRow(ctx,
		`SELECT COALESCE(firmware_arm,''), COALESCE(firmware_esp,''), COALESCE(firmware_dsp,''), COALESCE(firmware_bms,'')
		FROM devices WHERE sn = $1`, sn,
	).Scan(&armV, &espV, &dspV, &bmsV)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.Warn("reconcileOTAStatus: failed to read old firmware versions",
			zap.String("sn", sn), zap.Error(err))
	}
	return armV, espV, dspV, bmsV
}

// reconcileOTAStatus 设备上线时自动校验 OTA 升级状态（best-effort，不阻塞正常响应）。
// oldXxx 为 upsert 前读取的各芯片版本基线，由调用方传入（见 InternalDeviceInfo）。
func (h *InternalHandler) reconcileOTAStatus(ctx context.Context, sn string, fwARM, fwESP, fwDSP, fwBMS, oldARM, oldESP, oldDSP, oldBMS string) {
	// 查询该设备所有 status='upgrading' 的升级记录
	rows, err := h.db.Query(ctx, `
		SELECT du.id, du.target_chip, COALESCE(fw.version, ''), du.started_at, COALESCE(du.upgrade_package_id, 0)
		FROM device_upgrades du
		LEFT JOIN firmware_versions fw ON du.firmware_id = fw.id
		WHERE du.device_sn = $1 AND du.status = 'upgrading'
	`, sn)
	if err != nil {
		logger.Warn("reconcileOTAStatus: query upgrading records failed",
			zap.String("sn", sn), zap.Error(err))
		return
	}
	defer rows.Close()

	type upgradeRecord struct {
		id         int64
		targetChip string
		version    string
		startedAt  time.Time
		packageID  int64
	}

	var records []upgradeRecord
	for rows.Next() {
		var r upgradeRecord
		if err := rows.Scan(&r.id, &r.targetChip, &r.version, &r.startedAt, &r.packageID); err != nil {
			continue
		}
		records = append(records, r)
	}

	if len(records) == 0 {
		return
	}

	for _, rec := range records {
		reported := chipVersion(rec.targetChip, fwARM, fwESP, fwDSP, fwBMS)
		oldVersion := chipVersion(rec.targetChip, oldARM, oldESP, oldDSP, oldBMS)

		result := decideReconcileResult(reported, rec.version, oldVersion, rec.startedAt, time.Now())

		switch result {
		case "success":
			var err error
			if h.otaService != nil {
				err = h.otaService.ReconcileDeviceUpgradeStatus(ctx, rec.id, "success", 100, "")
			} else {
				_, err = h.db.Exec(ctx, `
					UPDATE device_upgrades SET
						status = 'success', progress = 100, stage = 'succeeded',
						stage_progress = CASE WHEN stage_progress IS NOT NULL THEN 100 ELSE NULL END,
						overall_progress = CASE WHEN overall_progress IS NOT NULL THEN 100 ELSE NULL END,
						completed_at = NOW(), updated_at = NOW()
					WHERE id = $1 AND status = 'upgrading'
				`, rec.id)
			}
			if err != nil {
				logger.Warn("reconcileOTAStatus: update to success failed",
					zap.String("sn", sn), zap.Int64("id", rec.id), zap.Error(err))
				continue
			}
			logger.Info("reconcileOTAStatus: upgrade marked as success",
				zap.String("sn", sn), zap.String("chip", rec.targetChip),
				zap.String("reported", reported), zap.String("target", rec.version))

			// 更新设备对应芯片的固件版本
			h.updateDeviceFirmwareVersion(ctx, sn, rec.targetChip, reported)

			// 升级包模式：触发下一个芯片的级联升级
			if h.otaService != nil && rec.packageID > 0 {
				go func(pkgID int64) {
					bgCtx := context.Background()
					h.otaService.OnChipUpgradeComplete(bgCtx, sn, pkgID)
				}(rec.packageID)
			}

		case "failed":
			failureMessage := "固件版本未更新，升级可能失败"
			var err error
			if h.otaService != nil {
				err = h.otaService.ReconcileDeviceUpgradeStatus(ctx, rec.id, "failed", 0, failureMessage)
			} else {
				_, err = h.db.Exec(ctx, `
					UPDATE device_upgrades SET
						status = 'failed', error_message = $2, updated_at = NOW()
					WHERE id = $1 AND status = 'upgrading'
				`, rec.id, failureMessage)
			}
			if err != nil {
				logger.Warn("reconcileOTAStatus: update to failed failed",
					zap.String("sn", sn), zap.Int64("id", rec.id), zap.Error(err))
				continue
			}
			logger.Info("reconcileOTAStatus: upgrade marked as failed",
				zap.String("sn", sn), zap.String("chip", rec.targetChip),
				zap.String("reported", reported), zap.String("old", oldVersion))

		default:
			logger.Warn("reconcileOTAStatus: unable to determine upgrade status",
				zap.String("sn", sn), zap.String("chip", rec.targetChip),
				zap.String("reported", reported), zap.String("target", rec.version),
				zap.String("old", oldVersion))
		}
	}
}

// decideReconcileResult 判定一条 upgrading 记录在设备上报后的归宿。
// 返回 "success" / "failed" / ""（证据不足，保持原状）。
//
// oldVersion 必须是本次 upsert 之前 devices 表里的版本：调用方若在 upsert 之后
// 才读取，oldVersion 会等于 reported，"版本发生变化"这条分支恒为假，设备实际
// 升级成功却会被下面的超时分支误判成 failed。
func decideReconcileResult(reported, target, oldVersion string, startedAt, now time.Time) string {
	// A 9600-baud PCS transfer can exceed five minutes. Generic device info
	// cannot prove both register versions or PCS status. Await the task receipt.
	if otarelease.CVTEVersion(target) {
		return ""
	}
	if reported != "" && target != "" && matchFirmwareVersion(reported, target) {
		return "success"
	}
	if reported != "" && oldVersion != "" && reported != oldVersion {
		// 版本发生变化但无法精确匹配目标版本 → 大概率升级成功
		return "success"
	}
	if (reported == oldVersion || reported == "") && now.Sub(startedAt) > 5*time.Minute {
		// 版本未变化且已超过 5 分钟 → 升级可能失败
		return "failed"
	}
	return ""
}

// chipVersion 根据芯片类型返回对应的上报固件版本
func chipVersion(chip, arm, esp, dsp, bms string) string {
	switch chip {
	case "arm":
		return arm
	case "esp":
		return esp
	case "dsp":
		return dsp
	case "bms":
		return bms
	default:
		return ""
	}
}

// matchFirmwareVersion 检查设备上报的固件版本是否与目标版本匹配
// 支持多种格式：V1.3.0.20260701、3.1.3、V3.1.3 等
func matchFirmwareVersion(reported, target string) bool {
	if reported == target {
		return true
	}
	reportedNum := extractVersionNumbers(reported)
	targetNum := extractVersionNumbers(target)
	if reportedNum != "" && targetNum != "" {
		if reportedNum == targetNum {
			return true
		}
		// 检查上报版本号中是否包含目标版本号
		if strings.Contains(reportedNum, targetNum) {
			return true
		}
	}
	return false
}

// extractVersionNumbers 从固件版本字符串中提取数字和点号部分
// 例如 "V1.3.0.20260701" → "1.3.0.20260701"
func extractVersionNumbers(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= '0' && c <= '9') || c == '.' {
			b.WriteRune(c)
		}
	}
	result := strings.Trim(b.String(), ".")
	// 至少包含一个数字才算有效
	if result == "" || !strings.ContainsAny(result, "0123456789") {
		return ""
	}
	return result
}

// updateDeviceFirmwareVersion 更新设备对应芯片的固件版本
func (h *InternalHandler) updateDeviceFirmwareVersion(ctx context.Context, sn, chip, version string) {
	var col string
	switch chip {
	case "arm":
		col = "firmware_arm"
	case "esp":
		col = "firmware_esp"
	case "dsp":
		col = "firmware_dsp"
	case "bms":
		col = "firmware_bms"
	default:
		return
	}
	if _, err := h.db.Exec(ctx, fmt.Sprintf(
		"UPDATE devices SET %s = $2, updated_at = NOW() WHERE sn = $1", col,
	), sn, version); err != nil {
		logger.Warn("updateDeviceFirmwareVersion: failed to update firmware version",
			zap.String("sn", sn), zap.String("chip", chip), zap.Error(err))
	}
}

func (h *InternalHandler) DeviceData(c *gin.Context) {
	var req internalDeviceDataRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" || req.Topic == "" || req.Data == nil {
		response.Error(c, 400, "sn, topic and data are required")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var telemetryTime time.Time
	if req.Timestamp > 0 {
		telemetryTime = time.Unix(req.Timestamp, 0).UTC()
	} else {
		telemetryTime = time.Now().UTC()
	}

	// 设备服务器发送的数据是嵌套结构: {"data": {...实际字段...}, "timestamp": ...}
	// 先解包内层 data 用于字段提取
	// The modular pre-V1 payload cannot be reconstructed into a complete
	// {t,v,data} envelope, so it is intentionally not persisted. The canonical
	// heartbeat path is stored by inv-device-server in device_telemetry_3min.

	// 遥测数据入库即视为设备在线：恢复 status=1 并刷新 last_online_at（30 秒节流避免高频更新）
	// status != 1 条件避免在线设备每次遥测都触发状态写回（幂等恢复，解决离线后无法自动回线的状态不一致）
	if _, err := h.db.Exec(ctx, `
		UPDATE devices SET status = 1, last_online_at = NOW(), updated_at = NOW()
		WHERE sn = $1 AND status != 1 AND (last_online_at IS NULL OR last_online_at < NOW() - INTERVAL '30 seconds')
	`, req.SN); err != nil {
		logger.Warn("DeviceData: failed to update last_online_at", zap.String("sn", req.SN), zap.Error(err))
	}

	if req.Topic == "data/energy" {
		// 根据设备时区和上报时间戳推算实际数据日期，支持离线补报历史数据
		var deviceTZ string
		err := h.db.QueryRow(ctx, `SELECT COALESCE(timezone, '') FROM devices WHERE sn = $1`, req.SN).Scan(&deviceTZ)
		if err != nil || deviceTZ == "" {
			deviceTZ = timezone.AsiaShanghai // 默认 Asia/Shanghai
		}
		dataDate := timezone.InTimezone(telemetryTime, deviceTZ).Format("2006-01-02")

		runMinutes := int(req.RuntimeHours * 60)

		_, err = h.db.Exec(ctx, `
			INSERT INTO device_energy_day(device_sn,stat_date,timezone,pv_energy,charge_energy,discharge_energy,load_energy,
				total_pv_energy,total_charge_energy,total_discharge_energy,total_load_energy,run_minutes,sample_count,updated_at)
			VALUES($1,$2::date,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,1,NOW())
			ON CONFLICT(device_sn,stat_date) DO UPDATE SET
				timezone=EXCLUDED.timezone,pv_energy=GREATEST(device_energy_day.pv_energy,EXCLUDED.pv_energy),
				charge_energy=GREATEST(device_energy_day.charge_energy,EXCLUDED.charge_energy),
				discharge_energy=GREATEST(device_energy_day.discharge_energy,EXCLUDED.discharge_energy),
				load_energy=GREATEST(device_energy_day.load_energy,EXCLUDED.load_energy),
				total_pv_energy=GREATEST(device_energy_day.total_pv_energy,EXCLUDED.total_pv_energy),
				total_charge_energy=GREATEST(device_energy_day.total_charge_energy,EXCLUDED.total_charge_energy),
				total_discharge_energy=GREATEST(device_energy_day.total_discharge_energy,EXCLUDED.total_discharge_energy),
				total_load_energy=GREATEST(device_energy_day.total_load_energy,EXCLUDED.total_load_energy),
				run_minutes=GREATEST(device_energy_day.run_minutes,EXCLUDED.run_minutes),updated_at=NOW()
		`, req.SN, dataDate, deviceTZ, req.DailyPV, req.DailyCharge, req.DailyDischarge, req.DailyLoad,
			req.TotalPV, req.TotalCharge, req.TotalDischarge, req.TotalLoad, runMinutes)
		if err != nil {
			logger.Error("InternalDeviceData upsert day data failed", zap.String("sn", req.SN), zap.Error(err))
			response.Error(c, 500, "upsert device day data failed")
			return
		}

	}

	response.Success(c, gin.H{"status": "ok"})
}

// DeviceDataBatch 批量写入遥测数据接口，使用 multi-row INSERT 提高写入效率
func (h *InternalHandler) DeviceDataBatch(c *gin.Context) {
	var requests []internalDeviceDataRequest
	if err := c.ShouldBindJSON(&requests); err != nil {
		response.BadRequest(c, "invalid request")
		return
	}
	if len(requests) == 0 {
		response.Success(c, gin.H{"count": 0, "success": 0, "failed": 0})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	successCount := 0
	failedCount := 0
	snSet := make(map[string]bool)
	var energyReqs []internalDeviceDataRequest

	// 构建 multi-row INSERT
	for _, req := range requests {
		if req.SN == "" || req.Topic == "" || req.Data == nil {
			failedCount++
			continue
		}
		snSet[req.SN] = true
		if req.Topic == "data/energy" {
			energyReqs = append(energyReqs, req)
		}
		successCount++
	}

	// 批量更新设备在线状态：恢复 status=1 并刷新 last_online_at（30 秒节流）
	if len(snSet) > 0 {
		sns := make([]string, 0, len(snSet))
		for sn := range snSet {
			sns = append(sns, sn)
		}
		if _, err := h.db.Exec(ctx, `
			UPDATE devices SET status = 1, last_online_at = NOW(), updated_at = NOW()
			WHERE sn = ANY($1) AND status != 1 AND (last_online_at IS NULL OR last_online_at < NOW() - INTERVAL '30 seconds')
		`, sns); err != nil {
			logger.Warn("DeviceDataBatch: failed to batch update last_online_at", zap.Error(err))
		}
	}

	// Compatibility energy records update the canonical per-device day table.
	for _, req := range energyReqs {
		h.handleBatchEnergyData(ctx, req)
	}

	response.Success(c, gin.H{
		"count":   len(requests),
		"success": successCount,
		"failed":  failedCount,
	})
}

// handleBatchEnergyData preserves modular energy reports in device_energy_day.
func (h *InternalHandler) handleBatchEnergyData(ctx context.Context, req internalDeviceDataRequest) {
	var telemetryTime time.Time
	if req.Timestamp > 0 {
		telemetryTime = time.Unix(req.Timestamp, 0).UTC()
	} else {
		telemetryTime = time.Now().UTC()
	}

	var deviceTZ string
	err := h.db.QueryRow(ctx, `SELECT COALESCE(timezone, '') FROM devices WHERE sn = $1`, req.SN).Scan(&deviceTZ)
	if err != nil || deviceTZ == "" {
		deviceTZ = timezone.AsiaShanghai
	}
	dataDate := timezone.InTimezone(telemetryTime, deviceTZ).Format("2006-01-02")

	runMinutes := int(req.RuntimeHours * 60)
	_, err = h.db.Exec(ctx, `
		INSERT INTO device_energy_day(device_sn,stat_date,timezone,pv_energy,charge_energy,discharge_energy,load_energy,
			total_pv_energy,total_charge_energy,total_discharge_energy,total_load_energy,run_minutes,sample_count,updated_at)
		VALUES($1,$2::date,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,1,NOW())
		ON CONFLICT(device_sn,stat_date) DO UPDATE SET
			timezone=EXCLUDED.timezone,pv_energy=GREATEST(device_energy_day.pv_energy,EXCLUDED.pv_energy),
			charge_energy=GREATEST(device_energy_day.charge_energy,EXCLUDED.charge_energy),
			discharge_energy=GREATEST(device_energy_day.discharge_energy,EXCLUDED.discharge_energy),
			load_energy=GREATEST(device_energy_day.load_energy,EXCLUDED.load_energy),
			total_pv_energy=GREATEST(device_energy_day.total_pv_energy,EXCLUDED.total_pv_energy),
			total_charge_energy=GREATEST(device_energy_day.total_charge_energy,EXCLUDED.total_charge_energy),
			total_discharge_energy=GREATEST(device_energy_day.total_discharge_energy,EXCLUDED.total_discharge_energy),
			total_load_energy=GREATEST(device_energy_day.total_load_energy,EXCLUDED.total_load_energy),
			run_minutes=GREATEST(device_energy_day.run_minutes,EXCLUDED.run_minutes),updated_at=NOW()
	`, req.SN, dataDate, deviceTZ, req.DailyPV, req.DailyCharge, req.DailyDischarge, req.DailyLoad,
		req.TotalPV, req.TotalCharge, req.TotalDischarge, req.TotalLoad, runMinutes)
	if err != nil {
		logger.Error("DeviceDataBatch upsert day data failed", zap.String("sn", req.SN), zap.Error(err))
		return
	}

}

func (h *InternalHandler) DeviceCmdStatus(c *gin.Context) {
	var req internalDeviceCmdStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" {
		response.Error(c, 400, "sn is required")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	_, err := h.db.Exec(ctx, `
		INSERT INTO device_cmd_logs (device_sn, cmd, result, message, sent_at)
		VALUES ($1, $2, $3, $4,
			CASE WHEN $5 > 0 THEN TO_TIMESTAMP($5) ELSE NOW() END
		)
	`, req.SN, req.Cmd, req.Result, req.Message, req.Timestamp)
	if err != nil {
		logger.Error("InternalDeviceCmdStatus failed", zap.String("sn", req.SN), zap.Error(err))
		response.Error(c, 500, "insert command log failed")
		return
	}

	response.Success(c, gin.H{"status": "ok"})
}

// DeviceCmdResult 处理设备上报的命令执行结果 (cs_inv/{sn}/cmd_result)
type internalDeviceCmdResultRequest struct {
	SN               string          `json:"sn"`
	TaskID           string          `json:"task_id"`
	Cmd              string          `json:"cmd"`
	Result           string          `json:"result"`
	Success          bool            `json:"success"`
	Stage            string          `json:"stage"`
	Code             string          `json:"code"`
	Message          string          `json:"message"`
	Data             json.RawMessage `json:"data"`
	Timestamp        int64           `json:"timestamp"`
	ResultCode       *int            `json:"result_code"`       // V2.1：拒绝码数值（err），见协议 11.4
	AppliedArgs      json.RawMessage `json:"applied_args"`      // V2.1：ARM 实际采纳的参数值
	ReportedRevision *uint64         `json:"reported_revision"` // V2.1：命令生效后最新 CtrlParamAlterTime
	SubmittedArgs    json.RawMessage `json:"submitted_args"`
	DesiredRevision  *uint64         `json:"desired_revision"`
	Err              *int            `json:"err"` // flat MQTT forwarding path
}

func (h *InternalHandler) DeviceCmdResult(c *gin.Context) {
	var req internalDeviceCmdResultRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" {
		response.Error(c, 400, "sn is required")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	if req.ResultCode == nil {
		req.ResultCode = req.Err
	}
	req.Stage = strings.ToLower(strings.TrimSpace(req.Stage))
	status, err := commandResultStatus(req.Stage, req.Result, req.Success, req.ResultCode)
	if err != nil {
		response.Error(c, 400, err.Error())
		return
	}
	if status == "ignored" || strings.EqualFold(req.Code, "IDEMPOTENCY_CONFLICT") {
		logger.Warn("Conflicting command retry ignored", zap.String("sn", req.SN), zap.String("task_id", req.TaskID))
		response.Success(c, gin.H{"status": "ignored"})
		return
	}
	if status == "submitted" && req.Message == "" {
		req.Message = "已保存并提交，DSP生效未确认"
	}

	// V2.1 命令闭环：result_code 数值优先于旧字符串 code；applied_args/reported_revision 合并进 response_data
	resultCodeStr := req.Code
	if req.ResultCode != nil {
		resultCodeStr = strconv.Itoa(*req.ResultCode)
	}
	responseData := req.Data
	if len(req.AppliedArgs) > 0 || req.ReportedRevision != nil {
		responseData = mergeCmdResultData(req.Data, req.AppliedArgs, req.ReportedRevision)
	}

	// Preserve stage and submission evidence without relabelling it as applied.
	responseData = mergeCommandStageData(responseData, req.Stage, req.SubmittedArgs, req.DesiredRevision)
	changed := true
	if req.TaskID != "" {
		var updated int64
		err := h.db.QueryRow(ctx, updateCommandResultSQL, req.TaskID, status, req.Result,
			req.Message, responseData, req.SN, commandResultPredecessors(status, req.Stage), resultCodeStr,
			status == "acknowledged", commandResultTerminal(status), explicitCommandOutcome(status, req.Stage)).Scan(&updated)
		if err != nil {
			response.Error(c, 500, "update command lifecycle failed")
			return
		}
		changed = updated > 0
	} else {
		if _, err := h.db.Exec(ctx, `
			INSERT INTO device_cmd_logs (device_sn, cmd, result, message, status, sent_at, data)
			VALUES ($1,$2,$3,$4,$5,CASE WHEN $6 > 0 THEN TO_TIMESTAMP($6) ELSE NOW() END,$7::jsonb)
		`, req.SN, req.Cmd, req.Result, req.Message, status, req.Timestamp, responseData); err != nil {
			response.Error(c, 500, "insert command result failed")
			return
		}
	}
	if !changed {
		response.Success(c, gin.H{"status": "ignored"})
		return
	}

	// 插入命令结果通知
	userID, stationID := h.getDeviceOwner(ctx, req.SN)

	// 调试会话状态机：set_debug_telemetry 回执推进 starting/stopping
	if h.debugService != nil && req.Cmd == "set_debug_telemetry" {
		h.debugService.HandleCommandResult(ctx, req.TaskID, status, req.Message)
	}

	if userID > 0 && commandResultTerminal(status) {
		notifyTitle, notifyContent := commandNotification(status, req.Stage, req.SN, req.Cmd, req.Message)
		_ = h.insertNotification(ctx, req.SN, stationID, userID, "cmd_result", notifyTitle, notifyContent)
	}

	response.Success(c, gin.H{"status": "ok"})
}

// mergeCmdResultData 将 V2.1 命令闭环扩展字段（applied_args / reported_revision）合并进响应 data
// （data 为对象时原地合并；为数组/无效 JSON 时仅保留扩展字段）。
func mergeCmdResultData(data json.RawMessage, appliedArgs json.RawMessage, reportedRevision *uint64) []byte {
	merged := map[string]interface{}{}
	if len(data) > 0 {
		var asObj map[string]interface{}
		if err := json.Unmarshal(data, &asObj); err == nil && asObj != nil {
			merged = asObj
		}
	}
	if len(appliedArgs) > 0 {
		var args interface{}
		if err := json.Unmarshal(appliedArgs, &args); err == nil {
			merged["applied_args"] = args
		}
	}
	if reportedRevision != nil {
		merged["reported_revision"] = *reportedRevision
	}
	b, _ := json.Marshal(merged)
	return b
}

// getDeviceOwner 查询设备所属用户和电站
func (h *InternalHandler) getDeviceOwner(ctx context.Context, sn string) (int64, int64) {
	var userID, stationID int64
	if err := h.db.QueryRow(ctx,
		`SELECT COALESCE(user_id, 0), COALESCE(station_id, 0) FROM devices WHERE sn = $1 AND deleted_at IS NULL`,
		sn,
	).Scan(&userID, &stationID); err != nil {
		logger.Warn("getDeviceOwner: failed to query device owner",
			zap.String("sn", sn), zap.Error(err))
	}
	return userID, stationID
}

// insertNotification 插入通知（带冷却期）
func (h *InternalHandler) insertNotification(ctx context.Context, sn string, stationID, userID int64, notifyType, title, content string) error {
	var exists bool
	if err := h.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM notifications WHERE device_sn=$1 AND notify_type=$2 AND created_at > NOW() - INTERVAL '60 seconds')`,
		sn, notifyType,
	).Scan(&exists); err != nil {
		logger.Warn("insertNotification: failed to check dedup",
			zap.String("sn", sn), zap.String("notify_type", notifyType), zap.Error(err))
	}
	if exists {
		return nil
	}
	_, err := h.db.Exec(ctx, `
		INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
	`, sn, stationID, userID, notifyType, title, content)
	return err
}

type internalOTAStatusRequest struct {
	DeviceSN        string `json:"device_sn"`
	TaskID          string `json:"task_id"`     // device upgrade ID and delivery attempt echoed by the device
	FirmwareID      *int64 `json:"firmware_id"` // 可选，设备上报时可能携带
	Status          string `json:"status"`
	Progress        int    `json:"progress"`
	Stage           string `json:"stage"`
	StageProgress   *int   `json:"stage_progress"`
	OverallProgress *int   `json:"overall_progress"`
	Message         string `json:"message"`
	ErrCode         int    `json:"err_code"`
}

func (req *internalOTAStatusRequest) normalizeProgress() error {
	if req.Progress < 0 || req.Progress > 100 {
		return fmt.Errorf("progress must be between 0 and 100")
	}
	for name, value := range map[string]*int{"stage_progress": req.StageProgress, "overall_progress": req.OverallProgress} {
		if value != nil && (*value < 0 || *value > 100) {
			return fmt.Errorf("%s must be between 0 and 100", name)
		}
	}
	if req.Stage == "" {
		req.Stage = req.Status
	}
	req.Stage = strings.ToLower(strings.TrimSpace(req.Stage))
	if req.StageProgress != nil {
		switch req.Stage {
		case "idle", "accepted", "preparing", "downloading", "receiving", "transferring",
			"writing", "verifying", "installing", "upgrading", "rebooting", "cancelling",
			"cancelled", "canceled", "succeeded", "success", "completed", "done", "failed", "rolled_back":
		default:
			return fmt.Errorf("invalid OTA stage")
		}
	}
	// Missing fields stay NULL: legacy weighted reports cannot prove phase progress.
	return nil
}

// OTACmdAck 处理设备上报的 OTA 命令确认 (cs_inv/{sn}/ota/cmd_ack)
type internalOTACmdAckRequest struct {
	DeviceSN  string `json:"device_sn"`
	Ack       bool   `json:"ack"`
	TaskID    string `json:"task_id"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

func (h *InternalHandler) OTACmdAck(c *gin.Context) {
	var req internalOTACmdAckRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.DeviceSN == "" {
		response.Error(c, 400, "device_sn is required")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 记录 ACK 日志
	logger.Info("OTA cmd_ack received",
		zap.String("sn", req.DeviceSN),
		zap.Bool("ack", req.Ack),
		zap.String("task_id", req.TaskID),
		zap.String("message", req.Message))

	// Explicit task tokens identify exactly one attempt. Legacy anonymous ACKs
	// may update only an initial attempt, never a manually retried task.
	if req.Ack {
		var upgradeID int64
		var retryCount int
		if req.TaskID != "" {
			var err error
			upgradeID, retryCount, err = model.ParseOTACommandTaskID(req.TaskID)
			if err != nil {
				response.Error(c, 400, "invalid OTA task_id")
				return
			}
		}
		tag, err := h.db.Exec(ctx, `
			UPDATE device_upgrades SET
				status = 'upgrading',
				started_at = CASE WHEN started_at IS NULL THEN NOW() ELSE started_at END,
				updated_at = NOW()
			WHERE device_sn = $1 AND status = 'pending' AND retry_count = $3
			AND id = CASE WHEN $2::bigint > 0 THEN $2::bigint ELSE
				(SELECT id FROM device_upgrades
				 WHERE device_sn = $1 AND status = 'pending' AND retry_count = 0
				 ORDER BY updated_at DESC, id DESC LIMIT 1)
			END
		`, req.DeviceSN, upgradeID, retryCount)
		if err != nil {
			logger.Error("OTACmdAck update failed", zap.String("sn", req.DeviceSN), zap.Error(err))
			response.Error(c, 500, "update OTA cmd ack failed")
			return
		}
		logger.Info("OTA cmd_ack applied", zap.String("sn", req.DeviceSN), zap.Int64("rows_affected", tag.RowsAffected()))
	}

	response.Success(c, gin.H{"status": "ok"})
}

// mapDeviceOTAStatus 把设备上报的 OTA 状态词映射为 device_upgrades.status。
//
// 设备端词表（固件 ota_state_name()）：idle / accepted / downloading / receiving /
// verifying / installing / cancelling / cancelled / rebooting / succeeded /
// failed / rolled_back。这里曾只认 done/completed，导致设备上报的 "succeeded"
// 落入 default 被静默忽略：设备升级已完成，后台却一直停在「升级中」。
// 第二个返回值为 false 表示无法识别，调用方应跳过更新，避免覆盖 pending 等有效状态。
func mapDeviceOTAStatus(status string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "accepted", "preparing", "downloading", "receiving", "transferring",
		"writing", "verifying", "installing", "upgrading", "rebooting":
		return "upgrading", true
	case "done", "completed", "succeeded", "success":
		return "success", true
	case "failed", "rolled_back":
		// rolled_back = 新镜像未生效被回滚，对本次升级同样算失败
		return "failed", true
	case "cancelling", "cancelled", "canceled":
		return "cancelled", true
	default:
		return "", false
	}
}

func (h *InternalHandler) OTAStatus(c *gin.Context) {
	var req internalOTAStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.DeviceSN == "" {
		response.Error(c, 400, "device_sn is required")
		return
	}
	if err := req.normalizeProgress(); err != nil {
		response.Error(c, 400, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 将设备上报的状态映射为数据库状态
	dbStatus, known := mapDeviceOTAStatus(req.Status)
	if !known {
		// 无法识别的状态，不更新数据库，避免覆盖 pending 等有效状态
		logger.Warn("Unknown OTA status from device, skipping update",
			zap.String("sn", req.DeviceSN), zap.String("status", req.Status))
		response.Success(c, gin.H{"status": "ignored"})
		return
	}

	// A supplied token must never fall back to another task. Only reports with
	// no token may use the legacy firmware/latest lookup, and only at attempt 0.
	var upgradeID int64
	var retryCount int
	if req.TaskID != "" {
		var err error
		upgradeID, retryCount, err = model.ParseOTACommandTaskID(req.TaskID)
		if err != nil {
			response.Error(c, 400, "invalid OTA task_id")
			return
		}
	}
	var appliedUpgradeID int64
	err := h.db.QueryRow(ctx, `
		UPDATE device_upgrades SET
			status = $2::varchar,
			stage = $7::varchar,
			progress = $3,
			stage_progress = $8::integer,
			overall_progress = $9::integer,
			error_message = CASE WHEN $2::varchar = 'failed' THEN $4 ELSE error_message END,
			started_at = CASE WHEN started_at IS NULL AND $2::varchar IN ('downloading','upgrading') THEN NOW() ELSE started_at END,
			completed_at = CASE WHEN $2::varchar IN ('success', 'failed', 'cancelled') THEN NOW() ELSE completed_at END,
			updated_at = NOW()
		WHERE device_sn = $1 AND retry_count = $10
		  AND status NOT IN ('success', 'failed', 'cancelled')
		  AND id = CASE WHEN $5::bigint > 0 THEN $5::bigint ELSE COALESCE(
			(SELECT id FROM device_upgrades
			 WHERE firmware_id = $6 AND device_sn = $1 AND retry_count = 0
			   AND status NOT IN ('success', 'failed', 'cancelled')
			 ORDER BY updated_at DESC, id DESC LIMIT 1),
			(SELECT id FROM device_upgrades
			 WHERE device_sn = $1 AND retry_count = 0 AND status NOT IN ('success', 'failed', 'cancelled')
			 ORDER BY updated_at DESC, id DESC LIMIT 1)
		) END
		RETURNING id
	`, req.DeviceSN, dbStatus, req.Progress, req.Message, upgradeID, req.FirmwareID, req.Stage, req.StageProgress, req.OverallProgress, retryCount).Scan(&appliedUpgradeID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.Error("InternalOTAStatus failed", zap.String("sn", req.DeviceSN), zap.Error(err))
		response.Error(c, 500, "update OTA status failed")
		return
	}

	rowsAffected := int64(0)
	if err == nil {
		rowsAffected = 1
	}
	logger.Info("OTA status updated",
		zap.String("sn", req.DeviceSN),
		zap.String("status", dbStatus),
		zap.Int("progress", req.Progress),
		zap.Int64("rows_affected", rowsAffected))

	// 更新关联升级任务的统计（best-effort，不阻塞主流程）
	if rowsAffected > 0 && (dbStatus == "success" || dbStatus == "failed" || dbStatus == "upgrading") {
		go func() {
			bgCtx := context.Background()

			// ── 超时检测：将静默超过阈值的 upgrading 记录标记为 failed ──
			// 判据用 updated_at：进度上报会刷新它，仍在推进的升级不会被误判。
			timeoutRows, err := h.db.Query(bgCtx, `
				SELECT id, COALESCE(task_id, 0), updated_at
				FROM device_upgrades
				WHERE device_sn = $1 AND status = 'upgrading'
			`, req.DeviceSN)
			if err == nil {
				var timedOutTaskIDs []int64
				for timeoutRows.Next() {
					var id, taskID int64
					var recordUpdatedAt time.Time
					if err := timeoutRows.Scan(&id, &taskID, &recordUpdatedAt); err != nil {
						continue
					}
					if isOTAUpgradeRecordStale(recordUpdatedAt, h.otaRecordTimeout, time.Now()) {
						if _, err := h.db.Exec(bgCtx, `
							UPDATE device_upgrades SET status = 'failed', error_message = '升级超时，设备可能已断连', updated_at = NOW()
							WHERE id = $1`, id); err != nil {
							logger.Warn("OTA: failed to mark timed-out upgrade as failed",
								zap.Int64("upgrade_id", id), zap.Error(err))
						}
						logger.Info("OTA upgrade timed out",
							zap.String("sn", req.DeviceSN),
							zap.Int64("upgrade_id", id),
							zap.Time("updated_at", recordUpdatedAt))
						if taskID > 0 {
							timedOutTaskIDs = append(timedOutTaskIDs, taskID)
						}
					}
				}
				timeoutRows.Close()

				// 更新因超时受影响的关联任务统计
				seen := map[int64]bool{}
				for _, tid := range timedOutTaskIDs {
					if seen[tid] {
						continue
					}
					seen[tid] = true
					if _, err := h.db.Exec(bgCtx, `
						UPDATE upgrade_tasks SET
							success_count = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'success'),
							failed_count  = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'failed'),
							updated_at = NOW()
						WHERE id = $1`, tid); err != nil {
						logger.Warn("OTA: failed to update task stats after timeout",
							zap.Int64("task_id", tid), zap.Error(err))
					}

					var totalDevices, successCount, failedCount int
					if err := h.db.QueryRow(bgCtx, `
						SELECT total_devices, success_count, failed_count FROM upgrade_tasks WHERE id = $1
					`, tid).Scan(&totalDevices, &successCount, &failedCount); err == nil && totalDevices > 0 {
						if successCount+failedCount >= totalDevices {
							var newStatus string
							if successCount == totalDevices {
								newStatus = "completed"
							} else if failedCount == totalDevices {
								newStatus = "failed"
							} else {
								newStatus = "partial_success"
							}
							if _, err := h.db.Exec(bgCtx, `
								UPDATE upgrade_tasks SET status = $2, completed_at = NOW(), updated_at = NOW()
								WHERE id = $1`, tid, newStatus); err != nil {
								logger.Warn("OTA: failed to auto-complete task after timeout",
									zap.Int64("task_id", tid), zap.Error(err))
							}
							logger.Info("Upgrade task auto-completed after timeout",
								zap.Int64("task_id", tid), zap.String("status", newStatus))
						}
					}
				}
			}

			var taskID int64
			err = h.db.QueryRow(bgCtx, `
				SELECT COALESCE(task_id, 0)
				FROM device_upgrades
				WHERE device_sn = $1 AND id = $2 AND retry_count = $3
			`, req.DeviceSN, appliedUpgradeID, retryCount).Scan(&taskID)
			if err != nil || taskID <= 0 {
				return
			}

			// 自动将 pending/scheduled/draft 任务转为 running
			var taskStatus string
			if err := h.db.QueryRow(bgCtx, `SELECT status FROM upgrade_tasks WHERE id = $1`, taskID).Scan(&taskStatus); err != nil {
				return
			}
			if taskStatus == "pending" || taskStatus == "scheduled" || taskStatus == "draft" {
				if _, err := h.db.Exec(bgCtx, `
					UPDATE upgrade_tasks SET status = 'running', executed_at = NOW(), updated_at = NOW()
					WHERE id = $1`, taskID); err != nil {
					logger.Warn("OTA: failed to set task status to running",
						zap.Int64("task_id", taskID), zap.Error(err))
				}
				taskStatus = "running"
			}

			// 设备升级完成时，更新任务统计计数
			if dbStatus == "success" || dbStatus == "failed" {
				if _, err := h.db.Exec(bgCtx, `
					UPDATE upgrade_tasks SET
						success_count = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'success'),
						failed_count  = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'failed'),
						updated_at = NOW()
					WHERE id = $1`, taskID); err != nil {
					logger.Warn("OTA: failed to update task stats",
						zap.Int64("task_id", taskID), zap.Error(err))
				}

				// 检查是否所有设备都已完成
				var totalDevices, successCount, failedCount int
				if err := h.db.QueryRow(bgCtx, `
					SELECT total_devices, success_count, failed_count FROM upgrade_tasks WHERE id = $1
				`, taskID).Scan(&totalDevices, &successCount, &failedCount); err == nil && totalDevices > 0 {
					if successCount+failedCount >= totalDevices {
						var newStatus string
						if successCount == totalDevices {
							newStatus = "completed"
						} else if failedCount == totalDevices {
							newStatus = "failed"
						} else {
							newStatus = "partial_success"
						}
						if _, err := h.db.Exec(bgCtx, `
							UPDATE upgrade_tasks SET status = $2, completed_at = NOW(), updated_at = NOW()
							WHERE id = $1`, taskID, newStatus); err != nil {
							logger.Warn("OTA: failed to auto-complete task",
								zap.Int64("task_id", taskID), zap.Error(err))
						}
						logger.Info("Upgrade task status auto-updated",
							zap.Int64("task_id", taskID), zap.String("status", newStatus))
					}
				}
			}
		}()
	}

	// 单芯片升级成功时，更新设备固件版本并触发下一个芯片
	if dbStatus == "success" && rowsAffected > 0 {
		// 查询升级记录的目标芯片和固件版本
		var targetChip, firmwareVersion string
		if err := h.db.QueryRow(ctx, `
			SELECT COALESCE(target_chip,''), COALESCE(firmware_version,'')
			FROM device_upgrades
			WHERE device_sn = $1 AND id = $2 AND retry_count = $3 AND status = 'success'
		`, req.DeviceSN, appliedUpgradeID, retryCount).Scan(&targetChip, &firmwareVersion); err != nil {
			logger.Warn("OTA: failed to query upgrade target chip and firmware version",
				zap.String("sn", req.DeviceSN), zap.Error(err))
		}

		if targetChip != "" && firmwareVersion != "" {
			// 更新设备对应芯片的固件版本
			var updateCol string
			switch targetChip {
			case "arm":
				updateCol = "firmware_arm"
			case "esp":
				updateCol = "firmware_esp"
			case "dsp":
				updateCol = "firmware_dsp"
			case "bms":
				updateCol = "firmware_bms"
			}
			if updateCol != "" {
				if _, err := h.db.Exec(ctx, fmt.Sprintf(
					"UPDATE devices SET %s = $2, updated_at = NOW() WHERE sn = $1",
					updateCol,
				), req.DeviceSN, firmwareVersion); err != nil {
					logger.Warn("OTA: failed to update device firmware version",
						zap.String("sn", req.DeviceSN), zap.String("chip", targetChip), zap.Error(err))
				}
				logger.Info("Device firmware version updated",
					zap.String("sn", req.DeviceSN),
					zap.String("chip", targetChip),
					zap.String("version", firmwareVersion))
			}
		}

		// 升级包模式：自动触发下一个芯片
		if h.otaService != nil {
			go func() {
				bgCtx := context.Background()
				var pkgID int64
				err := h.db.QueryRow(bgCtx, `
					SELECT COALESCE(upgrade_package_id, 0)
					FROM device_upgrades
					WHERE device_sn = $1 AND id = $2 AND retry_count = $3 AND status = 'success' AND upgrade_package_id IS NOT NULL
				`, req.DeviceSN, appliedUpgradeID, retryCount).Scan(&pkgID)
				if err == nil && pkgID > 0 {
					h.otaService.OnChipUpgradeComplete(bgCtx, req.DeviceSN, pkgID)
				}
			}()
		}
	}

	response.Success(c, gin.H{"status": "ok"})
}

/*
Removed legacy alarm ingress (2026-07-15).

This source is intentionally kept inside a non-compiling comment for one
release as an audit aid. Production /api/v1/internal/device-alarm is handled
exclusively by IngestAlarmV1, whose transaction writes the immutable event and
snapshot before updating the mutable alarms projection. Delete this commented
reference after the next release audit; it must never be routed again.

func (h *InternalHandler) DeviceAlarm(c *gin.Context) {
	var req internalDeviceAlarmRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" {
		response.Error(c, 400, "sn is required")
		return
	}
	if len(req.Trigger) > 0 {
		trimmed := bytes.TrimLeft(req.Trigger, " \t\r\n")
		if len(trimmed) == 0 || trimmed[0] != '{' {
			response.Error(c, 400, "invalid trigger type")
			return
		}
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 告警码到默认描述的映射
	alarmCodeMessageMap := map[int]string{
		0:  "设备故障恢复",
		1:  "逆变器过温保护",
		2:  "电池过压保护",
		3:  "电池欠压保护",
		4:  "输出过载保护",
		5:  "直流母线过压",
		6:  "逆变器温度过高",
		7:  "电池SOC过低",
		8:  "PV输入异常",
		9:  "电芯压差过大",
		10: "系统启动完成",
		11: "进入待机模式",
		12: "恢复并网运行",
	}

	// 告警码到数据库 alarm_level 的映射
	// DB: 1=提示(info) 2=警告(warning) 3=严重(fault)
	alarmCodeLevelMap := map[int]int{
		0:  1, // normal → 提示
		1:  3, // 逆变器过温保护 → 严重
		2:  3, // 电池过压保护 → 严重
		3:  3, // 电池欠压保护 → 严重
		4:  3, // 输出过载保护 → 严重
		5:  3, // 直流母线过压 → 严重
		6:  2, // 逆变器温度过高 → 警告
		7:  2, // 电池SOC过低 → 警告
		8:  2, // PV输入异常 → 警告
		9:  2, // 电芯压差过大 → 警告
		10: 1, // 系统启动完成 → 提示
		11: 1, // 进入待机模式 → 提示
		12: 1, // 恢复并网运行 → 提示
	}

	// V1 state=0 recovers only the matching (source, code) alarm. Legacy
	// code=0/normal remains a device-wide clear during the migration window.
	isV1Recovery := req.State != nil && *req.State == 0
	if isV1Recovery || req.Code == 0 || req.Level == "normal" {
		logger.Info("Device alarm cleared", zap.String("sn", req.SN))

		// 将该设备的未处理严重告警标记为已恢复（status=2）
		if isV1Recovery {
			if _, err := h.db.Exec(ctx, `UPDATE alarms SET status=2,recovered_at=NOW(),event_state='recovered'
				WHERE device_sn=$1 AND alarm_source=$2 AND fault_code=$3 AND status=0`,
				req.SN, req.Source, fmt.Sprintf("%d", req.Code)); err != nil {
				logger.Warn("DeviceAlarm: failed to recover alarms (V1)", zap.String("sn", req.SN), zap.Error(err))
			}
		} else {
			if _, err := h.db.Exec(ctx, `UPDATE alarms SET status=2,recovered_at=NOW(),event_state='recovered'
				WHERE device_sn=$1 AND alarm_level=3 AND status=0`, req.SN); err != nil {
				logger.Warn("DeviceAlarm: failed to recover alarms (legacy)", zap.String("sn", req.SN), zap.Error(err))
			}
		}

		// 写入告警恢复事件日志 (best-effort)
		var recoverStationID sql.NullInt64
		if err := h.db.QueryRow(ctx, `SELECT station_id FROM devices WHERE sn = $1`, req.SN).Scan(&recoverStationID); err != nil {
			logger.Warn("Failed to query station_id for alarm recovery event",
				zap.String("sn", req.SN), zap.Error(err))
		}
		now := time.Now().UTC()
		recoverEventID := h.writeAlarmEvent(ctx, req.SN, recoverStationID, req.Source, fmt.Sprintf("%d", req.Code),
			0, "recovered", nil, &now, nil)
		// 捕获告警恢复后的设备状态快照 (best-effort)
		if recoverEventID > 0 {
			h.captureAlarmSnapshot(ctx, req.SN, recoverEventID, "after")
		}

		// 延迟检查：等待3秒确认没有新的告警到达，防止告警和恢复通知同时出现
		if !isV1Recovery {
			time.Sleep(3 * time.Second)
		}

		// 检查是否还有未恢复的严重告警（包括延迟期间新到达的告警）
		var activeAlarmCount int
		if err := h.db.QueryRow(ctx,
			`SELECT COUNT(*) FROM alarms WHERE device_sn = $1 AND alarm_level = 3 AND status = 0`,
			req.SN,
		).Scan(&activeAlarmCount); err != nil {
			logger.Warn("DeviceAlarm: failed to check active alarms, skipping recovery",
				zap.String("sn", req.SN), zap.Error(err))
			response.Success(c, gin.H{"status": "ok", "skipped": true, "reason": "active_alarm_check_failed"})
			return
		}
		if activeAlarmCount > 0 {
			logger.Info("Skipping alarm_cleared - device still has active alarms",
				zap.String("sn", req.SN), zap.Int("active_alarms", activeAlarmCount))
			response.Success(c, gin.H{"status": "ok", "skipped": true, "reason": "active_alarms"})
			return
		}

		// 确认没有未处理的严重告警后，才更新设备状态为在线
		if _, err := h.db.Exec(ctx, `
			UPDATE devices SET status = 1, last_online_at = NOW(), updated_at = NOW() WHERE sn = $1 AND status = 2
		`, req.SN); err != nil {
			logger.Warn("DeviceAlarm: failed to update device status to online",
				zap.String("sn", req.SN), zap.Error(err))
		}
		if _, err := h.db.Exec(ctx, `
			UPDATE stations SET status = 1, updated_at = NOW()
			WHERE deleted_at IS NULL
			AND id IN (SELECT station_id FROM devices WHERE sn = $1 AND station_id IS NOT NULL)
		`, req.SN); err != nil {
			logger.Warn("DeviceAlarm: failed to update station status after recovery",
				zap.String("sn", req.SN), zap.Error(err))
		}

		// 插入故障恢复通知（带 60 秒冷却期）
		var clearUserID int64
		var clearStationID sql.NullInt64
		if err := h.db.QueryRow(ctx,
			`SELECT user_id, station_id FROM devices WHERE sn = $1`, req.SN,
		).Scan(&clearUserID, &clearStationID); err == nil && clearUserID > 0 {
			// 冷却期检查：60 秒内同一设备同类型通知不重复写入
			var notifyExists bool
			if err := h.db.QueryRow(ctx,
				`SELECT EXISTS(SELECT 1 FROM notifications WHERE device_sn=$1 AND notify_type='alarm_cleared' AND created_at > NOW() - INTERVAL '60 seconds')`,
				req.SN,
			).Scan(&notifyExists); err != nil {
				logger.Warn("DeviceAlarm: failed to check alarm_cleared notification dedup",
					zap.String("sn", req.SN), zap.Error(err))
			}
			if !notifyExists {
				var csid int64
				if clearStationID.Valid {
					csid = clearStationID.Int64
				}
				var lastFaultMsg string
				if err := h.db.QueryRow(ctx,
					`SELECT fault_message FROM alarms WHERE device_sn=$1 AND status=2 ORDER BY recovered_at DESC LIMIT 1`,
					req.SN,
				).Scan(&lastFaultMsg); err != nil {
					logger.Warn("DeviceAlarm: failed to query last fault message",
						zap.String("sn", req.SN), zap.Error(err))
				}
				if lastFaultMsg == "" {
					lastFaultMsg = "故障"
				}
				clearContent := fmt.Sprintf("设备 %s %s 已恢复", req.SN, lastFaultMsg)
				if _, err := h.db.Exec(ctx, `
					INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
					VALUES ($1, $2, $3, $4, $5, $6, NOW())
				`, req.SN, csid, clearUserID, "alarm_cleared", "故障已恢复", clearContent); err != nil {
					logger.Warn("DeviceAlarm: failed to insert alarm_cleared notification",
						zap.String("sn", req.SN), zap.Error(err))
				}
				h.broadcastNotification(clearUserID, "alarm_cleared", "故障已恢复", clearContent, req.SN)

				// JPush/邮件 推送故障恢复通知给 APP 端（按用户通知偏好过滤）
				h.sendPushNotification(ctx, "alarm_cleared", req.SN,
					"故障已恢复", fmt.Sprintf("设备 %s 故障已恢复", req.SN), 0)
			}
		}

		response.Success(c, gin.H{"status": "ok"})
		return
	}

	// 查找设备所属用户和电站
	var userID int64
	var stationID sql.NullInt64
	if err := h.db.QueryRow(ctx,
		`SELECT user_id, station_id FROM devices WHERE sn = $1`, req.SN,
	).Scan(&userID, &stationID); err != nil {
		logger.Warn("DeviceAlarm device lookup failed, using user_id=0",
			zap.String("sn", req.SN), zap.Error(err))
		userID = 0
	}

	// 确定告警级别：优先使用设备上报的 level，其次使用告警码映射
	alarmLevel := 0
	switch req.Level {
	case "fault":
		alarmLevel = 3
	case "warning":
		alarmLevel = 2
	case "info":
		alarmLevel = 1
	default:
		// 设备未上报 level，使用告警码映射
		if mappedLevel, ok := alarmCodeLevelMap[req.Code]; ok {
			alarmLevel = mappedLevel
		} else {
			alarmLevel = 2 // 默认警告
		}
	}

	faultCode := fmt.Sprintf("%d", req.Code)
	faultMessage := req.Message
	if faultMessage == "" {
		if defaultMsg, ok := alarmCodeMessageMap[req.Code]; ok {
			faultMessage = defaultMsg
		} else {
			faultMessage = fmt.Sprintf("未知告警(code=%d)", req.Code)
		}
	}
	if len(faultMessage) > 200 {
		faultMessage = faultMessage[:200]
	}

	// 去重：同一设备+告警级别在 10 秒内不重复写入
	var exists bool
	if err := h.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM alarms WHERE device_sn=$1 AND alarm_source=$2 AND fault_code=$3 AND status=0)`,
		req.SN, req.Source, fmt.Sprintf("%d", req.Code),
	).Scan(&exists); err != nil {
		logger.Warn("DeviceAlarm: failed to check alarm dedup",
			zap.String("sn", req.SN), zap.Error(err))
	}
	if exists {
		logger.Info("Alarm dedup: same device+level within 10s",
			zap.String("sn", req.SN),
			zap.Int("alarm_level", alarmLevel))
		response.Success(c, gin.H{"status": "ok", "dedup": true})
		return
	}

	// 构建 fault_detail JSON
	detailJSON, _ := json.Marshal(map[string]interface{}{
		"code":      req.Code,
		"source":    req.Source,
		"state":     req.State,
		"level":     req.Level,
		"message":   req.Message,
		"count":     req.Count,
		"timestamp": req.Timestamp,
	})

	// type 字段映射
	alarmType := "device_fault"
	if req.Code == 0 {
		alarmType = "alarm_cleared"
	}

	_, err := h.db.Exec(ctx, `
		INSERT INTO alarms (device_sn, type, level, alarm_level, alarm_source, event_state, station_id, user_id, fault_code, fault_message, fault_detail, message, status, occurred_at, created_at)
		VALUES ($1, $2, $3, $4, $5, 'active', $6, $7, $8, $9, $10, $11, 0, NOW(), NOW())
	`, req.SN, alarmType, alarmLevel, alarmLevel, req.Source, stationID, userID, faultCode, faultMessage, string(detailJSON), faultMessage)
	if err != nil {
		logger.Error("InternalDeviceAlarm insert failed", zap.String("sn", req.SN), zap.Error(err))
		response.Error(c, 500, "insert alarm failed")
		return
	}

	// 写入告警事件日志 (best-effort，失败不影响主流程)
	activeAt := time.Now().UTC()
	activeEventID := h.writeAlarmEvent(ctx, req.SN, stationID, req.Source, faultCode,
		alarmLevel, "active", &activeAt, nil, detailJSON)
	// 捕获告警发生时的设备状态快照 (best-effort)
	if activeEventID > 0 {
		h.captureAlarmSnapshot(ctx, req.SN, activeEventID, "before")
	}

	// 告警级别为严重(fault, alarmLevel=3)时，更新设备状态为故障
	if alarmLevel == 3 {
		if _, err := h.db.Exec(ctx, `
			UPDATE devices SET status = 2, updated_at = NOW() WHERE sn = $1 AND status != 2
		`, req.SN); err != nil {
			logger.Warn("DeviceAlarm: failed to update device status to fault",
				zap.String("sn", req.SN), zap.Error(err))
		}
		if _, err := h.db.Exec(ctx, `
			UPDATE stations SET status = 1, updated_at = NOW()
			WHERE deleted_at IS NULL
			AND id IN (SELECT station_id FROM devices WHERE sn = $1 AND station_id IS NOT NULL)
		`, req.SN); err != nil {
			logger.Warn("DeviceAlarm: failed to update station status after fault",
				zap.String("sn", req.SN), zap.Error(err))
		}
	}

	// 写入 notifications 表，确保所有级别告警在管理后台通知列表中可见
	if userID > 0 {
		levelPrefix := "告警"
		switch alarmLevel {
		case 3:
			levelPrefix = "严重"
		case 2:
			levelPrefix = "警告"
		case 1:
			levelPrefix = "提示"
		}
		notifyTitle := fmt.Sprintf("%s%s", levelPrefix, faultMessage)
		notifyContent := fmt.Sprintf("设备 %s: %s", req.SN, faultMessage)
		var notifyStationID int64
		if stationID.Valid {
			notifyStationID = stationID.Int64
		}
		if _, err := h.db.Exec(ctx, `
			INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW())
		`, req.SN, notifyStationID, userID, "device_alarm", notifyTitle, notifyContent); err != nil {
			logger.Warn("DeviceAlarm: failed to insert device_alarm notification",
				zap.String("sn", req.SN), zap.Error(err))
		}
	}

	// 通过 SSE 实时推送告警信息给前端
	if userID > 0 {
		h.broadcastNotification(userID, "alarm", faultMessage, fmt.Sprintf("设备 %s: %s", req.SN, faultMessage), req.SN)
	}

	// JPush/邮件 推送告警通知给 APP 端（按用户通知偏好过滤，严重告警可穿透免打扰）
	h.sendPushNotification(ctx, "device_alarm", req.SN,
		"设备告警", fmt.Sprintf("设备 %s: %s", req.SN, faultMessage), alarmLevel)

	logger.Info("Device alarm recorded",
		zap.String("sn", req.SN),
		zap.Int("code", req.Code),
		zap.String("level", req.Level),
		zap.String("message", req.Message),
		zap.Int("alarm_level", alarmLevel))

	response.Success(c, gin.H{"status": "ok"})
}
*/

// NotificationStream SSE endpoint for real-time notifications
// 支持同一用户多客户端（多浏览器标签）并行推送
func (h *InternalHandler) NotificationStream(c *gin.Context) {
	userID := c.GetInt64("user_id")
	if userID == 0 {
		c.JSON(401, gin.H{"error": "unauthorized"})
		return
	}

	// Set headers for SSE
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // Disable nginx buffering

	clientID := c.GetHeader("X-Client-ID") // 客户端生成唯一标识
	if clientID == "" {
		clientID = fmt.Sprintf("auto-%d", time.Now().UnixNano())
	}

	// Create channel for this client
	clientChan := make(chan string, h.notifyCfg.SSEBufferSize)

	// 向 Hub 注册（非阻塞）
	h.subscribeSSE(userID, clientID, clientChan)
	// 连接退出时向 Hub 退订（非阻塞）
	defer func() {
		h.unsubscribeSSE(userID, clientID)
		close(clientChan)
	}()

	log.Printf("[SSE] Client connected: userID=%d, clientID=%s", userID, clientID)

	// Send initial connected event
	c.SSEvent("connected", map[string]interface{}{
		"userID":   userID,
		"clientID": clientID,
		"time":     time.Now().UTC().Unix(),
	})
	c.Writer.Flush()

	// 历史通知回填（从 NotificationService 获取未读通知）
	if h.notifySvc != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		if notifications, err := h.notifySvc.ListUnread(ctx, userID, h.notifyCfg.CatchupLimit); err == nil && len(notifications) > 0 {
			for _, n := range notifications {
				data, _ := json.Marshal(n)
				_, _ = c.Writer.WriteString(fmt.Sprintf("event: notification\ndata: %s\n\n", string(data)))
			}
			c.Writer.Flush()
			log.Printf("[SSE] Sent %d catchup notifications to user %d", len(notifications), userID)
		}
	}

	// Keep connection alive with periodic ping and send events
	pingTicker := time.NewTicker(15 * time.Second)
	defer pingTicker.Stop()
	for {
		select {
		case msg, ok := <-clientChan:
			if !ok {
				return // channel closed by hub (e.g. kicked)
			}
			_, _ = c.Writer.WriteString(msg)
			c.Writer.Flush()
		case <-pingTicker.C:
			// SSE 心跳：发送注释行保持连接
			_, _ = c.Writer.WriteString(": ping\n\n")
			c.Writer.Flush()
		case <-c.Request.Context().Done():
			log.Printf("[SSE] Client disconnected: userID=%d, clientID=%s", userID, clientID)
			return
		}
	}
}

// broadcastNotification 向指定用户的所有已连接 SSE 客户端广播通知
// 使用读锁遍历 + 非阻塞写入，单客户端 channel 满时丢弃不影响其他客户端
func (h *InternalHandler) broadcastNotification(userID int64, notifyType, title, content, deviceSn string) {
	h.sseClientsMu.RLock()
	clients := h.sseClientsByUser[userID]
	// 复制 slice 头部，避免在锁外遍历时数据竞争
	clientsCopy := make([]sseClientEntry, len(clients))
	copy(clientsCopy, clients)
	h.sseClientsMu.RUnlock()

	if len(clientsCopy) == 0 {
		log.Printf("[SSE] No connected client for user %d, notification not sent: %s - %s", userID, notifyType, title)
		return
	}

	log.Printf("[SSE] Broadcasting notification to user %d (%d clients): %s - %s", userID, len(clientsCopy), notifyType, title)

	notification := sseNotification{
		Type:      notifyType,
		Title:     title,
		Content:   content,
		DeviceSN:  deviceSn,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	data, _ := json.Marshal(notification)
	sseMessage := fmt.Sprintf("event: notification\ndata: %s\n\n", string(data))

	// safeSend 非阻塞写入，带 recover 防止客户端断开后 channel 被关闭导致 panic
	safeSend := func(ch chan<- string, msg string) (ok bool) {
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		select {
		case ch <- msg:
			return true
		default:
			return false
		}
	}

	sentCount := 0
	for _, client := range clientsCopy {
		if safeSend(client.ch, sseMessage) {
			sentCount++
		} else {
			log.Printf("[SSE] Channel full or closed for user %d client %s, dropping notification", userID, client.id)
		}
	}
	log.Printf("[SSE] Notification sent to %d/%d clients for user %d", sentCount, len(clientsCopy), userID)
}

// getNotificationUsers 获取对该设备有权限的所有用户ID
// 包括设备直接关联的用户以及通过电站关联的用户
func (h *InternalHandler) getNotificationUsers(ctx context.Context, deviceSN string) ([]int64, error) {
	logger.Info("getNotificationUsers: querying notification users",
		zap.String("device_sn", deviceSN))

	// 查询设备直接关联的用户以及通过电站关联的用户
	rows, err := h.db.Query(ctx, `
		SELECT DISTINCT user_id FROM (
			-- 设备直接关联的用户
			SELECT user_id FROM devices
			WHERE sn = $1 AND user_id > 0 AND deleted_at IS NULL
			UNION
			-- 通过电站关联的用户（设备属于某个电站，电站的创建者也应收到通知）
			SELECT s.user_id FROM devices d
			JOIN stations s ON d.station_id = s.id
			WHERE d.sn = $1 AND d.station_id IS NOT NULL AND s.user_id > 0 AND s.deleted_at IS NULL
		) AS notification_users`, deviceSN)
	if err != nil {
		logger.Error("getNotificationUsers: query failed",
			zap.String("device_sn", deviceSN), zap.Error(err))
		return nil, err
	}
	defer rows.Close()

	var userIDs []int64
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			logger.Warn("getNotificationUsers: failed to scan user_id",
				zap.String("device_sn", deviceSN), zap.Error(err))
			continue
		}
		userIDs = append(userIDs, uid)
	}

	logger.Info("getNotificationUsers: found notification users",
		zap.String("device_sn", deviceSN),
		zap.Int("user_count", len(userIDs)),
		zap.Int64s("user_ids", userIDs))

	return userIDs, nil
}

// notifyAlarmV1 在 V1 告警事件入库成功后补齐通知链路：notifications 表入库、
// SSE 实时广播与 JPush/邮件推送（按用户偏好过滤，extras 携带 alarm_id 供 App 深链到告警详情）。
// 告警抖动由事件表幂等屏障 + JPush 侧 Redis 去重兜底；设备未归属用户时与旧链路一致直接跳过。
func (h *InternalHandler) notifyAlarmV1(ctx context.Context, sn string, data alarmV1Data, alarmID int64) {
	if h.db == nil {
		return
	}
	notifyType, title, content, alarmLevel := alarmV1PushCopy(sn, data)
	var userID, stationID int64
	if err := h.db.QueryRow(ctx,
		`SELECT COALESCE(user_id,0), COALESCE(station_id,0) FROM devices WHERE sn=$1 AND deleted_at IS NULL`, sn,
	).Scan(&userID, &stationID); err != nil {
		logger.Warn("notifyAlarmV1: device lookup failed", zap.String("sn", sn), zap.Error(err))
		return
	}
	if userID == 0 {
		return
	}
	if _, err := h.db.Exec(ctx, `
		INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
	`, sn, stationID, userID, notifyType, title, content); err != nil {
		logger.Warn("notifyAlarmV1: insert notification failed", zap.String("sn", sn), zap.Error(err))
	}
	h.broadcastNotification(userID, notifyType, title, content, sn)

	var extras map[string]string
	if alarmID > 0 {
		extras = map[string]string{"alarm_id": strconv.FormatInt(alarmID, 10)}
	}
	h.sendPushNotification(ctx, notifyType, sn, title, content, alarmLevel, extras)
}

// filterPushUsers 按用户通知偏好过滤推送接收者（委托共享过滤函数，见 push_filter.go）。
func (h *InternalHandler) filterPushUsers(ctx context.Context, userIDs []int64, notifyType string, alarmLevel int) ([]int64, []pushEmailTarget) {
	return filterPushUsersByPrefs(ctx, h.db, h.notifyPrefs, userIDs, notifyType, alarmLevel)
}

// sendPushNotification 按用户通知偏好过滤后发送 JPush 与邮件通知。
// notifications 表入库与 SSE 推送不受偏好影响（通知中心历史照常记录）。
// extras 会合并进 JPush 通知的 extras（在 notify_type/device_sn 之外，如 alarm_id）。
func (h *InternalHandler) sendPushNotification(ctx context.Context, notifyType, deviceSN, title, content string, alarmLevel int, extras map[string]string) {
	if h.jpushService == nil && h.emailService == nil {
		return
	}
	userIDs, err := h.getNotificationUsers(ctx, deviceSN)
	if err != nil || len(userIDs) == 0 {
		return
	}
	jpushIDs, emailTargets := h.filterPushUsers(ctx, userIDs, notifyType, alarmLevel)
	if h.jpushService != nil && len(jpushIDs) > 0 {
		h.jpushService.SendNotificationWithExtrasAsync(ctx, jpushIDs, notifyType, deviceSN, title, content, extras)
	}
	if h.emailService == nil || len(emailTargets) == 0 {
		return
	}
	for _, target := range emailTargets {
		go func(uid int64, email string) {
			if err := h.emailService.SendNotificationEmail(email, title, content, deviceSN); err != nil {
				logger.Warn("sendPushNotification: notification email failed",
					zap.Int64("user_id", uid), zap.String("email", email), zap.Error(err))
			}
		}(target.UserID, target.Email)
	}
}

// =====================================================
// 并机状态 / 三相数据 / 告警事件端点
// =====================================================

// internalParallelStateRequest 并机状态上报请求
type internalParallelStateRequest struct {
	MasterSN         string          `json:"master_sn"`
	StationID        int64           `json:"station_id"`
	Enabled          *bool           `json:"enabled"`
	Mode             string          `json:"mode"`
	Count            int             `json:"count"`
	TotalRatedPower  int             `json:"total_rated_power"`
	TotalActivePower float64         `json:"total_active_power"`
	SyncState        string          `json:"sync_state"`
	Machines         json.RawMessage `json:"machines"`
	ReportedAt       time.Time       `json:"reported_at"`
}

// ParallelState 接收并机状态上报 (POST /api/v1/internal/parallel-state)
// UPSERT 到 device_parallel_state 表，检测拓扑变化并写入 device_parallel_events
func (h *InternalHandler) ParallelState(c *gin.Context) {
	var req internalParallelStateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.StationID == 0 {
		response.Error(c, 400, "station_id is required")
		return
	}
	if req.MasterSN == "" {
		response.Error(c, 400, "master_sn is required")
		return
	}
	if len(req.Machines) == 0 {
		req.Machines = json.RawMessage("[]")
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.ReportedAt.IsZero() {
		req.ReportedAt = time.Now().UTC()
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 查询当前状态（用于拓扑变化检测）
	var oldMasterSN, oldMode, oldSyncState string
	var oldCount, oldTotalRatedPower int
	var oldTotalActivePower float64
	var oldMachines []byte
	err := h.db.QueryRow(ctx, `
		SELECT COALESCE(master_sn,''), COALESCE(mode,''), COALESCE(count,0),
		       COALESCE(total_rated_power,0), COALESCE(total_active_power,0),
		       COALESCE(sync_state,''), COALESCE(machines,'[]')
		FROM device_parallel_state WHERE station_id = $1
	`, req.StationID).Scan(&oldMasterSN, &oldMode, &oldCount, &oldTotalRatedPower,
		&oldTotalActivePower, &oldSyncState, &oldMachines)

	// UPSERT 新状态 (migration 039 表结构: event_time/t/data_hash 由触发器填充)
	_, err = h.db.Exec(ctx, `
		INSERT INTO device_parallel_state (station_id, master_sn, enabled, mode, count, total_rated_power, total_active_power, sync_state, machines, event_time, reported_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, NOW())
		ON CONFLICT (station_id) DO UPDATE SET
			master_sn = EXCLUDED.master_sn,
			enabled = EXCLUDED.enabled,
			mode = EXCLUDED.mode,
			count = EXCLUDED.count,
			total_rated_power = EXCLUDED.total_rated_power,
			total_active_power = EXCLUDED.total_active_power,
			sync_state = EXCLUDED.sync_state,
			machines = EXCLUDED.machines,
			event_time = EXCLUDED.event_time,
			reported_at = EXCLUDED.reported_at,
			updated_at = NOW()
	`, req.StationID, req.MasterSN, enabled, req.Mode, req.Count, req.TotalRatedPower,
		req.TotalActivePower, req.SyncState, []byte(req.Machines), req.ReportedAt)
	if err != nil {
		logger.Error("ParallelState upsert failed", zap.Int64("station_id", req.StationID), zap.Error(err))
		response.Error(c, 500, "upsert parallel state failed")
		return
	}

	// 检测拓扑变化并写入事件日志 (best-effort)
	topologyChanged := oldMasterSN != req.MasterSN ||
		oldMode != req.Mode ||
		oldCount != req.Count ||
		oldTotalRatedPower != req.TotalRatedPower ||
		string(oldMachines) != string(req.Machines)

	if topologyChanged {
		eventType := "topology_changed"
		if oldMasterSN == "" {
			eventType = "parallel_created"
		} else if oldMasterSN != req.MasterSN {
			eventType = "master_switched"
		}

		oldStateJSON := json.RawMessage("null")
		if oldMasterSN != "" {
			oldStateJSON = oldMachines
		}

		if _, err := h.db.Exec(ctx, `
			INSERT INTO device_parallel_events (station_id, master_sn, event_type, old_state, new_state, event_time, occurred_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)
		`, req.StationID, req.MasterSN, eventType, []byte(oldStateJSON), []byte(req.Machines), req.ReportedAt); err != nil {
			logger.Warn("ParallelState: failed to insert parallel event",
				zap.Int64("station_id", req.StationID), zap.String("master_sn", req.MasterSN), zap.Error(err))
		}

		logger.Info("Parallel topology changed",
			zap.Int64("station_id", req.StationID),
			zap.String("old_master", oldMasterSN),
			zap.String("new_master", req.MasterSN),
			zap.String("event_type", eventType))
	}

	response.Success(c, gin.H{"status": "ok"})
}

// internalThreePhaseDataRequest 三相数据上报请求
type internalThreePhaseDataRequest struct {
	SN               string    `json:"sn"`
	EventTime        time.Time `json:"event_time"`
	VoltageL1        float64   `json:"voltage_l1"`
	VoltageL2        float64   `json:"voltage_l2"`
	VoltageL3        float64   `json:"voltage_l3"`
	CurrentL1        float64   `json:"current_l1"`
	CurrentL2        float64   `json:"current_l2"`
	CurrentL3        float64   `json:"current_l3"`
	ActivePowerL1    float64   `json:"active_power_l1"`
	ActivePowerL2    float64   `json:"active_power_l2"`
	ActivePowerL3    float64   `json:"active_power_l3"`
	TotalActivePower float64   `json:"total_active_power"`
	LineVoltageL1L2  float64   `json:"line_voltage_l1l2"`
	LineVoltageL2L3  float64   `json:"line_voltage_l2l3"`
	LineVoltageL3L1  float64   `json:"line_voltage_l3l1"`
	Frequency        float64   `json:"frequency"`
	VoltageUnbalance float64   `json:"voltage_unbalance"`
	CurrentUnbalance float64   `json:"current_unbalance"`
	RawEnvelope      string    `json:"raw_envelope"`
}

// ThreePhaseData 接收三相数据上报 (POST /api/v1/internal/three-phase)
// 写入 device_three_phase_3min 超表，使用 ON CONFLICT DO NOTHING 防止重复
func (h *InternalHandler) ThreePhaseData(c *gin.Context) {
	var req internalThreePhaseDataRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.SN == "" {
		response.Error(c, 400, "sn is required")
		return
	}
	if req.EventTime.IsZero() {
		req.EventTime = time.Now().UTC()
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	var rawEnvelope interface{}
	if req.RawEnvelope != "" {
		rawEnvelope = req.RawEnvelope
	} else {
		rawEnvelope = "{}"
	}

	_, err := h.db.Exec(ctx, `
		INSERT INTO device_three_phase_3min (
			device_sn, event_time, voltage_l1, voltage_l2, voltage_l3,
			current_l1, current_l2, current_l3, active_power_l1, active_power_l2, active_power_l3,
			total_active_power, line_voltage_l1l2, line_voltage_l2l3, line_voltage_l3l1,
			frequency, voltage_unbalance, current_unbalance, raw_envelope
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19::jsonb)
		ON CONFLICT (device_sn, event_time, data_hash) DO NOTHING
	`, req.SN, req.EventTime,
		req.VoltageL1, req.VoltageL2, req.VoltageL3,
		req.CurrentL1, req.CurrentL2, req.CurrentL3,
		req.ActivePowerL1, req.ActivePowerL2, req.ActivePowerL3,
		req.TotalActivePower, req.LineVoltageL1L2, req.LineVoltageL2L3, req.LineVoltageL3L1,
		req.Frequency, req.VoltageUnbalance, req.CurrentUnbalance, rawEnvelope)
	if err != nil {
		logger.Error("ThreePhaseData insert failed", zap.String("sn", req.SN), zap.Error(err))
		response.Error(c, 500, "insert three phase data failed")
		return
	}

	response.Success(c, gin.H{"status": "ok"})
}

// GetParallelState 查询设备并机状态 (GET /api/v1/devices/:sn/parallel-state)
func (h *InternalHandler) GetParallelState(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.BadRequest(c, "sn is required")
		return
	}
	if !h.ensureDeviceAccess(c, sn) {
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// 先查询设备的 station_id，再查并机状态
	var stationID int64
	err := h.db.QueryRow(ctx,
		`SELECT COALESCE(station_id, 0) FROM devices WHERE sn = $1 AND deleted_at IS NULL`, sn,
	).Scan(&stationID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.NotFound(c, "device not found")
		} else {
			logger.Error("GetParallelState device query failed", zap.String("sn", sn), zap.Error(err))
			response.InternalError(c, "query device failed")
		}
		return
	}
	if stationID == 0 {
		response.Success(c, gin.H{"has_parallel": false, "enabled": false})
		return
	}

	var result = make(map[string]interface{})
	var masterSN, mode, syncState string
	var enabled bool
	var count int
	var totalRatedPower int64
	var totalActivePower float64
	var machines []byte
	var reportedAt time.Time

	err = h.db.QueryRow(ctx, `
		SELECT master_sn, enabled, COALESCE(mode,''), count, total_rated_power, total_active_power,
		       sync_state, machines, reported_at
		FROM device_parallel_state WHERE station_id = $1
	`, stationID).Scan(&masterSN, &enabled, &mode, &count, &totalRatedPower, &totalActivePower,
		&syncState, &machines, &reportedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Success(c, gin.H{"has_parallel": false, "enabled": false})
		} else {
			logger.Error("GetParallelState state query failed", zap.Int64("station_id", stationID), zap.Error(err))
			response.InternalError(c, "query parallel state failed")
		}
		return
	}

	var machinesData interface{}
	if err := json.Unmarshal(machines, &machinesData); err != nil {
		logger.Error("GetParallelState machines decode failed", zap.Int64("station_id", stationID), zap.Error(err))
		response.InternalError(c, "decode parallel state failed")
		return
	}

	result["has_parallel"] = enabled
	result["enabled"] = enabled
	result["station_id"] = stationID
	result["master_sn"] = masterSN
	result["mode"] = mode
	result["count"] = count
	result["total_rated_power"] = totalRatedPower
	result["total_active_power"] = totalActivePower
	result["sync_state"] = syncState
	result["machines"] = machinesData
	result["reported_at"] = reportedAt

	response.Success(c, result)
}

// GetThreePhaseHistory 查询设备三相历史数据 (GET /api/v1/devices/:sn/three-phase)
func (h *InternalHandler) GetThreePhaseHistory(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.BadRequest(c, "sn is required")
		return
	}
	if !h.ensureDeviceAccess(c, sn) {
		return
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 500 {
		pageSize = 50
	}
	startTime, endTime, rangeErr := parseProtocolQueryRange(c)
	if rangeErr != nil {
		response.BadRequest(c, rangeErr.Error())
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	var total int64
	countQuery := `SELECT COUNT(*) FROM device_three_phase_3min WHERE device_sn = $1`
	countArgs := []interface{}{sn}
	argIdx := 2
	if startTime != nil {
		countQuery += fmt.Sprintf(` AND event_time >= $%d`, argIdx)
		countArgs = append(countArgs, *startTime)
		argIdx++
	}
	if endTime != nil {
		countQuery += fmt.Sprintf(` AND event_time <= $%d`, argIdx)
		countArgs = append(countArgs, *endTime)
		argIdx++
	}
	if err := h.db.QueryRow(ctx, countQuery, countArgs...).Scan(&total); err != nil {
		logger.Error("GetThreePhaseHistory: failed to count records", zap.String("sn", sn), zap.Error(err))
		response.InternalError(c, "count three phase history failed")
		return
	}

	offset := (page - 1) * pageSize
	dataQuery := `
		SELECT event_time, t, received_at, data_hash, raw_envelope, voltage_l1, voltage_l2, voltage_l3,
		       current_l1, current_l2, current_l3,
		       active_power_l1, active_power_l2, active_power_l3,
		       total_active_power, line_voltage_l1l2, line_voltage_l2l3, line_voltage_l3l1,
		       frequency, voltage_unbalance, current_unbalance
		FROM device_three_phase_3min WHERE device_sn = $1`
	dataArgs := []interface{}{sn}
	argIdx = 2
	if startTime != nil {
		dataQuery += fmt.Sprintf(` AND event_time >= $%d`, argIdx)
		dataArgs = append(dataArgs, *startTime)
		argIdx++
	}
	if endTime != nil {
		dataQuery += fmt.Sprintf(` AND event_time <= $%d`, argIdx)
		dataArgs = append(dataArgs, *endTime)
		argIdx++
	}
	dataQuery += fmt.Sprintf(` ORDER BY event_time DESC LIMIT $%d OFFSET $%d`, argIdx, argIdx+1)
	dataArgs = append(dataArgs, pageSize, offset)

	rows, err := h.db.Query(ctx, dataQuery, dataArgs...)
	if err != nil {
		logger.Error("GetThreePhaseHistory query failed", zap.String("sn", sn), zap.Error(err))
		response.Error(c, 500, "query three phase history failed")
		return
	}
	defer rows.Close()

	items := []map[string]interface{}{}
	for rows.Next() {
		var eventTime, receivedAt time.Time
		var timestamp int64
		var dataHash string
		var rawEnvelope []byte
		var vL1, vL2, vL3, cL1, cL2, cL3, pL1, pL2, pL3, totalP, lv12, lv23, lv31, freq, vUnb, cUnb float64
		if err := rows.Scan(&eventTime, &timestamp, &receivedAt, &dataHash, &rawEnvelope, &vL1, &vL2, &vL3, &cL1, &cL2, &cL3, &pL1, &pL2, &pL3,
			&totalP, &lv12, &lv23, &lv31, &freq, &vUnb, &cUnb); err != nil {
			logger.Error("GetThreePhaseHistory row scan failed", zap.String("sn", sn), zap.Error(err))
			response.InternalError(c, "scan three phase history failed")
			return
		}
		var rawEnvelopeValue any
		if len(rawEnvelope) > 0 && json.Unmarshal(rawEnvelope, &rawEnvelopeValue) != nil {
			rawEnvelopeValue = nil
		}
		items = append(items, map[string]interface{}{
			"event_time":         eventTime,
			"t":                  timestamp,
			"received_at":        receivedAt,
			"data_hash":          dataHash,
			"raw_envelope":       rawEnvelopeValue,
			"voltage_l1":         vL1,
			"voltage_l2":         vL2,
			"voltage_l3":         vL3,
			"current_l1":         cL1,
			"current_l2":         cL2,
			"current_l3":         cL3,
			"active_power_l1":    pL1,
			"active_power_l2":    pL2,
			"active_power_l3":    pL3,
			"total_active_power": totalP,
			"line_voltage_l1l2":  lv12,
			"line_voltage_l2l3":  lv23,
			"line_voltage_l3l1":  lv31,
			"frequency":          freq,
			"voltage_unbalance":  vUnb,
			"current_unbalance":  cUnb,
		})
	}
	if err := rows.Err(); err != nil {
		logger.Error("GetThreePhaseHistory rows failed", zap.String("sn", sn), zap.Error(err))
		response.InternalError(c, "read three phase history failed")
		return
	}

	response.Page(c, items, total, page, pageSize)
}

// GetAlarmEvents 查询设备告警事件历史 (GET /api/v1/devices/:sn/alarm-events)
func (h *InternalHandler) GetAlarmEvents(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.BadRequest(c, "sn is required")
		return
	}
	if !h.ensureDeviceAccess(c, sn) {
		return
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 500 {
		pageSize = 50
	}
	startTime, endTime, rangeErr := parseProtocolQueryRange(c)
	if rangeErr != nil {
		response.BadRequest(c, rangeErr.Error())
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	var total int64
	countQuery := `SELECT COUNT(*) FROM device_alarm_events WHERE device_sn = $1`
	countArgs := []interface{}{sn}
	argIdx := 2
	if startTime != nil {
		countQuery += fmt.Sprintf(` AND event_time >= $%d`, argIdx)
		countArgs = append(countArgs, *startTime)
		argIdx++
	}
	if endTime != nil {
		countQuery += fmt.Sprintf(` AND event_time <= $%d`, argIdx)
		countArgs = append(countArgs, *endTime)
		argIdx++
	}
	if err := h.db.QueryRow(ctx, countQuery, countArgs...).Scan(&total); err != nil {
		logger.Error("GetAlarmEvents: failed to count records", zap.String("sn", sn), zap.Error(err))
		response.InternalError(c, "count alarm events failed")
		return
	}

	offset := (page - 1) * pageSize
	dataQuery := `
		SELECT id, device_sn, station_id, source, code, level, state, active_at, recovered_at,
		       raw_data, event_time, t, received_at, raw_envelope, data_hash, created_at
		FROM device_alarm_events WHERE device_sn = $1`
	dataArgs := []interface{}{sn}
	argIdx = 2
	if startTime != nil {
		dataQuery += fmt.Sprintf(` AND event_time >= $%d`, argIdx)
		dataArgs = append(dataArgs, *startTime)
		argIdx++
	}
	if endTime != nil {
		dataQuery += fmt.Sprintf(` AND event_time <= $%d`, argIdx)
		dataArgs = append(dataArgs, *endTime)
		argIdx++
	}
	dataQuery += fmt.Sprintf(` ORDER BY event_time DESC, id DESC LIMIT $%d OFFSET $%d`, argIdx, argIdx+1)
	dataArgs = append(dataArgs, pageSize, offset)

	rows, err := h.db.Query(ctx, dataQuery, dataArgs...)
	if err != nil {
		logger.Error("GetAlarmEvents query failed", zap.String("sn", sn), zap.Error(err))
		response.Error(c, 500, "query alarm events failed")
		return
	}
	defer rows.Close()

	items := []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var stationID sql.NullInt64
		var source int
		var deviceSN, code, state string
		var level int16
		var activeAt, recoveredAt sql.NullTime
		var rawData, rawEnvelope []byte
		var eventTime, receivedAt, createdAt time.Time
		var timestamp int64
		var dataHash string
		if err := rows.Scan(&id, &deviceSN, &stationID, &source, &code, &level, &state,
			&activeAt, &recoveredAt, &rawData, &eventTime, &timestamp, &receivedAt, &rawEnvelope, &dataHash, &createdAt); err != nil {
			logger.Error("GetAlarmEvents row scan failed", zap.String("sn", sn), zap.Error(err))
			response.InternalError(c, "scan alarm events failed")
			return
		}
		var rawDataVal interface{}
		if len(rawData) > 0 {
			_ = json.Unmarshal(rawData, &rawDataVal)
		}
		var rawEnvelopeVal interface{}
		if len(rawEnvelope) > 0 {
			_ = json.Unmarshal(rawEnvelope, &rawEnvelopeVal)
		}
		item := map[string]interface{}{
			"id":           id,
			"device_sn":    deviceSN,
			"source":       source,
			"code":         code,
			"level":        level,
			"state":        state,
			"event_time":   eventTime,
			"t":            timestamp,
			"received_at":  receivedAt,
			"raw_envelope": rawEnvelopeVal,
			"data_hash":    dataHash,
			"created_at":   createdAt,
			"raw_data":     rawDataVal,
		}
		if name := modbusPanelAlarmEventName(source, code); name != "" {
			item["fault_message"] = name
		}
		if stationID.Valid {
			item["station_id"] = stationID.Int64
		}
		if activeAt.Valid {
			item["active_at"] = activeAt.Time
		}
		if recoveredAt.Valid {
			item["recovered_at"] = recoveredAt.Time
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		logger.Error("GetAlarmEvents rows failed", zap.String("sn", sn), zap.Error(err))
		response.InternalError(c, "read alarm events failed")
		return
	}

	response.Page(c, items, total, page, pageSize)
}

/*
Removed legacy best-effort event/snapshot writers (2026-07-15).
IngestAlarmV1 owns the only supported transactional write path.

// writeAlarmEvent 写入告警事件日志 (best-effort，失败不影响主流程)
func (h *InternalHandler) writeAlarmEvent(ctx context.Context, sn string, stationID sql.NullInt64,
	source int, code string, level int, state string, activeAt, recoveredAt *time.Time, rawData []byte) int64 {
	var activeAtVal, recoveredAtVal interface{}
	if activeAt != nil {
		activeAtVal = *activeAt
	}
	if recoveredAt != nil {
		recoveredAtVal = *recoveredAt
	}
	var sid interface{}
	if stationID.Valid {
		sid = stationID.Int64
	}
	var rawDataVal interface{}
	if len(rawData) > 0 {
		rawDataVal = rawData
	}
	var eventID int64
	err := h.db.QueryRow(ctx, `
		INSERT INTO device_alarm_events (device_sn, station_id, source, code, level, state, active_at, recovered_at, raw_data)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb)
		RETURNING id
	`, sn, sid, source, code, level, state, activeAtVal, recoveredAtVal, rawDataVal).Scan(&eventID)
	if err != nil {
		logger.Warn("writeAlarmEvent failed (best-effort)",
			zap.String("sn", sn), zap.String("code", code), zap.Error(err))
		return 0
	}
	return eventID
}

// captureAlarmSnapshot 从 device_latest_state 表捕获设备状态快照写入 device_alarm_snapshots 表。
// best-effort 操作，失败不影响主流程。
func (h *InternalHandler) captureAlarmSnapshot(ctx context.Context, deviceSN string, alarmEventID int64, snapshotType string) {
	var acActivePower, acVoltage, acCurrent, acFrequency sql.NullFloat64
	var batterySoc, batteryVoltage, batteryCurrent, batteryTemperature sql.NullFloat64
	var inverterTemperature, dcBusVoltage sql.NullFloat64
	var workState sql.NullInt16
	var faultCode sql.NullInt64
	var rawSnapshot []byte

	err := h.db.QueryRow(ctx, `
		SELECT ac_active_power, ac_voltage, ac_current, ac_frequency,
		       battery_soc, battery_voltage, battery_current, battery_temperature,
		       inverter_temperature, dc_bus_voltage, work_state, fault_code,
		       raw_envelope
		FROM device_latest_state WHERE device_sn = $1
	`, deviceSN).Scan(
		&acActivePower, &acVoltage, &acCurrent, &acFrequency,
		&batterySoc, &batteryVoltage, &batteryCurrent, &batteryTemperature,
		&inverterTemperature, &dcBusVoltage, &workState, &faultCode,
		&rawSnapshot,
	)
	if err != nil {
		logger.Warn("Failed to capture alarm snapshot",
			zap.String("sn", deviceSN), zap.String("snapshot_type", snapshotType), zap.Error(err))
		return
	}

	if rawSnapshot == nil {
		rawSnapshot = []byte("{}")
	}

	_, err = h.db.Exec(ctx, `
		INSERT INTO device_alarm_snapshots (device_sn, alarm_event_id, snapshot_type,
		    ac_voltage, ac_current, ac_active_power, ac_frequency,
		    battery_soc, battery_voltage, battery_current, battery_temperature,
		    internal_temperature, dc_bus_voltage, work_state, fault_code, raw_snapshot)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16::jsonb)
	`, deviceSN, alarmEventID, snapshotType,
		acVoltage, acCurrent, acActivePower, acFrequency,
		batterySoc, batteryVoltage, batteryCurrent, batteryTemperature,
		inverterTemperature, dcBusVoltage, workState, faultCode, rawSnapshot)
	if err != nil {
		logger.Warn("Failed to save alarm snapshot",
			zap.String("sn", deviceSN), zap.String("snapshot_type", snapshotType), zap.Error(err))
	}
}
*/
