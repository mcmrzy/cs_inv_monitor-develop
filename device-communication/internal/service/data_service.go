package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"inv-device-server/internal/model"
	"inv-device-server/internal/mqtt"
	"inv-device-server/internal/repository"
	"inv-device-server/pkg/logger"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

type DataService struct {
	repo          *repository.DeviceRepository
	metaRepo      *repository.MetadataRepository
	hub           *mqtt.Hub
	rdb           *redis.Client
	apiServer     string
	internalKey   string
	httpClient    *http.Client
	mqttStats     mqtt.MQTTStats
	dlqPrefixes   []string
	ingestMetrics *IngestMetrics
}

func NewDataService(repo *repository.DeviceRepository, metaRepo *repository.MetadataRepository, hub *mqtt.Hub, rdb *redis.Client, apiServer string, internalKey string) *DataService {
	return &DataService{
		repo:        repo,
		metaRepo:    metaRepo,
		hub:         hub,
		rdb:         rdb,
		apiServer:   strings.TrimRight(apiServer, "/"),
		internalKey: internalKey,
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 50,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
}

func (s *DataService) StartMetadataRefresh(ctx context.Context) {
	if s.metaRepo != nil {
		go s.metaRepo.StartAutoRefresh(ctx, 5*time.Minute)
	}
}

func (s *DataService) IsDeviceOnline(sn string) bool {
	return s.hub.IsDeviceOnline(sn)
}

func (s *DataService) GetMQTTStats() mqtt.MQTTStats {
	return s.hub.GetStats()
}

func (s *DataService) SendCommand(sn string, cmdType string, params map[string]interface{}, rawPayload []byte) error {
	cmd := &mqtt.DeviceCommand{
		DeviceSN:   sn,
		CmdType:    cmdType,
		Params:     params,
		RawPayload: rawPayload,
	}
	s.hub.GetCmdChan() <- cmd
	return nil
}

// QueueCommand 将命令入队到 Redis，设备上线后自动发送
func (s *DataService) QueueCommand(sn string, cmdType string, rawPayload []byte) error {
	if requiresLiveValidation(cmdType) {
		return fmt.Errorf("command %s requires live validation", cmdType)
	}
	if s.rdb == nil {
		return fmt.Errorf("redis not available")
	}

	queueKey := "device:cmd:queue:" + sn
	entry := map[string]interface{}{
		"command":     cmdType,
		"raw_payload": string(rawPayload),
		"t":           time.Now().Unix(),
		"expires_at":  time.Now().Add(24 * time.Hour).Unix(),
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal queue entry failed: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.rdb.RPush(ctx, queueKey, string(data)).Err()
}

// HandleCmdResult 处理设备上报的命令执行结果 (cs_inv/{sn}/cmd_result)
func (s *DataService) HandleCmdResult(sn string, payload []byte) {
	if s.apiServer == "" {
		return
	}
	normalizedPayload, err := normalizeCommandResultPayload(sn, payload)
	if err != nil {
		logger.Warn("Invalid command result payload", zap.String("sn", sn), zap.Error(err))
		return
	}
	payload = normalizedPayload

	// The deployed ESP32 OTA adapter publishes its acceptance ACK on the
	// generic cmd/response topic. Treat an explicit ack+task_id payload as an
	// OTA ACK before forwarding ordinary command results; otherwise the API
	// server never advances the durable device_upgrades row beyond pending.
	var otaAck struct {
		Ack    *bool  `json:"ack"`
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(payload, &otaAck); err == nil && otaAck.Ack != nil && strings.TrimSpace(otaAck.TaskID) != "" {
		s.HandleOTACmdAck(sn, payload)
		return
	}

	// 直接转发原始 JSON 给 API Server，由 API Server 更新 command_logs 和插入通知
	url := s.apiServer + "/api/v1/internal/device-cmd-result"

	resp, err := retryHTTPPost(context.Background(), s.httpClient, url, payload, s.internalKey, DefaultRetryConfig())
	if err != nil {
		logger.Error("notify cmd result failed after retries", zap.String("sn", sn), zap.Error(err))
		return
	}
	defer resp.Body.Close()

	_, _ = io.ReadAll(resp.Body)

	logger.Info("Command result forwarded",
		zap.String("sn", sn), zap.String("payload_size", fmt.Sprintf("%d", len(payload))))
}

// FlushPendingCommands 设备上线时，检查并下发离线命令队列中的积压命令
func (s *DataService) FlushPendingCommands(ctx context.Context, sn string) {
	if s.rdb == nil {
		return
	}

	queueKey := "device:cmd:queue:" + sn
	for {
		// 从队列中取出一个命令
		result, err := s.rdb.LPop(ctx, queueKey).Result()
		if err != nil {
			// 队列为空或出错
			if !errors.Is(err, redis.Nil) {
				logger.Warn("Failed to pop pending command", zap.String("sn", sn), zap.Error(err))
			}
			return
		}

		cmd, err := decodePendingCommand(sn, []byte(result))
		if err != nil {
			logger.Warn("Failed to unmarshal pending command", zap.String("sn", sn), zap.Error(err))
			continue
		}
		// Older releases cached managed OTA payloads here. The database now
		// recovers them with fresh task/firmware checks; replaying this copy
		// could bypass cancellation or send several modules at once.
		var persistedOTA struct {
			UpgradeID int64 `json:"upgrade_id"`
		}
		if mqtt.IsOtaCommand(cmd.CmdType) && json.Unmarshal(cmd.RawPayload, &persistedOTA) == nil && persistedOTA.UpgradeID > 0 {
			continue
		}

		s.hub.GetCmdChan() <- cmd

		logger.Info("Flushed pending command for online device",
			zap.String("sn", sn), zap.String("cmd", cmd.CmdType))

		// 小延迟避免瞬间发送太多命令
		time.Sleep(100 * time.Millisecond)
	}
}

func requiresLiveValidation(cmd string) bool {
	switch cmd {
	case "ac_on", "ac_off", "scheduled_ac_on", "scheduled_ac_off",
		"start_scheduled_grid_charge", "start_scheduled_load_discharge",
		"restart", "self_test", "fault_reset":
		return true
	}
	return false
}

func decodePendingCommand(sn string, raw []byte) (*mqtt.DeviceCommand, error) {
	var queued struct {
		Command    string                 `json:"command"`
		Params     map[string]interface{} `json:"params"`
		TaskID     string                 `json:"task_id"`
		RawPayload string                 `json:"raw_payload"`
		CreatedAt  int64                  `json:"t"`
		ExpiresAt  int64                  `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &queued); err != nil {
		return nil, err
	}
	if queued.Command == "" {
		return nil, fmt.Errorf("queued command is required")
	}
	// Older business services may already have queued a time-sensitive
	// action. Reconnecting cannot revalidate its original preconditions.
	if requiresLiveValidation(queued.Command) {
		return nil, fmt.Errorf("queued command %s requires live validation", queued.Command)
	}
	now := time.Now().Unix()
	if (queued.ExpiresAt > 0 && now >= queued.ExpiresAt) ||
		(queued.ExpiresAt == 0 && queued.CreatedAt > 0 && now-queued.CreatedAt > 300) {
		return nil, fmt.Errorf("queued command %s has expired", queued.TaskID)
	}

	// 优先使用 raw_payload（OTA 命令），否则构造 payload
	var rawPayload []byte
	if queued.RawPayload != "" {
		rawPayload = []byte(queued.RawPayload)
	} else {
		rawPayload = append([]byte(nil), raw...)
	}

	return &mqtt.DeviceCommand{
		DeviceSN:   sn,
		CmdType:    queued.Command,
		Params:     queued.Params,
		RawPayload: rawPayload,
	}, nil
}

// normalizeCommandResultPayload converts the final V1 {t,v,data} response
// envelope into the flat internal API contract while retaining legacy flat
// cmd_result compatibility. The V1 result array is stored as response data;
// the internal result string remains a lifecycle status.
func normalizeCommandResultPayload(sn string, payload []byte) ([]byte, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(payload, &root); err != nil {
		return nil, err
	}
	body := root
	if rawData, ok := root["data"]; ok {
		var candidate map[string]json.RawMessage
		if json.Unmarshal(rawData, &candidate) == nil {
			if _, hasTaskID := candidate["task_id"]; hasTaskID {
				body = candidate
				if _, exists := body["timestamp"]; !exists {
					if timestamp, ok := root["t"]; ok {
						body["timestamp"] = timestamp
					}
				}
			}
		}
	}

	// MQTT routing identifies the device; payload fields cannot override it.
	body["sn"], _ = json.Marshal(sn)
	if rawResult, ok := body["result"]; ok {
		var resultString string
		if json.Unmarshal(rawResult, &resultString) != nil {
			body["data"] = rawResult
			var success bool
			_ = json.Unmarshal(body["success"], &success)
			if success {
				resultString = "success"
			} else {
				resultString = "failed"
			}
			body["result"], _ = json.Marshal(resultString)
		}
	}
	return json.Marshal(body)
}

func (s *DataService) GetRealtimeFromRedis(ctx context.Context, sn string) (*model.DeviceRealtime, error) {
	if s.rdb == nil {
		return nil, fmt.Errorf("redis not available")
	}
	cacheKey := "realtime:latest:" + sn
	data, err := s.rdb.Get(ctx, cacheKey).Bytes()
	if err != nil {
		return nil, err
	}
	var rt model.DeviceRealtime
	if err := json.Unmarshal(data, &rt); err != nil {
		return nil, err
	}
	return &rt, nil
}

func (s *DataService) SyncDeviceStatus(ctx context.Context, sn string, status int) {
	s.notifyAPIServerStatus(sn, status)
}

func (s *DataService) notifyAPIServerStatus(sn string, status int) {
	if s.apiServer == "" {
		return
	}

	// 如果设备处于故障状态，不发送 status=1 覆盖故障
	if status == 1 && s.rdb != nil {
		ctx := context.Background()
		faultKey := "fault_report:" + sn
		if faultVal, err := s.rdb.Get(ctx, faultKey).Result(); err == nil && faultVal == "2" {
			return
		}
	}

	bodyData := map[string]interface{}{
		"sn":     sn,
		"status": status,
	}
	body, err := json.Marshal(bodyData)
	if err != nil {
		logger.Error("Failed to marshal status body", zap.String("sn", sn), zap.Error(err))
		return
	}
	url := s.apiServer + "/api/v1/internal/device-status"

	resp, err := retryHTTPPost(context.Background(), s.httpClient, url, body, s.internalKey, DefaultRetryConfig())
	if err != nil {
		logger.Error("notify device status failed after retries", zap.String("sn", sn), zap.Error(err))
		return
	}
	defer resp.Body.Close()

	_, _ = io.ReadAll(resp.Body)
}

func (s *DataService) notifyAPIServerInfo(info *model.DeviceInfo) {
	if s.apiServer == "" {
		return
	}

	bodyData := map[string]interface{}{
		"sn":           info.SN,
		"model":        info.Model,
		"firmware_arm": info.FirmwareARM,
		"firmware_esp": info.FirmwareESP,
		"firmware_dsp": info.FirmwareDSP,
		"firmware_bms": info.FirmwareBMS,
		"rated_power":  info.RatedPower,
	}
	body, err := json.Marshal(bodyData)
	if err != nil {
		logger.Error("Failed to marshal info body", zap.String("sn", info.SN), zap.Error(err))
		return
	}
	url := s.apiServer + "/api/v1/internal/device-info"

	resp, err := retryHTTPPost(context.Background(), s.httpClient, url, body, s.internalKey, DefaultRetryConfig())
	if err != nil {
		logger.Error("notify device info failed after retries", zap.String("sn", info.SN), zap.Error(err))
		return
	}
	defer resp.Body.Close()

	_, _ = io.ReadAll(resp.Body)
}

func (s *DataService) GetOnlineDeviceSNs() []string {
	return s.hub.GetOnlineDeviceSNs()
}

func (s *DataService) IsOnlineViaRedis(ctx context.Context, sn string) bool {
	if s.rdb == nil {
		return false
	}
	// Check if the heartbeat key exists (TTL handles expiry automatically)
	return s.rdb.Exists(ctx, "device:heartbeat:"+sn).Val() > 0
}

func (s *DataService) HandleOTACmdAck(sn string, payload []byte) {
	if s.apiServer == "" {
		return
	}

	// 解析设备上报的 ACK 消息
	// 设备格式：{"ack": true, "task_id": "xxx", "message": "开始升级", "timestamp": 1782703114}
	var devicePayload struct {
		Ack       bool   `json:"ack"`
		TaskID    string `json:"task_id"`
		Message   string `json:"message"`
		Timestamp int64  `json:"timestamp"`
	}

	if err := json.Unmarshal(payload, &devicePayload); err != nil {
		logger.Error("Failed to parse OTA cmd_ack payload", zap.String("sn", sn), zap.Error(err))
		return
	}

	// 构建 API Server 期望的格式
	apiPayload := map[string]interface{}{
		"device_sn": sn,
		"ack":       devicePayload.Ack,
		"task_id":   devicePayload.TaskID,
		"message":   devicePayload.Message,
		"timestamp": devicePayload.Timestamp,
	}

	transformed, err := json.Marshal(apiPayload)
	if err != nil {
		logger.Error("Failed to marshal OTA cmd_ack", zap.String("sn", sn), zap.Error(err))
		return
	}

	// 转发给 API Server
	url := s.apiServer + "/api/v1/internal/ota-cmd-ack"

	resp, err := retryHTTPPost(context.Background(), s.httpClient, url, transformed, s.internalKey, DefaultRetryConfig())
	if err != nil {
		logger.Error("notify OTA cmd_ack failed after retries", zap.String("sn", sn), zap.Error(err))
		return
	}
	defer resp.Body.Close()

	_, _ = io.ReadAll(resp.Body)

	logger.Info("OTA cmd_ack forwarded",
		zap.String("sn", sn),
		zap.Bool("ack", devicePayload.Ack),
		zap.String("task_id", devicePayload.TaskID))
}

func (s *DataService) HandleOTAStatus(sn string, payload []byte) {
	if s.apiServer == "" {
		return
	}

	// 调试日志：打印原始 payload
	logger.Info("Raw OTA status payload",
		zap.String("sn", sn),
		zap.String("payload", string(payload)))

	// 解析设备上报的 OTA 状态，转换为 API Server 期望的格式
	// 设备可能发送嵌套格式: {"data": {...}, "timestamp": ...}
	// 或者扁平格式: {"device_id":"...", "state":"upgrading", "progress":45, ...}

	// 先尝试解析嵌套格式
	var envelope struct {
		Data      json.RawMessage `json:"data"`
		Timestamp int64           `json:"timestamp"`
	}

	var actualPayload []byte
	if err := json.Unmarshal(payload, &envelope); err == nil && envelope.Data != nil {
		// 嵌套格式，使用 data 字段的内容
		actualPayload = envelope.Data
	} else {
		// 扁平格式，直接使用原始 payload
		actualPayload = payload
	}

	var devicePayload struct {
		Ack             bool   `json:"ack"`
		TaskID          string `json:"task_id"`
		DeviceID        string `json:"device_id"`
		FirmwareID      *int64 `json:"firmware_id"`
		CurrentVersion  string `json:"current_version"`
		State           string `json:"state"`
		Progress        int    `json:"progress"`
		Stage           string `json:"stage"`
		StageProgress   *int   `json:"stage_progress"`
		OverallProgress *int   `json:"overall_progress"`
		StatusMessage   string `json:"status_message"`
		ErrorMessage    string `json:"error_message"`
		Message         string `json:"message"`
		Timestamp       int64  `json:"timestamp"`
	}

	if err := json.Unmarshal(actualPayload, &devicePayload); err != nil {
		logger.Error("Failed to parse OTA status payload", zap.String("sn", sn), zap.Error(err))
		return
	}

	// ACK 确认消息，不需要转发
	if devicePayload.Ack {
		logger.Info("OTA ACK received", zap.String("sn", sn), zap.String("task_id", devicePayload.TaskID))
		return
	}

	// 构建 API Server 期望的格式
	apiPayload := map[string]interface{}{
		"device_sn": sn,
		"status":    devicePayload.State,
		"progress":  devicePayload.Progress,
	}
	if devicePayload.TaskID != "" {
		apiPayload["task_id"] = devicePayload.TaskID
	}
	if devicePayload.Stage != "" {
		apiPayload["stage"] = devicePayload.Stage
	}
	if devicePayload.StageProgress != nil {
		apiPayload["stage_progress"] = *devicePayload.StageProgress
	}
	if devicePayload.OverallProgress != nil {
		apiPayload["overall_progress"] = *devicePayload.OverallProgress
	}

	// 传递 firmware_id（如果设备上报了）
	if devicePayload.FirmwareID != nil {
		apiPayload["firmware_id"] = *devicePayload.FirmwareID
	}

	// 优先使用 status_message，其次使用 error_message
	if devicePayload.StatusMessage != "" {
		apiPayload["message"] = devicePayload.StatusMessage
	} else if devicePayload.ErrorMessage != "" {
		apiPayload["message"] = devicePayload.ErrorMessage
	} else if devicePayload.Message != "" {
		apiPayload["message"] = devicePayload.Message
	}

	// 失败时包含错误码
	if devicePayload.State == "failed" && devicePayload.ErrorMessage != "" {
		apiPayload["err_code"] = 1
	}

	transformed, err := json.Marshal(apiPayload)
	if err != nil {
		logger.Error("Failed to marshal transformed OTA status", zap.String("sn", sn), zap.Error(err))
		return
	}

	// 转发给 API Server
	url := s.apiServer + "/api/v1/internal/ota-status"

	resp, err := retryHTTPPost(context.Background(), s.httpClient, url, transformed, s.internalKey, DefaultRetryConfig())
	if err != nil {
		logger.Error("notify OTA status failed after retries", zap.String("sn", sn), zap.Error(err))
		return
	}
	defer resp.Body.Close()

	_, _ = io.ReadAll(resp.Body)

	logger.Info("OTA status forwarded",
		zap.String("sn", sn),
		zap.String("state", devicePayload.State),
		zap.Int("progress", devicePayload.Progress))
}

func (s *DataService) GetOnlineSNsFromRedis(ctx context.Context) []string {
	if s.rdb == nil {
		return nil
	}

	// Primary: O(1) retrieval from Redis Set (secondary index maintained by Hub)
	sns, err := s.rdb.SMembers(ctx, "device:online_set").Result()
	if err == nil && len(sns) > 0 {
		return sns
	}

	// Fallback: scan heartbeat keys when set is empty (e.g. before initial rebuild)
	var result []string
	var cursor uint64
	for {
		keys, nextCursor, err := s.rdb.Scan(ctx, cursor, "device:heartbeat:*", 1000).Result()
		if err != nil {
			break
		}
		for _, key := range keys {
			result = append(result, strings.TrimPrefix(key, "device:heartbeat:"))
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
	return result
}
