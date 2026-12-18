package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"inv-api-server/internal/middleware"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/response"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

type EnergyScheduleHandler struct {
	scheduleService *service.EnergyScheduleService
	deviceService   *service.DeviceService
	advisor         *service.EnergyScheduleAdvisor
}

func NewEnergyScheduleHandler(schedules *service.EnergyScheduleService, devices *service.DeviceService, advisor *service.EnergyScheduleAdvisor) *EnergyScheduleHandler {
	return &EnergyScheduleHandler{scheduleService: schedules, deviceService: devices, advisor: advisor}
}

func (h *EnergyScheduleHandler) authorize(c *gin.Context, write bool) (bool, bool) {
	ctx, sn := c.Request.Context(), c.Param("sn")
	userID := middleware.GetUserID(c)
	admin := middleware.GetIsSystemAdmin(c)
	if userID <= 0 || (!admin && !h.deviceService.HasPermission(ctx, userID, sn)) {
		c.JSON(http.StatusForbidden, response.Response{Code: 403, Message: "permission denied"})
		return false, false
	}
	canEdit := admin || h.deviceService.HasControlPermission(ctx, userID, sn)
	if write && !canEdit {
		c.JSON(http.StatusForbidden, response.Response{Code: 403, Message: "permission denied"})
		return false, false
	}
	return canEdit, true
}

func (h *EnergyScheduleHandler) GetSchedule(c *gin.Context) {
	canEdit, allowed := h.authorize(c, false)
	if !allowed {
		return
	}
	schedule, err := h.scheduleService.GetSchedule(c.Request.Context(), c.Param("sn"))
	if err != nil {
		response.InternalError(c, "could not read energy schedule", err)
		return
	}
	h.scheduleReply(c, schedule, canEdit)
}

func (h *EnergyScheduleHandler) scheduleReply(c *gin.Context, schedule *repository.EnergySchedule, canEdit bool) {
	view, err := h.scheduleService.View(c.Request.Context(), c.Param("sn"), schedule, canEdit)
	if err != nil {
		response.HandleError(c, err)
		return
	}
	c.Header("ETag", strconv.FormatInt(view.Revision, 10))
	response.Success(c, view)
}

func (h *EnergyScheduleHandler) UpdateSchedule(c *gin.Context) {
	canEdit, allowed := h.authorize(c, true)
	if !allowed {
		return
	}
	revision, err := strconv.ParseInt(strings.Trim(c.GetHeader("If-Match"), "\""), 10, 64)
	if err != nil || revision < 0 {
		response.BadRequest(c, "valid If-Match revision is required")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64*1024)
	var req repository.UpsertScheduleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid energy schedule")
		return
	}
	if req.Periods == nil {
		response.BadRequest(c, "periods are required")
		return
	}
	req.UpdatedBy = middleware.GetUserID(c)
	schedule, err := h.scheduleService.UpdateSchedule(c.Request.Context(), c.Param("sn"), req, revision)
	if err != nil {
		response.HandleError(c, err)
		return
	}
	h.scheduleReply(c, schedule, canEdit)
}

func (h *EnergyScheduleHandler) GetAdvice(c *gin.Context) {
	if _, allowed := h.authorize(c, false); !allowed {
		return
	}
	ctx, sn := c.Request.Context(), c.Param("sn")
	schedule, err := h.scheduleService.GetSchedule(ctx, sn)
	if err != nil {
		response.InternalError(c, "could not read energy plan inputs", err)
		return
	}
	var settings *repository.EnergyScheduleSettings
	var zone string
	var periods []map[string]interface{}
	if schedule != nil {
		settings = schedule.Settings
		zone = schedule.Timezone
		periods = schedule.Periods
	}
	advice, err := h.advisor.GetDisplayAdvice(ctx, sn, zone, settings, periods)
	if err != nil {
		response.InternalError(c, "could not calculate energy advice", err)
		return
	}
	response.Success(c, advice)
}

func (h *EnergyScheduleHandler) GetRuns(c *gin.Context) {
	if _, allowed := h.authorize(c, false); !allowed {
		return
	}
	runs, err := h.scheduleService.Runs(c.Request.Context(), c.Param("sn"))
	if err != nil {
		response.InternalError(c, "could not read energy schedule history", err)
		return
	}
	response.Success(c, runs)
}

func (h *EnergyScheduleHandler) CreateOverride(c *gin.Context) {
	if _, allowed := h.authorize(c, true); !allowed {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var req repository.CreateOverrideReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid pause")
		return
	}
	paused, ok := req.Value["paused"].(bool)
	now := time.Now()
	if req.Domain != "schedule" || !ok || !paused || len(req.Value) != 1 || req.TaskID != nil ||
		!req.ExpiresAt.After(now) || req.ExpiresAt.After(now.Add(24*time.Hour)) {
		response.BadRequest(c, "schedule pause must expire within 24 hours")
		return
	}
	req.CreatedBy = middleware.GetUserID(c)
	override, err := h.scheduleService.CreateOverride(c.Request.Context(), c.Param("sn"), req)
	if err != nil {
		response.HandleError(c, err)
		return
	}
	response.Success(c, override)
}

func (h *EnergyScheduleHandler) ListOverrides(c *gin.Context) {
	if _, allowed := h.authorize(c, false); !allowed {
		return
	}
	overrides, err := h.scheduleService.ListActiveOverrides(c.Request.Context(), c.Param("sn"))
	if err != nil {
		response.HandleError(c, err)
		return
	}
	response.Success(c, overrides)
}

func (h *EnergyScheduleHandler) CancelOverride(c *gin.Context) {
	if _, allowed := h.authorize(c, true); !allowed {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "invalid pause id")
		return
	}
	err = h.scheduleService.CancelOverride(c.Request.Context(), c.Param("sn"), id)
	if errors.Is(err, pgx.ErrNoRows) {
		response.NotFound(c, "override not found")
		return
	}
	if err != nil {
		response.HandleError(c, err)
		return
	}
	response.Success(c, nil)
}
