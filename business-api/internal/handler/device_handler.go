package handler

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"inv-api-server/internal/middleware"
	"inv-api-server/internal/model"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/logger"
	"inv-api-server/pkg/response"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

var deviceSNRegex = regexp.MustCompile(`^[A-Z0-9-]{8,64}$`)

// logDeviceAudit 记录设备相关审计日志的辅助函数
func (h *DeviceHandler) logDeviceAudit(c *gin.Context, action, resourceID, detail string) {
	userID := middleware.GetUserID(c)
	phone := middleware.GetPhone(c)
	go func() {
		h.userService.LogAudit(c.Request.Context(), userID, phone, action, "device", resourceID, detail, c.ClientIP())
	}()
}

type DeviceHandler struct {
	deviceService  *service.DeviceService
	alarmService   *service.AlarmService
	stationService *service.StationService
	modelService   *service.ModelService
	otaService     *service.OTAService
	userService    *service.UserService
	db             *pgxpool.Pool
}

func NewDeviceHandler(deviceService *service.DeviceService, alarmService *service.AlarmService, stationService *service.StationService, modelService *service.ModelService, otaService *service.OTAService, userService *service.UserService, db *pgxpool.Pool) *DeviceHandler {
	return &DeviceHandler{
		deviceService:  deviceService,
		alarmService:   alarmService,
		stationService: stationService,
		modelService:   modelService,
		otaService:     otaService,
		userService:    userService,
		db:             db,
	}
}

// parseDeviceListParams 解析设备列表查询参数。
// model 为型号前缀过滤（devices.model 为 VARCHAR，前缀匹配即兼容精确匹配）；
// lastOnlineStart/lastOnlineEnd 为最后在线时间范围，支持 RFC3339 与
// 'YYYY-MM-DD HH:mm:ss'（前端发送 RFC3339 UTC）。参数缺省时行为不变；
// 时间格式非法时返回参数错误。
func parseDeviceListParams(c *gin.Context) (repository.DeviceListParams, error) {
	userID := middleware.GetUserID(c)
	isAdmin := middleware.GetIsSystemAdmin(c)

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}

	pageSize := getPageSize(c, 20)
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 200 {
		pageSize = 200
	}

	stationIDStr := c.Query("station_id")
	statusStr := c.Query("status")
	keyword := c.Query("keyword")
	modelStr := c.Query("model")

	var stationID int64
	if stationIDStr != "" {
		stationID, _ = strconv.ParseInt(stationIDStr, 10, 64)
	}

	var status int = -1
	if statusStr != "" {
		status, _ = strconv.Atoi(statusStr)
	}

	lastOnlineStart, err := parseListTimeParam(c, "lastOnlineStart")
	if err != nil {
		return repository.DeviceListParams{}, err
	}
	lastOnlineEnd, err := parseListTimeParam(c, "lastOnlineEnd")
	if err != nil {
		return repository.DeviceListParams{}, err
	}

	issue := c.Query("issue")
	if issue != "" && repository.DeviceIssueClause(issue) == "" {
		return repository.DeviceListParams{}, fmt.Errorf("invalid device issue")
	}
	return repository.DeviceListParams{
		Issue:           issue,
		UserID:          userID,
		StationID:       stationID,
		Status:          status,
		Keyword:         keyword,
		Model:           modelStr,
		LastOnlineStart: lastOnlineStart,
		LastOnlineEnd:   lastOnlineEnd,
		Page:            page,
		PageSize:        pageSize,
		IsSystemAdmin:   isAdmin,
	}, nil
}

func (h *DeviceHandler) List(c *gin.Context) {
	params, err := parseDeviceListParams(c)
	if err != nil {
		response.Error(c, 400, err.Error())
		return
	}
	plan, systemAdmin, allowed := overviewScope(c, h.db, "device")
	if !allowed {
		return
	}
	params.ScopePlan, params.IsSystemAdmin = &plan, systemAdmin

	devices, total, err := h.deviceService.List(c.Request.Context(), params)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}

	// Batch-fetch realtime data for all devices (eliminates N+1 Redis calls)
	sns := make([]string, len(devices))
	for i, d := range devices {
		sns[i] = d.SN
	}
	rtDataMap, _ := h.deviceService.BatchGetRealtimeData(c.Request.Context(), sns)

	for _, device := range devices {
		rtData := rtDataMap[device.SN]
		if rtData != nil {
			enrichDeviceWithRealtime(device, rtData)
		}
		device.Diagnostics = diagnose(rtData, device, time.Now())
	}

	response.Page(c, devices, total, params.Page, params.PageSize)
}

func (h *DeviceHandler) GetDetail(c *gin.Context) {
	sn := c.Param("sn")
	plan, systemAdmin, allowed := overviewScope(c, h.db, "device")
	if !allowed {
		return
	}

	device, err := h.deviceService.GetBySN(c.Request.Context(), sn)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}

	if device == nil {
		response.Error(c, 404, "device not found")
		return
	}

	allowed, err = h.deviceService.HasScopedAccess(c.Request.Context(), sn, plan, systemAdmin)
	if err != nil {
		response.InternalError(c, "authorization state unavailable")
		return
	}
	if !allowed {
		response.Error(c, 403, "permission denied")
		return
	}

	realtimeData, _ := h.deviceService.GetRealtimeData(c.Request.Context(), sn)

	// 判断在线状态：status=1(在线) 或 status=2(故障) 都表示设备在线
	// 优先使用实时接口汇总的心跳与设备状态
	online := device.Status == 1 || device.Status == 2
	if realtimeData != nil {
		if rtOnline, ok := realtimeData["online"].(bool); ok {
			online = rtOnline
		}

		// 从嵌套的 info 对象读取设备信息（支持 {"info": {...}} 和 {"info": {"data": {...}}} 两种格式）
		var info map[string]interface{}
		if v, ok := realtimeData["info"].(map[string]interface{}); ok {
			info = v
			if innerData, ok := v["data"].(map[string]interface{}); ok {
				info = innerData
			}
		}
		if info != nil {
			if v, ok := info["model"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.Model == "" {
					device.Model = s
				}
			}
			if v, ok := info["manufacturer"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.Manufacturer == "" {
					device.Manufacturer = s
				}
			}
			if v, ok := info["firmware_arm"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.FirmwareArm == "" {
					device.FirmwareArm = s
				}
			}
			if v, ok := info["firmware_esp"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.FirmwareEsp == "" {
					device.FirmwareEsp = s
				}
			}
			if v, ok := info["phase"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.Phase == "" {
					device.Phase = s
				}
			}
			if v, ok := info["inverter_module"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.InverterModule == "" {
					device.InverterModule = s
				}
			}
			if v, ok := info["hardware_version"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.HardwareVersion == "" {
					device.HardwareVersion = s
				}
			}
			if v, ok := info["bootloader_version"]; ok && v != nil {
				if s, ok := v.(string); ok && s != "" && device.BootloaderVersion == "" {
					device.BootloaderVersion = s
				}
			}
			if v, ok := info["rated_power"]; ok && v != nil {
				if f, ok := toFloat64(v); ok && f > 0 && device.RatedPower == 0 {
					device.RatedPower = f
				}
			}
			if v, ok := info["rated_power_w"]; ok && v != nil {
				if f, ok := toFloat64(v); ok && f > 0 && device.RatedPowerW == 0 {
					device.RatedPowerW = int(f)
				}
			}
		}
	}

	// V2.1 业务派生（见 V2.1 文档 7.2）：负载率 = 实时输出功率 ÷ 额定功率(协议 W)
	var loadPercent *float64
	if device.RatedPowerW > 0 {
		if outPower, ok := extractOutputPower(realtimeData); ok {
			lp := outPower / float64(device.RatedPowerW) * 100
			if lp > 100 {
				lp = 100
			}
			loadPercent = &lp
		}
	}

	// V2.1 业务派生：OTA 可用性（该型号存在已发布升级包，复用餐 ota_service）
	otaAvailable := false
	if h.otaService != nil {
		if packages, pkgErr := h.otaService.GetAvailablePackagesForDevice(c.Request.Context(), sn, 0); pkgErr == nil && len(packages) > 0 {
			otaAvailable = true
		}
	}

	diag := diagnose(realtimeData, device, time.Now())
	if c.Query("include_service") == "true" {
		h.addServiceHistory(c, sn, diag)
	}
	result := map[string]interface{}{
		"diagnostics":   diag,
		"device":        device,
		"realtime_data": realtimeData,
		"load_percent":  loadPercent,
		"ota_available": otaAvailable,
		"online_status": map[string]interface{}{
			"online": online,
		},
	}

	// 附加型号字段元数据（始终返回，保证 API 响应结构一致）
	modelFields, mfErr := h.deviceService.GetModelFieldsBySN(c.Request.Context(), sn)
	if mfErr != nil {
		logger.Warn("GetModelFieldsBySN failed",
			zap.String("sn", sn), zap.Error(mfErr))
	}
	if modelFields == nil {
		modelFields = []model.DeviceModelField{}
	}
	result["model_fields"] = modelFields

	response.Success(c, result)
}

type CreateDeviceRequest struct {
	SN              string   `json:"sn" binding:"required"`
	Model           string   `json:"model"`
	RatedPower      *float64 `json:"ratedPower"`
	FirmwareVersion string   `json:"firmwareVersion"`
	FirmwareESP     string   `json:"firmwareEsp"`
	HardwareVersion string   `json:"hardwareVersion"`
}

// Create creates a new device. Only admin and installer (role <= 4) can create devices.
func (h *DeviceHandler) Create(c *gin.Context) {
	isSystemAdmin := middleware.GetIsSystemAdmin(c)
	if !isSystemAdmin {
		response.Error(c, 403, "permission denied")
		return
	}

	var req CreateDeviceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request body")
		return
	}

	if !deviceSNRegex.MatchString(req.SN) {
		response.Error(c, 400, "invalid SN format")
		return
	}

	// Check if device already exists
	existing, err := h.deviceService.GetBySN(c.Request.Context(), req.SN)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}
	if existing != nil {
		response.Error(c, 400, "device already exists")
		return
	}

	// Legacy hardwareVersion is display input, never an ESP software version or a verification action.
	if err := h.deviceService.Create(c.Request.Context(), req.SN, req.Model, req.RatedPower, req.FirmwareVersion, req.FirmwareESP); err != nil {
		if strings.Contains(err.Error(), "already exists") {
			response.Error(c, 400, "device already exists")
			return
		}
		response.Error(c, 500, "failed to create device")
		return
	}

	// Fetch the created device to return in response
	device, err := h.deviceService.GetBySN(c.Request.Context(), req.SN)
	if err != nil || device == nil {
		response.SuccessWithMessage(c, "device created", nil)
		return
	}

	response.SuccessWithMessage(c, "device created", device)

	// 记录审计日志
	h.logDeviceAudit(c, "create", req.SN, fmt.Sprintf(`{"sn":"%s","model":"%s"}`, req.SN, req.Model))
}

type UpdateDeviceRequest struct {
	Model           string   `json:"model"`
	ModelID         *int64   `json:"model_id"`
	RatedPower      *float64 `json:"ratedPower"`
	FirmwareVersion string   `json:"firmwareVersion"`
	FirmwareESP     string   `json:"firmwareEsp"`
	HardwareVersion string   `json:"hardwareVersion"`
	Alias           *string  `json:"alias"`
	Remark          *string  `json:"remark"`
}

func (h *DeviceHandler) Update(c *gin.Context) {
	sn := c.Param("sn")
	userID := middleware.GetUserID(c)
	isAdmin := middleware.GetIsSystemAdmin(c)

	// Ownership check: non-admin users can only update their own devices
	device, err := h.deviceService.GetBySN(c.Request.Context(), sn)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}
	if device == nil {
		response.Error(c, 404, "device not found")
		return
	}
	if !isAdmin && device.UserID != userID {
		response.Error(c, 403, "permission denied")
		return
	}

	var req UpdateDeviceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request body")
		return
	}

	// 别名/备注：App 设备编辑页与后台编辑弹窗均可修改，与型号参数相互独立。
	// 必须排在型号分支之前：否则请求同时携带 model_id 时名称会被静默丢弃
	// （后台编辑弹窗提交的正是 alias + model_id 的组合）。
	if req.Alias != nil || req.Remark != nil {
		if err := h.deviceService.UpdateAliasRemark(c.Request.Context(), sn, req.Alias, req.Remark); err != nil {
			response.Error(c, 500, "failed to update device")
			return
		}
	}

	if req.ModelID != nil && *req.ModelID > 0 {
		// 选择型号（model_id）时：按型号同步更新设备全部关联参数
		m, err := h.modelService.GetModel(c.Request.Context(), *req.ModelID)
		if err != nil {
			response.Error(c, 404, "model not found")
			return
		}
		if err := h.deviceService.UpdateWithModel(c.Request.Context(), sn, m); err != nil {
			response.Error(c, 500, "failed to update device")
			return
		}
	} else if err := h.deviceService.Update(c.Request.Context(), sn, req.Model, req.RatedPower, req.FirmwareVersion, req.FirmwareESP); err != nil {
		response.Error(c, 500, "failed to update device")
		return
	}

	response.SuccessWithMessage(c, "device updated", nil)

	// 记录审计日志
	h.logDeviceAudit(c, "update", sn, fmt.Sprintf(`{"sn":"%s"}`, sn))
}

func (h *DeviceHandler) DeleteDevice(c *gin.Context) {
	sn := c.Param("sn")
	userID := middleware.GetUserID(c)
	isAdmin := middleware.GetIsSystemAdmin(c)

	device, err := h.deviceService.GetBySN(c.Request.Context(), sn)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}

	if device == nil {
		response.Error(c, 404, "device not found")
		return
	}

	if !isAdmin && device.UserID != userID {
		response.Error(c, 403, "permission denied")
		return
	}

	if err := h.deviceService.Delete(c.Request.Context(), sn); err != nil {
		response.Error(c, 500, "delete device failed")
		return
	}

	response.SuccessWithMessage(c, "device deleted", nil)

	// 记录审计日志
	h.logDeviceAudit(c, "delete", sn, fmt.Sprintf(`{"sn":"%s"}`, sn))
}

type AddDeviceRequest struct {
	SN             string `json:"sn" binding:"required"`
	StationID      int64  `json:"station_id"`
	OnlyUnassigned bool   `json:"only_unassigned"`
}

func (h *DeviceHandler) AddToStation(c *gin.Context) {
	var req AddDeviceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if req.StationID <= 0 {
		response.Error(c, 400, "invalid station")
		return
	}
	devicePlan, deviceAdmin, allowed := resourceScope(c, h.db, "devices:edit", "device")
	if !allowed {
		return
	}
	stationPlan, stationAdmin, allowed := resourceScope(c, h.db, "stations:edit", "station")
	if !allowed {
		return
	}

	device, err := h.deviceService.GetBySN(c.Request.Context(), req.SN)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}

	if device == nil {
		response.Error(c, 5001, "device not found")
		return
	}

	if err := h.deviceService.AssignToStationScoped(c.Request.Context(), req.SN, req.StationID, devicePlan, stationPlan, deviceAdmin && stationAdmin, req.OnlyUnassigned); err != nil {
		response.HandleError(c, err)
		return
	}

	response.SuccessWithMessage(c, "device added to station", nil)

	// 记录审计日志
	h.logDeviceAudit(c, "bind", req.SN, fmt.Sprintf(`{"sn":"%s","station_id":%d}`, req.SN, req.StationID))
}

func (h *DeviceHandler) RemoveFromStation(c *gin.Context) {
	userID := middleware.GetUserID(c)
	isAdmin := middleware.GetIsSystemAdmin(c)

	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "invalid sn")
		return
	}

	device, err := h.deviceService.GetBySN(c.Request.Context(), sn)
	if err != nil {
		response.Error(c, 500, "system error")
		return
	}
	if device == nil {
		response.Error(c, 5001, "device not found")
		return
	}

	if !isAdmin && device.UserID != userID {
		response.Error(c, 403, "permission denied")
		return
	}

	if err := h.deviceService.RemoveFromStation(c.Request.Context(), sn); err != nil {
		response.Error(c, 500, "remove from station failed")
		return
	}

	response.SuccessWithMessage(c, "device removed from station", nil)

	// 记录审计日志
	h.logDeviceAudit(c, "unbind", sn, fmt.Sprintf(`{"sn":"%s"}`, sn))
}

func (h *DeviceHandler) ScanLocal(c *gin.Context) {
	userID := middleware.GetUserID(c)

	devices, err := h.deviceService.ScanLocalNetwork(c.Request.Context(), userID)
	if err != nil {
		response.Error(c, 500, "scan failed")
		return
	}

	response.Success(c, devices)
}
