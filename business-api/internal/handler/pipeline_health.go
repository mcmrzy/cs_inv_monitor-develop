package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"inv-api-server/pkg/response"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// PipelineHealthStatus represents the health status of a single service in the pipeline
type PipelineHealthStatus struct {
	ServiceName    string            `json:"service_name"`
	ServiceType    string            `json:"service_type"` // bridge, device-server, api
	Status         string            `json:"status"`       // ok, degraded, down
	LastCheckTime  time.Time         `json:"last_check_time"`
	Message        string            `json:"message,omitempty"`
	ResponseTimeMs int64             `json:"response_time_ms,omitempty"`
	Metrics        map[string]string `json:"metrics,omitempty"`
}

// ServiceHealth is the health status of a single service (frontend-friendly format)
type ServiceHealth struct {
	Status         string `json:"status"`
	LastHeartbeat  string `json:"last_heartbeat"`
	KafkaConnected bool   `json:"kafka_connected,omitempty"`
	KafkaLag       int    `json:"kafka_lag,omitempty"`
	Redis          string `json:"redis,omitempty"`
	DbPoolActive   int    `json:"db_pool_active,omitempty"`
}

// PipelineServices groups service health by name
type PipelineServices struct {
	Bridge       ServiceHealth `json:"bridge"`
	DeviceServer ServiceHealth `json:"device-server"`
	API          ServiceHealth `json:"api"`
}

// PipelineSummary contains summary metrics
type PipelineSummary struct {
	OnlineDevices  int    `json:"online_devices"`
	TotalDevices   int    `json:"total_devices"`
	ConnectionRate string `json:"connection_rate"`
}

// PipelineHealthResponse is the aggregated response for pipeline health check
type PipelineHealthResponse struct {
	OverallStatus string           `json:"overall_status"` // ok, degraded, down
	Services      PipelineServices `json:"services"`
	Summary       PipelineSummary  `json:"summary"`
}

// PipelineMetricsResponse contains aggregated metrics for the data pipeline
type PipelineMetricsResponse struct {
	OnlineDeviceCount   int       `json:"online_device_count"`
	TotalDeviceCount    int       `json:"total_device_count"`
	MessageRate         *float64  `json:"message_rate"`
	DLQPending          int       `json:"dlq_pending"`
	KafkaLag            *float64  `json:"kafka_lag"`
	CommandsSent        int       `json:"commands_sent"`
	CommandsAcked       int       `json:"commands_acked"`
	CommandsExpired     int       `json:"commands_expired"`
	CommandsApplied     int       `json:"commands_applied"`
	CommandsAppliedRate *float64  `json:"commands_applied_rate"`
	CommandsSuccessRate *float64  `json:"commands_success_rate"`
	SnapshotTime        time.Time `json:"snapshot_time"`
}

// PipelineHealthHandler handles pipeline health aggregation endpoints
type PipelineHealthHandler struct {
	mu     sync.Mutex
	cached *PipelineMetricsResponse
	rdb    *redis.Client
	db     *pgxpool.Pool
}

// NewPipelineHealthHandler creates a new PipelineHealthHandler instance
func NewPipelineHealthHandler(rdb *redis.Client, db *pgxpool.Pool) *PipelineHealthHandler {
	return &PipelineHealthHandler{
		rdb: rdb,
		db:  db,
	}
}

// GetPipelineHealth aggregates health status from all services in the pipeline
// @Summary Get pipeline health status
// @Description Get aggregated health status from all services (bridge, device-server, api)
// @Tags System Health
// @Router /api/v1/system/pipeline-health [get]
func (h *PipelineHealthHandler) GetPipelineHealth(c *gin.Context) {
	ctx := c.Request.Context()

	// Check MQTT Bridge
	bridgeStart := time.Now()
	bridgeStatus := h.checkServiceHealth(ctx, "mqtt-bridge", "bridge", "pipeline:health:bridge")
	bridgeDuration := time.Since(bridgeStart).Milliseconds()
	if len(bridgeStatus.Metrics) == 0 {
		bridgeStatus.Metrics = make(map[string]string)
	}
	bridgeStatus.Metrics["response_time_ms"] = strconv.FormatInt(bridgeDuration, 10)
	hasDown := false
	hasDegraded := false
	if bridgeStatus.Status == "down" {
		hasDown = true
	} else if bridgeStatus.Status == "degraded" {
		hasDegraded = true
	}

	// Check Device Server
	deviceServerStart := time.Now()
	deviceServerStatus := h.checkServiceHealth(ctx, "device-server", "device-server", "pipeline:health:device-server")
	deviceServerDuration := time.Since(deviceServerStart).Milliseconds()
	if len(deviceServerStatus.Metrics) == 0 {
		deviceServerStatus.Metrics = make(map[string]string)
	}
	deviceServerStatus.Metrics["response_time_ms"] = strconv.FormatInt(deviceServerDuration, 10)
	if deviceServerStatus.Status == "down" {
		hasDown = true
	} else if deviceServerStatus.Status == "degraded" {
		hasDegraded = true
	}

	// Check API Server
	apiStart := time.Now()
	apiStatus := h.checkServiceHealth(ctx, "api-server", "api", "pipeline:health:api")
	apiDuration := time.Since(apiStart).Milliseconds()
	if len(apiStatus.Metrics) == 0 {
		apiStatus.Metrics = make(map[string]string)
	}
	apiStatus.Metrics["response_time_ms"] = strconv.FormatInt(apiDuration, 10)
	if apiStatus.Status == "down" {
		hasDown = true
	} else if apiStatus.Status == "degraded" {
		hasDegraded = true
	}

	// Calculate overall status
	var overallStatus string
	if hasDown {
		overallStatus = "down"
	} else if hasDegraded {
		overallStatus = "degraded"
	} else {
		overallStatus = "ok"
	}

	// Get device counts for summary
	snapshot, err := h.snapshot(ctx)
	if err != nil {
		response.InternalError(c, "Failed to get device count")
		return
	}
	onlineCount, totalCount := snapshot.OnlineDeviceCount, snapshot.TotalDeviceCount
	connRate := "0%"
	if totalCount > 0 {
		connRate = fmt.Sprintf("%.1f%%", float64(onlineCount)/float64(totalCount)*100)
	}

	// Assemble services object
	now := time.Now().UTC().Format(time.RFC3339)
	services := PipelineServices{
		Bridge: ServiceHealth{
			Status:        bridgeStatus.Status,
			LastHeartbeat: now,
		},
		DeviceServer: ServiceHealth{
			Status:        deviceServerStatus.Status,
			LastHeartbeat: now,
		},
		API: ServiceHealth{
			Status:        apiStatus.Status,
			LastHeartbeat: now,
		},
	}

	response.Success(c, PipelineHealthResponse{
		OverallStatus: overallStatus,
		Services:      services,
		Summary: PipelineSummary{
			OnlineDevices:  onlineCount,
			TotalDevices:   totalCount,
			ConnectionRate: connRate,
		},
	})
}

// checkServiceHealth checks the health of a specific service by reading Redis key
func (h *PipelineHealthHandler) checkServiceHealth(ctx context.Context, serviceName, serviceType, healthKey string) PipelineHealthStatus {
	val, err := h.rdb.Get(ctx, healthKey).Result()
	if err != nil {
		if err == redis.Nil {
			return PipelineHealthStatus{
				ServiceName:   serviceName,
				ServiceType:   serviceType,
				Status:        "down",
				LastCheckTime: time.Now().UTC(),
				Message:       "health key not found",
			}
		}
		return PipelineHealthStatus{
			ServiceName:   serviceName,
			ServiceType:   serviceType,
			Status:        "down",
			LastCheckTime: time.Now().UTC(),
			Message:       fmt.Sprintf("Redis error: %v", err),
		}
	}

	// Handle both simple status strings and JSON payloads
	// Simple: "ok", "degraded", "down"
	// JSON: {"status": "alive", "ts": 1234567890}
	statusVal := val
	if len(val) > 0 && val[0] == '{' {
		var payload map[string]interface{}
		if json.Unmarshal([]byte(val), &payload) == nil {
			if s, ok := payload["status"]; ok {
				statusVal = fmt.Sprintf("%v", s)
			}
		}
	}

	switch statusVal {
	case "ok", "alive":
		return PipelineHealthStatus{
			ServiceName:   serviceName,
			ServiceType:   serviceType,
			Status:        "ok",
			LastCheckTime: time.Now().UTC(),
		}
	case "degraded":
		return PipelineHealthStatus{
			ServiceName:   serviceName,
			ServiceType:   serviceType,
			Status:        "degraded",
			LastCheckTime: time.Now().UTC(),
			Message:       "service running but with issues",
		}
	case "down":
		return PipelineHealthStatus{
			ServiceName:   serviceName,
			ServiceType:   serviceType,
			Status:        "down",
			LastCheckTime: time.Now().UTC(),
			Message:       "service is down",
		}
	default:
		return PipelineHealthStatus{
			ServiceName:   serviceName,
			ServiceType:   serviceType,
			Status:        "degraded",
			LastCheckTime: time.Now().UTC(),
			Message:       fmt.Sprintf("unexpected status: %s", statusVal),
		}
	}
}

// GetPipelineMetrics retrieves aggregated metrics for the data pipeline
// @Summary Get pipeline metrics
// @Description Get aggregated metrics including device counts, message rates, and Kafka lag
// @Tags System Health
// @Router /api/v1/system/pipeline-metrics [get]
func (h *PipelineHealthHandler) GetPipelineMetrics(c *gin.Context) {
	metrics, err := h.snapshot(c.Request.Context())
	if err != nil {
		response.InternalError(c, "Failed to get device count")
		return
	}
	response.Success(c, metrics)
}

// The health card, metrics view and SSE subscribers share one immutable snapshot.
func (h *PipelineHealthHandler) snapshot(ctx context.Context) (*PipelineMetricsResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cached != nil && time.Since(h.cached.SnapshotTime) < 10*time.Second {
		return h.cached, nil
	}
	metrics := &PipelineMetricsResponse{
		SnapshotTime: time.Now().UTC(),
	}

	// Get online device count from active heartbeat keys
	onlineCount, err := h.getOnlineDeviceCount(ctx)
	if err != nil {
		return nil, err
	}
	metrics.OnlineDeviceCount = onlineCount

	// Get total device count from database
	totalCount := h.getTotalDeviceCount(ctx)
	metrics.TotalDeviceCount = totalCount

	// Get message rate from Redis or calculate
	metrics.MessageRate, metrics.KafkaLag = h.readSample(ctx)

	// Get DLQ pending count
	metrics.DLQPending = h.getDLQPendingCount(ctx)

	// Get command stats from database
	h.getCommandStats(ctx, metrics)

	h.cached = metrics
	return metrics, nil
}

// getOnlineDeviceCount gets the count of online devices from Redis heartbeat keys
func (h *PipelineHealthHandler) getOnlineDeviceCount(ctx context.Context) (int, error) {
	// Count device:heartbeat:* keys using SCAN
	keys := 0
	cursor := uint64(0)

	for {
		k, nextCursor, err := h.rdb.Scan(ctx, cursor, "device:heartbeat:*", 100).Result()
		if err != nil {
			return 0, err
		}
		keys += len(k)
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}

	return keys, nil
}

// getTotalDeviceCount gets the total number of devices from database
func (h *PipelineHealthHandler) getTotalDeviceCount(ctx context.Context) int {
	if h.db == nil {
		return 0
	}
	var count int
	err := h.db.QueryRow(ctx, "SELECT COUNT(*) FROM devices WHERE deleted_at IS NULL").Scan(&count)
	if err != nil {
		return 0
	}
	return count
}

func (h *PipelineHealthHandler) readSample(ctx context.Context) (*float64, *float64) {
	raw, err := h.rdb.Get(ctx, "pipeline:metrics:snapshot").Bytes()
	var sample struct {
		Rate *float64  `json:"message_rate"`
		Lag  *float64  `json:"kafka_lag"`
		At   time.Time `json:"sample_time"`
	}
	if err == redis.Nil {
		return nil, h.getAverageKafkaLag(ctx)
	}
	if err != nil || json.Unmarshal(raw, &sample) != nil {
		return nil, nil
	}
	if !sample.At.IsZero() && (time.Since(sample.At) > 45*time.Second || time.Until(sample.At) > time.Minute) {
		return nil, nil
	}
	if sample.Rate != nil && *sample.Rate < 0 {
		sample.Rate = nil
	}
	if sample.Lag != nil && *sample.Lag < 0 {
		sample.Lag = nil
	}
	// Only legacy producers omitted sample_time. A timed sample without lag
	// means the current probe failed and must not inherit an old healthy value.
	if sample.At.IsZero() && sample.Lag == nil {
		sample.Lag = h.getAverageKafkaLag(ctx)
	}
	return sample.Rate, sample.Lag
}

// getDLQPendingCount gets the total number of messages in all DLQs
func (h *PipelineHealthHandler) getDLQPendingCount(ctx context.Context) int {
	total := 0

	// Count messages in each consumer's DLQ
	consumerTypes := []string{"bridge", "device-server", "api"}
	for _, consumerType := range consumerTypes {
		key := fmt.Sprintf("kafka:dlq:%s", consumerType)
		count, err := h.rdb.LLen(ctx, key).Result()
		if err == nil {
			total += int(count)
		}
	}

	return total
}

// getAverageKafkaLag gets the average Kafka consumer lag across all consumers
func (h *PipelineHealthHandler) getAverageKafkaLag(ctx context.Context) *float64 {
	totalLag := 0.0
	count := 0

	// Check various Kafka lag metrics in Redis
	lagKeys := []string{
		"kafka:lag:bridge-consumer",
		"kafka:lag:device-server-consumer",
		"kafka:lag:api-consumer",
	}

	for _, key := range lagKeys {
		val, err := h.rdb.Get(ctx, key).Result()
		if err == nil {
			lag, parseErr := strconv.ParseFloat(val, 64)
			if parseErr == nil && lag >= 0 && !math.IsInf(lag, 0) {
				totalLag += lag
				count++
			}
		}
	}

	if count == 0 {
		return nil
	}
	avg := totalLag / float64(count)
	return &avg
}

func (h *PipelineHealthHandler) getCommandStats(ctx context.Context, m *PipelineMetricsResponse) {
	if h.db == nil {
		success, e1 := h.rdb.Get(ctx, "pipeline:metrics:commands:success").Int()
		failure, e2 := h.rdb.Get(ctx, "pipeline:metrics:commands:failure").Int()
		if e1 != nil || e2 != nil || success < 0 || failure < 0 {
			return
		}
		m.CommandsSent = success + failure
		m.CommandsAcked = success
	} else {
		// Transport acknowledgement and verified device application are separate.
		err := h.db.QueryRow(ctx, `SELECT count(*),
 count(*) FILTER (WHERE status IN ('success','acknowledged','executing','submitted','applied','completed') OR acknowledged_at IS NOT NULL),
 count(*) FILTER (WHERE status IN ('expired','timeout')),
 count(*) FILTER (WHERE status IN ('applied','completed') OR (status='success' AND response_data->>'stage' IN ('applied','completed')))
 FROM device_commands WHERE created_at>=now()-interval '24 hours'`).Scan(&m.CommandsSent, &m.CommandsAcked, &m.CommandsExpired, &m.CommandsApplied)
		if err != nil {
			return
		}
	}
	if m.CommandsSent == 0 {
		return
	}
	rate := float64(m.CommandsAcked) * 100 / float64(m.CommandsSent)
	m.CommandsSuccessRate = &rate
	if h.db != nil {
		applied := float64(m.CommandsApplied) * 100 / float64(m.CommandsSent)
		m.CommandsAppliedRate = &applied
	}
}

// PingRedis returns PONG if Redis is reachable
func (h *PipelineHealthHandler) PingRedis(c *gin.Context) {
	ctx := c.Request.Context()

	result := h.rdb.Ping(ctx)
	if result.Err() != nil {
		response.InternalError(c, "Redis ping failed")
		return
	}

	response.Success(c, gin.H{
		"status":  "pong",
		"message": "Redis is healthy",
	})
}
