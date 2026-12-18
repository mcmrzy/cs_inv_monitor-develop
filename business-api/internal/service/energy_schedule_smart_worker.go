package service

import (
	"context"
	"time"

	"inv-api-server/internal/repository"
	"inv-api-server/pkg/logger"

	"go.uber.org/zap"
)

func (s *EnergyScheduleService) RunSmartChargeWorker(ctx context.Context, advisor *EnergyScheduleAdvisor) {
	go s.refreshSmartChargePlans(ctx, advisor)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			jobs, err := s.repo.DueSmartChargeJobs(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					logger.Warn("Could not read due smart charge plans", zap.Error(err))
				}
				continue
			}
			for _, job := range jobs {
				if err := s.runSmartChargeJob(ctx, job, time.Now()); err != nil && ctx.Err() == nil {
					logger.Warn("Could not run smart charge plan", zap.String("sn", job.DeviceSN), zap.Error(err))
				}
			}
		}
	}
}

func (s *EnergyScheduleService) refreshSmartChargePlans(ctx context.Context, advisor *EnergyScheduleAdvisor) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			plans, err := s.repo.ClaimSmartChargeScans(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					logger.Warn("Could not scan for smart charge plans", zap.Error(err))
				}
				continue
			}
			for _, plan := range plans {
				s.refreshSmartChargePlan(ctx, advisor, plan)
			}
		}
	}
}

func (s *EnergyScheduleService) refreshSmartChargePlan(ctx context.Context, advisor *EnergyScheduleAdvisor, plan repository.EnergySchedule) {
	if plan.Settings == nil || plan.Settings.SmartCharge == nil || !plan.Settings.SmartCharge.Automatic {
		return
	}
	query, cancel := context.WithTimeout(ctx, 12*time.Second)
	advice, err := advisor.GetAdvice(query, plan.DeviceSN, plan.Timezone, plan.Settings, plan.Periods)
	cancel()
	var job *repository.SmartChargeJob
	if err == nil && advice.Status == "ready" && advice.ReadyAt != nil && len(advice.Suggestions) == 1 {
		entry := advice.Suggestions[0]
		if entry.Action == energyCharge && entry.TargetSOCPct != nil && entry.StartAt.After(time.Now()) &&
			entry.EndAt.After(entry.StartAt) && !entry.EndAt.After(*advice.ReadyAt) {
			job = &repository.SmartChargeJob{
				StartsAt: entry.StartAt, ReadyAt: *advice.ReadyAt, EndsAt: entry.EndAt, GeneratedAt: advice.GeneratedAt,
				TargetSOC: int(*entry.TargetSOCPct), MaxChargeKW: plan.Settings.SmartCharge.MaxChargeKW,
			}
		}
	}
	if err := s.repo.SaveSmartChargeJob(ctx, plan, job); err != nil && ctx.Err() == nil {
		logger.Warn("Could not save smart charge plan", zap.String("sn", plan.DeviceSN), zap.Error(err))
	}
}

func (s *EnergyScheduleService) runSmartChargeJob(ctx context.Context, job repository.SmartChargeJob, now time.Time) error {
	plan, err := s.GetSchedule(ctx, job.DeviceSN)
	if err != nil {
		return err
	}
	zone := time.UTC
	if plan != nil {
		if loc, err := time.LoadLocation(plan.Timezone); err == nil {
			zone = loc
		}
	}
	run := repository.EnergyScheduleRun{
		DeviceSN: job.DeviceSN, BindingRevision: job.BindingRevision, ScheduleRevision: job.Revision,
		Action: energyCharge, PeriodID: "smart:" + job.ReadyAt.In(zone).Format(energyDate), ScheduledAt: job.StartsAt, Status: "pending",
	}
	switch {
	case plan == nil || plan.Revision != job.Revision || plan.Settings == nil || plan.Settings.SmartCharge == nil ||
		!plan.Settings.SmartCharge.Automatic:
		run.Status, run.Reason = "skipped", "plan_changed"
	case now.Sub(job.StartsAt) >= energyDispatchWindow || now.Sub(job.GeneratedAt) > 15*time.Minute:
		run.Status, run.Reason = "skipped", "expired"
	case job.TargetSOC < 1 || job.TargetSOC > 100 || job.MaxChargeKW <= 0 || !job.EndsAt.After(now):
		run.Status, run.Reason = "skipped", "precondition"
	}
	claimed, err := s.repo.ClaimSmartChargeJob(ctx, job, run)
	if err != nil || !claimed || run.Status != "pending" {
		return err
	}
	occurrence := energyOccurrence{
		rule: energyRule{Action: energyCharge, TargetSOC: &job.TargetSOC, MaxChargeKW: &job.MaxChargeKW}, at: job.StartsAt, end: job.EndsAt,
	}
	run.Status, run.Reason = s.executeEnergyRun(ctx, *plan, occurrence, &run)
	return s.repo.RecordEnergyRun(ctx, run)
}
