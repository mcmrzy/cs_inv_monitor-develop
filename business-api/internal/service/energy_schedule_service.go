package service

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"inv-api-server/internal/repository"
	"inv-api-server/pkg/apperr"
	"inv-api-server/pkg/logger"

	"go.uber.org/zap"
)

type EnergyScheduleService struct {
	repo    *repository.EnergyScheduleRepository
	devices *DeviceService
	users   *repository.UserRepository
}

func NewEnergyScheduleService(repo *repository.EnergyScheduleRepository, devices *DeviceService, users *repository.UserRepository) *EnergyScheduleService {
	return &EnergyScheduleService{repo: repo, devices: devices, users: users}
}

type EnergyActionCapability struct {
	Action    string `json:"action"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	command   string
}

// NextScheduledAction describes the persisted timer. Dispatch still checks
// binding, pauses, permissions and live device preconditions at execution.
type NextScheduledAction struct {
	Action string    `json:"action"`
	At     time.Time `json:"at"`
	Armed  bool      `json:"armed"`
}

func nextScheduledAction(s *repository.EnergySchedule, caps []EnergyActionCapability) *NextScheduledAction {
	if s == nil || !s.Enabled || s.NextDueAt == nil || s.BindingRevision == nil || s.Timezone == "" || s.Timezone == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return nil
	}
	rules, err := parseEnergyRules(s.Periods)
	if err != nil {
		return nil
	}
	candidate := nextEnergyOccurrence(rules, loc, s.NextDueAt.Add(-time.Nanosecond))
	if candidate == nil || !candidate.at.Equal(*s.NextDueAt) {
		return nil
	}
	action := candidate.rule.Action
	armed := slices.Contains(s.ArmedActions, action) && slices.ContainsFunc(caps, func(c EnergyActionCapability) bool { return c.Action == action && c.Available })
	return &NextScheduledAction{Action: action, At: candidate.at, Armed: armed}
}

type EnergyScheduleView struct {
	NextAction *NextScheduledAction `json:"next_action,omitempty"`
	*repository.EnergySchedule
	CanEdit      bool                     `json:"can_edit"`
	Capabilities []EnergyActionCapability `json:"capabilities"`
}

var energyActions = []string{energyACOn, energyACOff, energyCharge, energyDischarge}

func scheduledCommand(action string) string {
	switch action {
	case energyCharge:
		return "start_scheduled_grid_charge"
	case energyDischarge:
		return "start_scheduled_load_discharge"
	case energyACOff:
		return "scheduled_ac_off"
	default:
		return "scheduled_ac_on"
	}
}

func (s *EnergyScheduleService) ActionCapabilities(ctx context.Context, sn string) ([]EnergyActionCapability, error) {
	caps, err := s.devices.GetControlCapabilitiesBySN(ctx, sn)
	if err != nil {
		return nil, err
	}
	protocol, err := s.devices.controllerProtocol(ctx, sn)
	if err != nil {
		return nil, err
	}
	var timedProtocol energyProtocolReport
	if slices.ContainsFunc(caps, func(cap repository.CommandCapability) bool {
		return cap.IsEnabled && slices.ContainsFunc(energyActions, func(action string) bool {
			return scheduledCommand(action) == cap.CommandCode
		})
	}) {
		timedProtocol, err = s.devices.energyControllerProtocol(ctx, sn)
		if err != nil {
			return nil, err
		}
	}
	out := make([]EnergyActionCapability, 0, len(energyActions))
	for _, action := range energyActions {
		capability := EnergyActionCapability{Action: action, Reason: "unsupported"}
		for _, cap := range caps {
			if !cap.IsEnabled {
				continue
			}
			if cap.CommandCode == scheduledCommand(action) && energyProtocolMatches(cap, timedProtocol) {
				capability.command = cap.CommandCode
				break
			}
			// Existing Modbus controllers report output-voltage confirmation.
			if action == energyACOn && cap.CommandCode == energyACOn && supportsModbusPower(protocol) {
				capability.command = cap.CommandCode
			}
		}
		capability.Available = capability.command != ""
		if capability.Available {
			capability.Reason = ""
		}
		out = append(out, capability)
	}
	return out, nil
}

func (s *EnergyScheduleService) GetSchedule(ctx context.Context, sn string) (*repository.EnergySchedule, error) {
	return s.repo.GetEnergySchedule(ctx, sn)
}

func (s *EnergyScheduleService) View(ctx context.Context, sn string, schedule *repository.EnergySchedule, canEdit bool) (*EnergyScheduleView, error) {
	if schedule == nil {
		device, err := s.devices.GetBySN(ctx, sn)
		if err != nil {
			return nil, err
		}
		tz := "Asia/Shanghai"
		if device != nil && device.Timezone != "" {
			if _, err := time.LoadLocation(device.Timezone); err == nil {
				tz = device.Timezone
			}
		}
		schedule = &repository.EnergySchedule{DeviceSN: sn, Timezone: tz, Enabled: true, Periods: []map[string]interface{}{}}
	}
	capabilities, err := s.ActionCapabilities(ctx, sn)
	if err != nil {
		return nil, err
	}
	return &EnergyScheduleView{EnergySchedule: schedule, CanEdit: canEdit, Capabilities: capabilities, NextAction: nextScheduledAction(schedule, capabilities)}, nil
}

func (s *EnergyScheduleService) UpdateSchedule(ctx context.Context, sn string, req repository.UpsertScheduleReq, expectedRevision int64) (*repository.EnergySchedule, error) {
	loc, err := time.LoadLocation(req.Timezone)
	if err != nil || req.Timezone == "Local" || req.Timezone == "" {
		return nil, apperr.BadRequest("invalid schedule timezone")
	}
	rules, err := parseEnergyRules(req.Periods)
	if err != nil {
		return nil, apperr.BadRequest(err.Error())
	}
	if err := validateEnergySettings(req.Settings); err != nil {
		return nil, apperr.BadRequest(err.Error())
	}
	if req.Enabled {
		now := time.Now()
		if next := nextEnergyOccurrence(rules, loc, now); next != nil {
			req.NextDueAt = &next.at
		}
		caps, err := s.ActionCapabilities(ctx, sn)
		if err != nil {
			return nil, err
		}
		for _, cap := range caps {
			if cap.Available {
				req.ArmedActions = append(req.ArmedActions, cap.Action)
			}
		}
	}
	result, err := s.repo.UpsertEnergySchedule(ctx, sn, req, expectedRevision)
	if errors.Is(err, repository.ErrRevisionMismatch) {
		return nil, apperr.Conflict("能源计划版本冲突，请刷新后重试")
	}
	return result, err
}

func (s *EnergyScheduleService) CreateOverride(ctx context.Context, sn string, req repository.CreateOverrideReq) (*repository.ControlOverride, error) {
	return s.repo.CreateControlOverride(ctx, sn, req)
}

func (s *EnergyScheduleService) ListActiveOverrides(ctx context.Context, sn string) ([]repository.ControlOverride, error) {
	return s.repo.ListActiveOverrides(ctx, sn)
}

func (s *EnergyScheduleService) CancelOverride(ctx context.Context, sn string, id int64) error {
	return s.repo.CancelOverride(ctx, sn, id)
}

func (s *EnergyScheduleService) Runs(ctx context.Context, sn string) ([]repository.EnergyScheduleRun, error) {
	return s.repo.ListEnergyRuns(ctx, sn)
}

const energyDispatchWindow = 45 * time.Second

func (s *EnergyScheduleService) RunWorker(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.dispatchDue(ctx, time.Now()); err != nil && ctx.Err() == nil {
				logger.Warn("Energy schedule scan failed", zap.Error(err))
			}
		}
	}
}

func (s *EnergyScheduleService) dispatchDue(ctx context.Context, now time.Time) error {
	schedules, err := s.repo.DueSchedules(ctx, now)
	if err != nil {
		return err
	}
	for _, schedule := range schedules {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.dispatchSchedule(ctx, schedule, now); err != nil {
			logger.Warn("Energy schedule run failed", zap.String("sn", schedule.DeviceSN), zap.Error(err))
		}
	}
	return nil
}

func (s *EnergyScheduleService) dispatchSchedule(ctx context.Context, schedule repository.EnergySchedule, now time.Time) error {
	loc, zoneErr := time.LoadLocation(schedule.Timezone)
	rules, ruleErr := parseEnergyRules(schedule.Periods)
	if zoneErr != nil || ruleErr != nil || schedule.BindingRevision == nil {
		_, err := s.repo.ClaimEnergyRun(ctx, schedule, nil, nil)
		return err
	}
	due := *schedule.NextDueAt
	occurrence := nextEnergyOccurrence(rules, loc, due.Add(-time.Nanosecond))
	var nextAt *time.Time
	if next := nextEnergyOccurrence(rules, loc, now); next != nil {
		nextAt = &next.at
	}
	if occurrence == nil || !occurrence.at.Equal(due) {
		_, err := s.repo.ClaimEnergyRun(ctx, schedule, nextAt, nil)
		return err
	}
	run := repository.EnergyScheduleRun{
		DeviceSN: schedule.DeviceSN, BindingRevision: *schedule.BindingRevision, ScheduleRevision: schedule.Revision,
		PeriodID: occurrence.rule.ID, Action: occurrence.rule.Action, ScheduledAt: due, Status: "pending",
	}
	switch {
	case now.Sub(due) >= energyDispatchWindow:
		run.Status, run.Reason = "skipped", "missed"
	case !slices.Contains(schedule.ArmedActions, run.Action):
		run.Status, run.Reason = "skipped", "unsupported"
	}
	claimed, err := s.repo.ClaimEnergyRun(ctx, schedule, nextAt, &run)
	if err != nil || !claimed || run.Status != "pending" {
		return err
	}
	run.Status, run.Reason = s.executeEnergyRun(ctx, schedule, *occurrence, &run)
	return s.repo.RecordEnergyRun(ctx, run)
}

func (s *EnergyScheduleService) executeEnergyRun(ctx context.Context, schedule repository.EnergySchedule, occurrence energyOccurrence, run *repository.EnergyScheduleRun) (string, string) {
	deadline := occurrence.at.Add(energyDispatchWindow)
	if !occurrence.end.Equal(occurrence.at) && occurrence.end.Before(deadline) {
		deadline = occurrence.end
	}
	if !deadline.After(time.Now()) {
		return "skipped", "expired"
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	allowed, paused, parallel, err := s.repo.EnergyDispatchState(ctx, *run)
	switch {
	case err != nil:
		return "failed", "validation_failed"
	case !allowed || schedule.UpdatedBy == nil:
		return "skipped", "permission_changed"
	case paused:
		return "skipped", "paused"
	case parallel:
		return "skipped", "parallel"
	}
	actor, err := s.users.GetByID(ctx, *schedule.UpdatedBy)
	if err != nil || actor == nil || actor.Status != 1 ||
		(!actor.IsSystemAdmin && !s.devices.HasControlPermission(ctx, actor.ID, run.DeviceSN)) {
		return "skipped", "permission_changed"
	}
	caps, err := s.ActionCapabilities(ctx, run.DeviceSN)
	if err != nil {
		return "failed", "validation_failed"
	}
	capIndex := slices.IndexFunc(caps, func(cap EnergyActionCapability) bool { return cap.Action == run.Action && cap.Available })
	if capIndex < 0 {
		return "skipped", "unsupported"
	}
	if checker := s.devices.preconditionChecker; checker != nil {
		if err := checker.CheckDeviceOnline(ctx, run.DeviceSN); err != nil {
			return "skipped", "offline"
		}
	}
	var params map[string]interface{}
	switch run.Action {
	case energyCharge:
		params = map[string]interface{}{"ends_at": occurrence.end.Unix(), "target_soc_pct": *occurrence.rule.TargetSOC}
		if occurrence.rule.MaxChargeKW != nil {
			params["max_charge_kw"] = *occurrence.rule.MaxChargeKW
		}
	case energyDischarge:
		reserve := *occurrence.rule.ReserveSOC
		if schedule.Settings != nil && schedule.Settings.ReserveSOCPct != nil && float64(reserve) < *schedule.Settings.ReserveSOCPct {
			return "skipped", "conflicts_with_backup"
		}
		params = map[string]interface{}{"ends_at": occurrence.end.Unix(), "reserve_soc_pct": reserve}
	}
	prepared, err := s.devices.ValidateAndPrepareCommand(ctx, actor.ID, run.DeviceSN, caps[capIndex].command, params, actor.IsSystemAdmin)
	if err != nil {
		var commandErr *CommandError
		if errors.As(err, &commandErr) && commandErr.StatusCode == http.StatusForbidden {
			return "skipped", "permission_changed"
		}
		return "skipped", "precondition"
	}
	allowed, paused, parallel, err = s.repo.EnergyDispatchState(ctx, *run)
	switch {
	case err != nil:
		return "failed", "validation_failed"
	case !allowed:
		return "skipped", "plan_changed"
	case paused:
		return "skipped", "paused"
	case parallel:
		return "skipped", "parallel"
	}
	run.TaskID = &prepared.TaskID
	if err := s.repo.RecordEnergyRun(ctx, *run); err != nil {
		run.TaskID = nil
		return "failed", "audit_unavailable"
	}
	_, err = s.devices.sendPreparedCommand(ctx, run.DeviceSN, prepared, deadline)
	if err != nil {
		var commandErr *CommandError
		if errors.As(err, &commandErr) && commandErr.Code == ErrDeviceOffline {
			return "skipped", "offline"
		}
		return "unknown", "delivery_unconfirmed"
	}
	return "sent", ""
}
