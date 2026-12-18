package model

import (
	"encoding/json"
	"time"
)

type User struct {
	ID           int64  `json:"id"`
	Phone        string `json:"phone"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"`
	// HasPassword 表示账号是否已设置密码（无密码账号可通过修改密码接口直接设置）
	HasPassword   bool       `json:"has_password"`
	Nickname      string     `json:"nickname"`
	Avatar        string     `json:"avatar"`
	IsSystemAdmin bool       `json:"is_system_admin"`
	RegionID      *int64     `json:"region_id"`
	Status        int        `json:"status"`
	Timezone      string     `json:"timezone"`
	Country       string     `json:"country"`
	RegionName    string     `json:"region_name"`
	Bio           string     `json:"bio"`
	LastLoginAt   *time.Time `json:"last_login_at"`
	LastLoginIP   string     `json:"last_login_ip"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type Station struct {
	ID           int64      `json:"id"`
	UserID       int64      `json:"user_id"`
	Name         string     `json:"name"`
	Country      string     `json:"country"`
	Province     string     `json:"province"`
	City         string     `json:"city"`
	District     string     `json:"district"`
	Address      string     `json:"address"`
	Capacity     float64    `json:"capacity"`
	PanelCount   int        `json:"panel_count"`
	PeakPrice    float64    `json:"peak_price"`
	ValleyPrice  float64    `json:"valley_price"`
	Latitude     float64    `json:"latitude"`
	Longitude    float64    `json:"longitude"`
	Timezone     string     `json:"timezone"`
	Status       int        `json:"status"`
	CardImageURL *string    `json:"card_image_url,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DeletedAt    *time.Time `json:"-"`
}

type Device struct {
	BoundModel     string         `json:"bound_model,omitempty"`
	ReportedModel  string         `json:"reported_model,omitempty"`
	Diagnostics    map[string]any `json:"diagnostics,omitempty"`
	ID             int64          `json:"id"`
	SN             string         `json:"sn"`
	Model          string         `json:"model"`
	ModelID        int64          `json:"model_id"`
	ModelCategory  string         `json:"model_category"`
	Manufacturer   string         `json:"manufacturer"`
	FirmwareArm    string         `json:"firmware_arm"`
	FirmwareEsp    string         `json:"firmware_esp"`
	FirmwareDSP    string         `json:"firmware_dsp"`
	FirmwareBMS    string         `json:"firmware_bms"`
	MainVersion    string         `json:"main_version"`
	DeviceType     string         `json:"device_type"`
	RatedPower     float64        `json:"rated_power"`
	RatedPowerW    int            `json:"rated_power_w"` // V2.1：协议原值 W（rated_power 为派生 kW）
	RatedVoltage   float64        `json:"rated_voltage"`
	RatedFreq      float64        `json:"rated_freq"`
	BatteryVoltage float64        `json:"battery_voltage"`
	BatteryType    string         `json:"battery_type"`
	CellCount      int            `json:"cell_count"`
	// V2.1 只读信息扩展（096 迁移列）
	Phase              string                 `json:"phase"`
	InverterModule     string                 `json:"inverter_module"`
	HardwareVersion    string                 `json:"hardware_version"`
	BootloaderVersion  string                 `json:"bootloader_version"`
	InfoReportedAt     *time.Time             `json:"info_reported_at"`
	StationID          *int64                 `json:"station_id"`
	StationName        string                 `json:"station_name"`
	Alias              string                 `json:"alias"`
	Remark             string                 `json:"remark"`
	UserID             int64                  `json:"user_id"`
	Owner              *DeviceOwner           `json:"owner"`
	Timezone           string                 `json:"timezone"`
	Status             int                    `json:"status"`
	CurrentPower       float64                `json:"current_power"`
	DailyEnergy        float64                `json:"daily_energy"`
	TelemetryUpdatedAt *time.Time             `json:"telemetry_updated_at,omitempty"`
	BMSSummary         map[string]interface{} `json:"bms_summary,omitempty"`
	LastOnlineAt       *time.Time             `json:"last_online_at"`
	CreatedAt          time.Time              `json:"created_at"`
	UpdatedAt          time.Time              `json:"updated_at"`
}

type DeviceOwner struct {
	Nickname string `json:"nickname"`
	Phone    string `json:"phone"`
}

// OfflineOpLog represents one local operation log uploaded by the App
// (BLE local mode, design doc §4.2).
type OfflineOpLog struct {
	LogID    string                 `json:"log_id"`
	DeviceSN string                 `json:"device_sn"`
	Action   string                 `json:"action"`
	Params   map[string]interface{} `json:"params"`
	Result   string                 `json:"result"`
	Channel  string                 `json:"channel"`
	OpTime   time.Time              `json:"op_time"`
}

// OfflineLogStatus is the terminal outcome of one uploaded offline log.
// The status describes server-side audit ingestion only; it never asserts that
// a device command or OTA operation completed successfully.
type OfflineLogStatus string

const (
	OfflineLogAccepted  OfflineLogStatus = "accepted"
	OfflineLogDuplicate OfflineLogStatus = "duplicate"
	OfflineLogRejected  OfflineLogStatus = "rejected"
)

// OfflineLogResult preserves the client-generated id so a partial batch can
// be retried safely without inferring outcomes from item order.
type OfflineLogResult struct {
	LogID  string           `json:"log_id"`
	Status OfflineLogStatus `json:"status"`
	Reason string           `json:"reason,omitempty"`
}

// OfflineLogBatchResult retains accepted/duplicates for legacy clients and
// adds deterministic per-log outcomes for v2-capable clients.
type OfflineLogBatchResult struct {
	Accepted   int                `json:"accepted"`
	Duplicates int                `json:"duplicates"`
	Rejected   int                `json:"rejected"`
	Results    []OfflineLogResult `json:"results"`
}

type DeviceRealtimeData struct {
	DeviceSN              string    `json:"device_sn"`
	DataTime              time.Time `json:"data_time"`
	Online                bool      `json:"online"`
	Manufacturer          string    `json:"manufacturer"`
	Model                 string    `json:"model"`
	DeviceTypeCode        int       `json:"device_type_code"`
	ArmVersion            string    `json:"arm_version"`
	DSPVersion            string    `json:"dsp_version"`
	ProtocolNumber        int       `json:"protocol_number"`
	ProtocolVersion       int       `json:"protocol_version"`
	NominalActivePower    float64   `json:"nominal_active_power"`
	NominalReactivePower  float64   `json:"nominal_reactive_power"`
	OutputType            int       `json:"output_type"`
	DailyPowerYields      float64   `json:"daily_power_yields"`
	TotalPowerYields      float64   `json:"total_power_yields"`
	TotalPowerYields01    float64   `json:"total_power_yields_01"`
	MonthlyPowerYields    float64   `json:"monthly_power_yields"`
	TotalRunningTime      int       `json:"total_running_time"`
	DailyRunningTime      int       `json:"daily_running_time"`
	InternalTemperature   float64   `json:"internal_temperature"`
	MPPTVoltage           []float64 `json:"mppt_voltage"`
	MPPTCurrent           []float64 `json:"mppt_current"`
	TotalDCPower          float64   `json:"total_dc_power"`
	PhaseAVoltage         float64   `json:"phase_a_voltage"`
	PhaseBVoltage         float64   `json:"phase_b_voltage"`
	PhaseCVoltage         float64   `json:"phase_c_voltage"`
	PhaseACurrent         float64   `json:"phase_a_current"`
	PhaseBCurrent         float64   `json:"phase_b_current"`
	PhaseCCurrent         float64   `json:"phase_c_current"`
	TotalActivePower      float64   `json:"total_active_power"`
	TotalReactivePower    float64   `json:"total_reactive_power"`
	TotalApparentPower    float64   `json:"total_apparent_power"`
	PowerFactor           float64   `json:"power_factor"`
	GridFrequency         float64   `json:"grid_frequency"`
	WorkState1            string    `json:"work_state_1"`
	WorkState1Code        int       `json:"work_state_1_code"`
	WorkState2            int       `json:"work_state_2"`
	InverterState1        int       `json:"inverter_state_1"`
	InverterState2        int       `json:"inverter_state_2"`
	InsulationResistance  int       `json:"insulation_resistance"`
	BusVoltage            float64   `json:"bus_voltage"`
	NegativeGroundVoltage float64   `json:"negative_ground_voltage"`
	PIDWorkState          int       `json:"pid_work_state"`
	PIDAlarmCode          int       `json:"pid_alarm_code"`
	CountryCode           int       `json:"country_code"`
	MeterTotalPower       float64   `json:"meter_total_power"`
	MeterPhaseAPower      float64   `json:"meter_phase_a_power"`
	MeterPhaseBPower      float64   `json:"meter_phase_b_power"`
	MeterPhaseCPower      float64   `json:"meter_phase_c_power"`
	LoadPower             float64   `json:"load_power"`
	DailyFeedEnergy       float64   `json:"daily_feed_energy"`
	TotalFeedEnergy       float64   `json:"total_feed_energy"`
	DailyGridImport       float64   `json:"daily_grid_import"`
	TotalGridImport       float64   `json:"total_grid_import"`
	StringCurrents        []float64 `json:"string_currents"`
	ActivePowerSetting    float64   `json:"active_power_setting"`
	ReactivePowerSetting  float64   `json:"reactive_power_setting"`
	PowerFactorSetting    float64   `json:"power_factor_setting"`
	ESP32Timestamp        int       `json:"esp32_timestamp"`
}

type Alarm struct {
	ID           int64      `json:"id"`
	DeviceSN     string     `json:"device_sn"`
	StationID    *int64     `json:"station_id"`
	UserID       int64      `json:"user_id"`
	AlarmLevel   int        `json:"alarm_level"`
	FaultCode    string     `json:"fault_code"`
	FaultMessage string     `json:"fault_message"`
	FaultDetail  string     `json:"fault_detail"`
	Status       int        `json:"status"`
	OccurredAt   time.Time  `json:"occurred_at"`
	RecoveredAt  *time.Time `json:"recovered_at"`
	HandledAt    *time.Time `json:"handled_at"`
	HandledBy    *int64     `json:"handled_by"`
	CreatedAt    time.Time  `json:"created_at"`
}

type WorkOrder struct {
	ID                 int64                   `json:"id"`
	CreatorID          int64                   `json:"creatorId"`
	CreatorName        string                  `json:"creatorName"`
	AssigneeID         *int64                  `json:"assigneeId"`
	AssigneeName       string                  `json:"assigneeName"`
	DeviceSN           string                  `json:"deviceSn"`
	StationID          *int64                  `json:"stationId,omitempty"`
	Title              string                  `json:"title"`
	Description        string                  `json:"description"`
	Priority           string                  `json:"priority"`
	Status             string                  `json:"status"`
	TemplateType       string                  `json:"templateType,omitempty"`
	TemplateTypeLegacy string                  `json:"template_type,omitempty"`
	Resolution         string                  `json:"resolution,omitempty"`
	SLADeadline        *time.Time              `json:"slaDeadline,omitempty"`
	SLADeadlineLegacy  *time.Time              `json:"sla_deadline,omitempty"`
	SLAOverdueCount    int                     `json:"slaOverdueCount"`
	SLAOverdueLegacy   int                     `json:"sla_overdue_count"`
	EscalationCount    int                     `json:"escalationCount"`
	LockVersion        int                     `json:"lockVersion"`
	CreatedAt          time.Time               `json:"createdAt"`
	UpdatedAt          time.Time               `json:"updatedAt"`
	Timeline           []WorkOrderTimelineItem `json:"timeline,omitempty"`
	Attachments        []WorkOrderAttachment   `json:"attachments,omitempty"`
}

func (w *WorkOrder) PopulateCompatibilityFields() {
	w.TemplateTypeLegacy = w.TemplateType
	w.SLADeadlineLegacy = w.SLADeadline
	w.SLAOverdueLegacy = w.SLAOverdueCount
}

type WorkOrderTimelineItem struct {
	ID         int64          `json:"id"`
	Action     string         `json:"action"`
	Status     string         `json:"status"`
	OperatorID int64          `json:"operatorId"`
	Operator   string         `json:"operator"`
	Timestamp  time.Time      `json:"timestamp"`
	Remark     string         `json:"remark,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

type WorkOrderAttachment struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	URL         string    `json:"url"`
	Type        string    `json:"type"`
	Size        int64     `json:"size"`
	SHA256      string    `json:"sha256,omitempty"`
	StoragePath string    `json:"-"`
	UploadedAt  time.Time `json:"uploadedAt"`
}

type WorkOrderTemplate struct {
	TemplateID     string   `json:"templateId"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	Priority       string   `json:"priority"`
	DefaultFields  []string `json:"defaultFields"`
	EstimatedHours int      `json:"estimatedHours"`
}

type DeviceShare struct {
	ID            int64     `json:"id"`
	DeviceSN      string    `json:"device_sn"`
	OwnerID       int64     `json:"owner_id"`
	ShareToUserID int64     `json:"share_to_user_id"`
	Permission    string    `json:"permission"`
	CreatedAt     time.Time `json:"created_at"`
}

type DeviceDayData struct {
	DeviceSN  string    `json:"device_sn"`
	DataDate  time.Time `json:"data_date"`
	Data      string    `json:"data"` // JSONB - 日聚合数据，字段通过 device_model_fields 表动态配置
	CreatedAt time.Time `json:"created_at"`
}

type StationDayData struct {
	StationID     int64     `json:"station_id"`
	DataDate      time.Time `json:"data_date"`
	EnergyProduce float64   `json:"energy_produce"`
	EnergyConsume float64   `json:"energy_consume"`
	EnergySell    float64   `json:"energy_sell"`
	EnergyBuy     float64   `json:"energy_buy"`
	MaxPower      float64   `json:"max_power"`
	DeviceCount   int       `json:"device_count"`
	OnlineCount   int       `json:"online_count"`
	FaultCount    int       `json:"fault_count"`
	Income        float64   `json:"income"`
}

type UserNotifySetting struct {
	ID              int64     `json:"id"`
	UserID          int64     `json:"user_id"`
	PushEnabled     bool      `json:"push_enabled"`
	AlarmPush       bool      `json:"alarm_push"`
	OfflinePush     bool      `json:"offline_push"`
	SystemPush      bool      `json:"system_push"`
	QuietHoursStart string    `json:"quiet_hours_start"`
	QuietHoursEnd   string    `json:"quiet_hours_end"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type Message struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	Type      string    `json:"type"`
	IsRead    bool      `json:"is_read"`
	ExtraData string    `json:"extra_data"`
	CreatedAt time.Time `json:"created_at"`
}

type VerificationCode struct {
	ID        int64     `json:"id"`
	Phone     string    `json:"phone"`
	Code      string    `json:"code"`
	Type      string    `json:"type"`
	ExpiresAt time.Time `json:"expires_at"`
	Used      bool      `json:"used"`
	CreatedAt time.Time `json:"created_at"`
}

type OperationLog struct {
	ID              int64     `json:"id"`
	UserID          int64     `json:"user_id"`
	DeviceSN        string    `json:"device_sn"`
	OperationType   string    `json:"operation_type"`
	OperationDetail string    `json:"operation_detail"`
	Result          string    `json:"result"`
	ErrorMessage    string    `json:"error_message"`
	IPAddress       string    `json:"ip_address"`
	CreatedAt       time.Time `json:"created_at"`
}

type DeviceModel struct {
	ID                  int64   `json:"id"`
	ModelCode           string  `json:"model_code"`
	ModelName           string  `json:"model_name"`
	Manufacturer        string  `json:"manufacturer"`
	Category            string  `json:"category"`
	RatedPowerKw        float64 `json:"rated_power_kw"`
	RatedPowerW         int     `json:"rated_power_w"`
	RatedVoltageV       float64 `json:"rated_voltage_v"`
	RatedFrequencyHz    float64 `json:"rated_frequency_hz"`
	BatteryVoltageV     float64 `json:"battery_voltage_v"`
	BatteryType         string  `json:"battery_type"`
	CellCount           int     `json:"cell_count"`
	MPPTCount           int     `json:"mppt_count"`
	SupportsParallel    bool    `json:"supports_parallel"`
	TempSensorCount     int     `json:"temp_sensor_count"`
	Description         string  `json:"description"`
	IsActive            bool    `json:"is_active"`
	LifecycleStatus     string  `json:"lifecycle_status"`
	HeartbeatProtocolID *int64  `json:"heartbeat_protocol_id"`
	LockVersion         int     `json:"lock_version"`
	DeviceCount         int     `json:"device_count"`
	CreatedAt           string  `json:"created_at"`
	UpdatedAt           string  `json:"updated_at"`
}

type DeviceModelField struct {
	ID            int64                  `json:"id"`
	ModelID       int32                  `json:"model_id"`
	FieldKey      string                 `json:"field_key"`
	FieldName     string                 `json:"field_name"`
	FieldType     string                 `json:"field_type"`
	Unit          string                 `json:"unit"`
	Sort          int                    `json:"sort"`
	IsShow        bool                   `json:"is_show"`
	IsControl     bool                   `json:"is_control"`
	ParseRule     *string                `json:"parse_rule"`
	GroupName     string                 `json:"group_name"`
	ControlParams map[string]interface{} `json:"control_params,omitempty"`
}

type DeviceModelProtocol struct {
	ID           int64                  `json:"id"`
	ModelID      int32                  `json:"model_id"`
	TopicPattern string                 `json:"topic_pattern"`
	ParseType    string                 `json:"parse_type"`
	ParseConfig  map[string]interface{} `json:"parse_config,omitempty"`
	IsActive     bool                   `json:"is_active"`
	CreatedAt    string                 `json:"created_at"`
}

type AuditLog struct {
	ID              int64     `json:"id"`
	UserID          int64     `json:"user_id"`
	DeviceSN        string    `json:"device_sn"`
	OperationType   string    `json:"operation_type"`
	OperationDetail string    `json:"operation_detail"`
	Result          string    `json:"result"`
	ErrorMessage    string    `json:"error_message"`
	IPAddress       string    `json:"ip_address"`
	CreatedAt       time.Time `json:"created_at"`
}

type RolePermission struct {
	ID        int64     `json:"id"`
	Role      int       `json:"role"`
	Resource  string    `json:"resource"`
	Action    string    `json:"action"`
	IsAllowed bool      `json:"is_allowed"`
	CreatedAt time.Time `json:"created_at"`
}

type Firmware struct {
	BoardCodes           []string   `json:"board_codes"`
	HardwareVersions     []string   `json:"hardware_versions"`
	ID                   int64      `json:"id"`
	Model                string     `json:"model"`
	Version              string     `json:"version"`
	FileURL              string     `json:"file_url"`
	FileSize             int64      `json:"file_size"`
	FileMD5              string     `json:"file_md5"`
	FileSHA256           string     `json:"file_sha256"`
	SecurityVersion      uint32     `json:"security_version"`
	ReleaseSignature     string     `json:"release_signature"`
	SignatureState       string     `json:"signature_state,omitempty"`
	Changelog            string     `json:"changelog"`
	IsForce              bool       `json:"is_force"`
	UploadedBy           int64      `json:"uploaded_by"`
	Status               int        `json:"status"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
	TargetChip           string     `json:"target_chip"`
	MainVersion          string     `json:"main_version"`
	ReleaseStatus        string     `json:"release_status"` // draft/published/disabled
	PublishedAt          *time.Time `json:"published_at,omitempty"`
	RolloutPercent       int        `json:"rollout_percent"`
	RolloutType          string     `json:"rollout_type"` // all | device
	RolloutTargets       string     `json:"rollout_targets"`
	RollbackToFirmwareID *int64     `json:"rollback_to_firmware_id,omitempty"`
	SupportedChannels    []string   `json:"supported_channels,omitempty"`
}

// FirmwareModuleOverview 设备单模块固件概览（用户侧）
type FirmwareModuleOverview struct {
	BoardCode           string     `json:"board_code"`
	BoardUID            string     `json:"board_uid"`
	ModuleRevision      int64      `json:"module_revision"`
	ProtectionLevel     string     `json:"protection_level"`
	CompatibilityReason string     `json:"compatibility_reason"`
	Target              string     `json:"target"`
	CurrentVersion      string     `json:"current_version"`
	LatestFirmwareID    int64      `json:"latest_firmware_id"`
	LatestVersion       string     `json:"latest_version"`
	VersionState        string     `json:"version_state"` // unreported/current/outdated
	UpdateAvailable     bool       `json:"update_available"`
	Supported           bool       `json:"supported"`
	Connected           bool       `json:"connected"`
	Eligible            bool       `json:"eligible"`
	SupportedChannels   []string   `json:"supported_channels"`
	Changelog           string     `json:"changelog"`
	PublishedAt         *time.Time `json:"published_at,omitempty"`
	RolloutPercent      int        `json:"rollout_percent"`
	RolloutType         string     `json:"rollout_type"`
}

// FirmwarePublishOptions 发布策略（范围/灰度/回退目标）
type FirmwarePublishOptions struct {
	RolloutPercent       int    `json:"rollout_percent"`
	RolloutType          string `json:"rollout_type"` // all | device
	RolloutTargets       string `json:"rollout_targets"`
	RollbackToFirmwareID *int64 `json:"rollback_to_firmware_id"`
}

// DeviceFirmwareOverview 设备固件总览
type DeviceFirmwareOverview struct {
	IdentityState    string                   `json:"identity_state"`
	IdentityRevision int64                    `json:"identity_revision"`
	ProtectionLevel  string                   `json:"protection_level"`
	HardwareVersion  string                   `json:"hardware_version"`
	HardwareState    string                   `json:"hardware_state"`
	DeviceSN         string                   `json:"device_sn"`
	DeviceModel      string                   `json:"device_model"`
	IsOnline         bool                     `json:"is_online"`
	Modules          []FirmwareModuleOverview `json:"modules"`
}

// TriggerFirmwareRequest 独立固件升级触发
type TriggerFirmwareRequest struct {
	DeviceSN       string  `json:"device_sn" binding:"required"`
	FirmwareIDs    []int64 `json:"firmware_ids" binding:"required,min=1"`
	IdempotencyKey string  `json:"idempotency_key" binding:"required"`
	ForceReason    string  `json:"force_reason,omitempty"`
}

// FirmwareTaskRef 升级任务引用
type FirmwareTaskRef struct {
	TaskID     int64  `json:"task_id"`
	FirmwareID int64  `json:"firmware_id"`
	TargetChip string `json:"target_chip"`
	Version    string `json:"version"`
	Status     string `json:"status"`
}

// UpgradeHistoryFilter 升级历史筛选
type UpgradeHistoryFilter struct {
	DeviceSN   string
	DeviceSNs  []string
	TargetChip string
	Status     string
	StartTime  *time.Time
	EndTime    *time.Time
	Page       int
	PageSize   int
}

// OTAIdempotencyRequest 幂等请求记录
type OTAIdempotencyRequest struct {
	ID             int64           `json:"id"`
	UserID         int64           `json:"user_id"`
	DeviceSN       string          `json:"device_sn"`
	IdempotencyKey string          `json:"idempotency_key"`
	Operation      string          `json:"operation"`
	PayloadHash    string          `json:"payload_hash"`
	TaskIDs        json.RawMessage `json:"task_ids"`
	CreatedAt      time.Time       `json:"created_at"`
}

type DeviceUpgrade struct {
	HardwareVersion    string     `json:"hardware_version"`
	ID                 int64      `json:"id"`
	DeviceSN           string     `json:"device_sn"`
	FirmwareID         int64      `json:"firmware_id"`
	RollbackFirmwareID int64      `json:"rollback_firmware_id"`
	FirmwareVersion    string     `json:"firmware_version"`
	TargetChip         string     `json:"target_chip"`
	OldVersion         string     `json:"old_version"`
	Status             string     `json:"status"` // pending/downloading/upgrading/success/failed/cancelled
	Stage              string     `json:"stage"`  // 设备上报的原始阶段(比 status 细, 供前端分阶段展示)
	Progress           int        `json:"progress"`
	StageProgress      *int       `json:"stage_progress,omitempty"`
	OverallProgress    *int       `json:"overall_progress,omitempty"`
	ErrorMessage       string     `json:"error_message"`
	RetryCount         int        `json:"retry_count"`
	PushedBy           *int64     `json:"pushed_by"`
	Source             string     `json:"source"` // admin/app/local
	StartedAt          *time.Time `json:"started_at"`
	CompletedAt        *time.Time `json:"completed_at"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	UpgradePackageID   *int64     `json:"upgrade_package_id,omitempty"`
	TaskID             *int64     `json:"task_id,omitempty"`

	// 聚合查询用, 非数据库字段
	DeviceModel  string `json:"device_model,omitempty"`
	TotalDevices int    `json:"total_devices,omitempty"`
	SuccessCount int    `json:"success_count,omitempty"`
	FailedCount  int    `json:"failed_count,omitempty"`
	PendingCount int    `json:"pending_count,omitempty"`

	// 设备当前芯片版本（详情查询用）
	CurrentArmVersion string `json:"current_arm_version,omitempty"`
	CurrentEspVersion string `json:"current_esp_version,omitempty"`
	CurrentDspVersion string `json:"current_dsp_version,omitempty"`
	CurrentBmsVersion string `json:"current_bms_version,omitempty"`

	// 升级包相关
	PackageMainVersion string `json:"package_main_version,omitempty"`
	Changelog          string `json:"changelog,omitempty"`
}

// UpgradeTask 升级任务 - 统一管理所有升级操作
type UpgradeTask struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	TaskType       string     `json:"task_type"` // 'single' | 'package'
	FirmwareID     *int64     `json:"firmware_id"`
	PackageID      *int64     `json:"package_id"`
	Model          string     `json:"model"`
	TargetVersion  string     `json:"target_version"`
	Status         string     `json:"status"`       // draft/pending/scheduled/running/completed/partial_success/failed/cancelled
	ExecuteMode    string     `json:"execute_mode"` // 'immediate' | 'scheduled' | 'manual'
	ScheduledAt    *time.Time `json:"scheduled_at"`
	RolloutPercent int        `json:"rollout_percent"`
	TotalDevices   int        `json:"total_devices"`
	SuccessCount   int        `json:"success_count"`
	FailedCount    int        `json:"failed_count"`
	CreatedBy      *int64     `json:"created_by"`
	Source         string     `json:"source"` // admin/app/local
	TriggeredBy    *int64     `json:"triggered_by"`
	Notes          string     `json:"notes"`
	CreatedAt      time.Time  `json:"created_at"`
	ExecutedAt     *time.Time `json:"executed_at"`
	CompletedAt    *time.Time `json:"completed_at"`
	UpdatedAt      time.Time  `json:"updated_at"`

	// 关联信息（非数据库字段，查询时填充）
	FirmwareVersion    string               `json:"firmware_version,omitempty"`
	FirmwareTargetChip string               `json:"firmware_target_chip,omitempty"`
	PackageMainVersion string               `json:"package_main_version,omitempty"`
	PackageItems       []UpgradePackageItem `json:"package_items,omitempty"`
}

// UpgradePackage 升级包 - 包含多个芯片固件的组合版本
type UpgradePackage struct {
	ID             int64                `json:"id"`
	Model          string               `json:"model"`
	MainVersion    string               `json:"main_version"`
	Changelog      string               `json:"changelog"`
	UserVersion    string               `json:"user_version"`    // 面向 App 用户的版本号
	UserChangelog  string               `json:"user_changelog"`  // 面向 App 用户的更新说明
	RolloutType    string               `json:"rollout_type"`    // all/model/user/device
	RolloutTargets string               `json:"rollout_targets"` // 逗号分隔的 model/user_id/sn
	IsPublished    bool                 `json:"is_published"`
	IsForce        bool                 `json:"is_force"`
	Status         int                  `json:"status"`
	CreatedBy      int64                `json:"created_by"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
	Items          []UpgradePackageItem `json:"items,omitempty"`
}

// UpgradePackageItem 升级包明细
type UpgradePackageItem struct {
	ID               int64    `json:"id"`
	PackageID        int64    `json:"package_id"`
	FirmwareID       int64    `json:"firmware_id"`
	TargetChip       string   `json:"target_chip"`
	FirmwareVersion  string   `json:"firmware_version"`
	FileURL          string   `json:"file_url,omitempty"`
	FileSize         int64    `json:"file_size,omitempty"`
	FileMD5          string   `json:"file_md5,omitempty"`
	FileSHA256       string   `json:"file_sha256,omitempty"`
	SecurityVersion  uint32   `json:"security_version,omitempty"`
	ReleaseSignature string   `json:"release_signature,omitempty"`
	HardwareVersions []string `json:"hardware_versions"`
}

type ParallelConfig struct {
	ID                          int64     `json:"id"`
	GroupName                   string    `json:"group_name"`
	PhaseConfig                 string    `json:"phase_config"`
	MasterSN                    string    `json:"master_sn"`
	SlaveSNs                    string    `json:"slave_sns"`
	CirculatingCurrentThreshold float64   `json:"circulating_current_threshold"`
	LoadBalanceDeviation        float64   `json:"load_balance_deviation"`
	CreatedBy                   int64     `json:"created_by"`
	Status                      int       `json:"status"`
	CreatedAt                   time.Time `json:"created_at"`
	UpdatedAt                   time.Time `json:"updated_at"`
}

type ParallelStatus struct {
	ID                 int64     `json:"id"`
	ParallelID         int64     `json:"parallel_id"`
	DeviceSN           string    `json:"device_sn"`
	Role               string    `json:"role"`
	SyncStatus         string    `json:"sync_status"`
	OutputPower        float64   `json:"output_power"`
	CirculatingCurrent float64   `json:"circulating_current"`
	DataTime           time.Time `json:"data_time"`
}

type SystemConfig struct {
	ID          int64     `json:"id"`
	ConfigKey   string    `json:"config_key"`
	ConfigValue string    `json:"config_value"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type AppVersion struct {
	ID                  int64      `json:"id"`
	Platform            string     `json:"platform"`
	VersionCode         int        `json:"version_code"`
	VersionName         string     `json:"version_name"`
	DownloadURL         string     `json:"download_url"`
	FileSize            int64      `json:"file_size"`
	FileMD5             string     `json:"file_md5"`
	FileSHA256          string     `json:"file_sha256"`
	PackageName         string     `json:"package_name"`
	FileName            string     `json:"file_name"`
	MinSDK              int        `json:"min_sdk"`
	TargetSDK           int        `json:"target_sdk"`
	Changelog           string     `json:"changelog"`
	IsForce             bool       `json:"is_force"`
	MinSupportedVersion int        `json:"min_supported_version"`
	RolloutPercentage   int        `json:"rollout_percentage"`
	IsRolledBack        bool       `json:"is_rolled_back"`
	RolledBackAt        *time.Time `json:"rolled_back_at"`
	Status              int        `json:"status"`
	CreatedBy           int64      `json:"created_by"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

// Invitation represents an invitation to join an organization with SHA-256 token security.
// Field names match the DB columns defined in migration 064.
type Invitation struct {
	ID               int64      `json:"id"`
	RootTenantID     int64      `json:"root_tenant_id"`
	OrganizationID   *int64     `json:"organization_id,omitempty"`
	InvitedBy        int64      `json:"invited_by"`
	Recipient        string     `json:"recipient"`
	TokenKeyID       string     `json:"-"`
	TokenDigest      []byte     `json:"-"`                // SHA-256 raw bytes (BYTEA), never expose
	RoleAssignments  string     `json:"role_assignments"` // JSONB array: [{"organization_id":3,"role_code":"agent"}] or legacy [{"role_id":3}]
	ExpiresAt        time.Time  `json:"expires_at"`
	AcceptedAt       *time.Time `json:"accepted_at,omitempty"`
	AcceptedByUserID *int64     `json:"accepted_by_user_id,omitempty"`
	Status           string     `json:"status"` // pending|accepted|rejected|expired|revoked
	Version          int64      `json:"version"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// RoleAssignmentItem represents a single org-role assignment inside the
// RoleAssignments JSONB array. Supports both the new multi-org format
// {"organization_id":N,"role_code":"agent"} and the legacy single-role
// format {"role_id":N}.
type RoleAssignmentItem struct {
	OrganizationID *int64 `json:"organization_id,omitempty"`
	RoleID         int    `json:"role_id,omitempty"` // legacy format only
	RoleCode       string `json:"role_code,omitempty"`
}

// ParseRoleAssignments parses the RoleAssignments JSONB array into items.
// Returns nil for empty or malformed payloads.
func (inv *Invitation) ParseRoleAssignments() []RoleAssignmentItem {
	if inv.RoleAssignments == "" || inv.RoleAssignments == "[]" {
		return nil
	}
	var arr []RoleAssignmentItem
	if err := json.Unmarshal([]byte(inv.RoleAssignments), &arr); err != nil {
		return nil
	}
	return arr
}

// FirstRoleID extracts the first role_id from the RoleAssignments JSONB array.
// Returns 0 if the array is empty or malformed. Legacy helper for old
// single-role invitations; prefer ParseRoleAssignments for new data.
func (inv *Invitation) FirstRoleID() int {
	items := inv.ParseRoleAssignments()
	if len(items) == 0 {
		return 0
	}
	if items[0].RoleID > 0 {
		return items[0].RoleID
	}
	if items[0].RoleCode != "" {
		if id, ok := roleCodeToID[items[0].RoleCode]; ok {
			return id
		}
	}
	return 0
}

// roleCodeToID maps role codes to their legacy numeric role IDs.
var roleCodeToID = map[string]int{
	"org_admin":   1,
	"agent":       2,
	"distributor": 3,
	"installer":   4,
	"customer":    5,
}
