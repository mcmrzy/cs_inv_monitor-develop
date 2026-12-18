package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
	"inv-api-server/pkg/timezone"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type OTARepository struct {
	db *pgxpool.Pool
}

func NewOTARepository(db *pgxpool.Pool) *OTARepository {
	return &OTARepository{db: db}
}

// firmwareSelectCols 固件基础列（含发布策略字段），alias 为空时用于裸表查询
func firmwareSelectCols(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	return p + `id, ` + p + `model, ` + p + `version, ` + p + `file_url, COALESCE(` + p + `file_size,0),
		COALESCE(` + p + `file_md5,''), COALESCE(` + p + `file_sha256,''), COALESCE(` + p + `security_version,0),
		COALESCE(` + p + `release_signature,''), COALESCE(` + p + `changelog,''), ` + p + `is_force,
		COALESCE(` + p + `uploaded_by,0), ` + p + `status, ` + p + `created_at,
		COALESCE(` + p + `updated_at, ` + p + `created_at), COALESCE(` + p + `target_chip,''),
		COALESCE(` + p + `main_version,''), ` + p + `release_status, ` + p + `published_at,
		COALESCE(` + p + `rollout_percent,100), COALESCE(` + p + `rollout_type,'all'),
		COALESCE(` + p + `rollout_targets,''), ` + p + `rollback_to_firmware_id,
		ARRAY(SELECT h.hardware_version FROM firmware_hardware_versions h WHERE h.firmware_id=` + p + `id ORDER BY h.hardware_version),
 ARRAY(SELECT b.board_code FROM firmware_board_types b WHERE b.firmware_id=` + p + `id ORDER BY b.board_code)`
}

func scanFirmware(row pgx.Row, f *model.Firmware) error {
	return row.Scan(&f.ID, &f.Model, &f.Version, &f.FileURL, &f.FileSize,
		&f.FileMD5, &f.FileSHA256, &f.SecurityVersion, &f.ReleaseSignature, &f.Changelog,
		&f.IsForce, &f.UploadedBy, &f.Status, &f.CreatedAt, &f.UpdatedAt, &f.TargetChip,
		&f.MainVersion, &f.ReleaseStatus, &f.PublishedAt, &f.RolloutPercent, &f.RolloutType,
		&f.RolloutTargets, &f.RollbackToFirmwareID, &f.HardwareVersions, &f.BoardCodes)
}

func (r *OTARepository) CreateFirmware(ctx context.Context, f *model.Firmware) error {
	if _, ok := otaTargetVersionColumn(f.TargetChip); !ok {
		return &OTAEligibilityError{"firmware_incompatible"}
	}
	if len(f.HardwareVersions) > 0 {
		if _, err := model.NormalizeHardwareVersions(f.HardwareVersions); err != nil {
			return err
		}
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// 上传默认 draft，不生成 main_version；需显式 publish 后用户侧才可见
	err = tx.QueryRow(ctx, `
		INSERT INTO firmware_versions (model, target_chip, version, file_url, file_size, file_md5, file_sha256, security_version, release_signature, changelog, is_force, uploaded_by, status, release_status, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,0,'draft',NOW())
		RETURNING id, created_at, release_status
	`, f.Model, f.TargetChip, f.Version, f.FileURL, f.FileSize, f.FileMD5, f.FileSHA256, f.SecurityVersion, f.ReleaseSignature, f.Changelog, f.IsForce, f.UploadedBy).
		Scan(&f.ID, &f.CreatedAt, &f.ReleaseStatus)
	if err != nil {
		return err
	}
	if len(f.HardwareVersions) > 0 {
		if err = writeFirmwareHardware(ctx, tx, f, f.HardwareVersions); err != nil {
			return err
		}
	}
	if err = writeFirmwareBoards(ctx, tx, f); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PublishFirmware 将固件置为 published，并写入发布策略（范围/灰度/回退目标）。
// 已 published 时幂等不刷新 published_at；从 draft/disabled 重新发布时刷新 published_at=NOW()。
func (r *OTARepository) PublishFirmware(ctx context.Context, id int64, actorID int64, opts model.FirmwarePublishOptions) error {
	return r.PublishWithSigner(ctx, id, actorID, opts, nil)
}

func (r *OTARepository) PublishWithSigner(ctx context.Context, id int64, actorID int64, opts model.FirmwarePublishOptions, sign PanelSigner) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked model.Firmware
	if err = validateFirmwareRollbackTx(ctx, tx, id, opts.RollbackToFirmwareID, &locked); err != nil {
		return err
	}
	if opts.RolloutPercent < 0 || opts.RolloutPercent > 100 {
		return errors.New("invalid firmware rollout percentage")
	}
	if opts.RolloutType != "device" {
		opts.RolloutType = "all"
		opts.RolloutTargets = ""
	}
	if err = preparePanelRelease(ctx, tx, locked, sign); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE firmware_versions
		SET release_status = 'published',
		    status = 1,
		    rollout_percent = $2,
		    rollout_type = $3,
		    rollout_targets = $4,
		    rollback_to_firmware_id = $5,
		    published_at = CASE
		        WHEN release_status = 'published' AND published_at IS NOT NULL THEN published_at
		        ELSE NOW()
		    END,
		    updated_at = NOW()
		WHERE id = $1
	`, id, opts.RolloutPercent, opts.RolloutType, opts.RolloutTargets, opts.RollbackToFirmwareID)
	_ = actorID
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateFirmwareRollout 发布后调整灰度比例/范围（不刷新 published_at）
func (r *OTARepository) UpdateFirmwareRollout(ctx context.Context, id int64, opts model.FirmwarePublishOptions) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked model.Firmware
	if err = validateFirmwareRollbackTx(ctx, tx, id, opts.RollbackToFirmwareID, &locked); err != nil {
		return err
	}
	if opts.RolloutPercent < 0 || opts.RolloutPercent > 100 {
		return errors.New("invalid firmware rollout percentage")
	}
	if opts.RolloutPercent > 0 && !validPanelRelease(&locked) {
		return errors.New("面板固件缺少有效签名，请停用后重新发布")
	}
	if opts.RolloutType != "device" {
		opts.RolloutType = "all"
		opts.RolloutTargets = ""
	}
	_, err = tx.Exec(ctx, `
		UPDATE firmware_versions
		SET rollout_percent = $2,
		    rollout_type = $3,
		    rollout_targets = $4,
		    rollback_to_firmware_id = $5,
		    updated_at = NOW()
		WHERE id = $1 AND release_status = 'published'
	`, id, opts.RolloutPercent, opts.RolloutType, opts.RolloutTargets, opts.RollbackToFirmwareID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// firmwareEligibleForDevice 判断设备是否在固件发布范围内（scope + 确定性灰度）
func firmwareEligibleForDevice(f *model.Firmware, sn string) bool {
	if f == nil || sn == "" || f.RolloutPercent < 1 || f.RolloutPercent > 100 {
		return false
	}
	if f.RolloutType == "device" {
		targets := strings.Split(f.RolloutTargets, ",")
		matched := false
		for _, t := range targets {
			if strings.TrimSpace(t) == sn {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return isDeviceInRolloutHash(sn, f.ID, f.RolloutPercent)
}

// isDeviceInRolloutHash 与 service 层保持一致的确定性灰度哈希（基于 SN + entityID）
func isDeviceInRolloutHash(deviceSN string, entityID int64, percent int) bool {
	if percent >= 100 {
		return true
	}
	if percent <= 0 {
		return false
	}
	var snHash int64
	for _, c := range deviceSN {
		snHash = snHash*31 + int64(c)
	}
	hash := (snHash + entityID) % 100
	if hash < 0 {
		hash = -hash
	}
	return hash < int64(percent)
}

// DisableFirmware 将固件置为 disabled（保留历史，用户侧不可见）
func (r *OTARepository) DisableFirmware(ctx context.Context, id int64, actorID int64) error {
	_, err := r.db.Exec(ctx, `
		UPDATE firmware_versions
		SET release_status = 'disabled',
		    status = 0,
		    updated_at = NOW()
		WHERE id = $1
	`, id)
	_ = actorID
	return err
}

// Only pass internal SQL aliases and expressions here, never request values.
// The per-device verdict rechecks the profile, signature and rollout after selection.
func firmwareModelSQL(alias, device string) string {
	return "(" + alias + ".model=" + device + " OR (" + alias + ".model='" + otarelease.UnifiedScope +
		"' AND " + alias + ".target_chip='esp' AND " + device + " IN ('" + strings.Join(otarelease.PanelModels(), "','") + "')))"
}

// ListPublishedFirmwareForDevice 返回设备型号下、指定芯片（可选）且在发布范围内的已发布固件
func (r *OTARepository) ListPublishedFirmwareForDevice(ctx context.Context, sn, target string) ([]model.Firmware, error) {
	rows, err := r.db.Query(ctx, `SELECT `+firmwareSelectCols("f")+` FROM firmware_versions f
 JOIN devices d ON `+firmwareModelSQL("f", "d.model")+` AND d.deleted_at IS NULL
 WHERE d.sn=$1 AND f.release_status='published' AND f.status=1 AND ($2='' OR f.target_chip=$2)
 ORDER BY f.published_at DESC NULLS LAST,f.id DESC`, sn, target)
	if err != nil {
		return nil, err
	}
	var candidates []model.Firmware
	for rows.Next() {
		var f model.Firmware
		if err = scanFirmware(rows, &f); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, f)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := []model.Firmware{}
	for _, f := range candidates {
		metadata, checkErr := validateFirmwareForDevice(ctx, r.db, sn, &f, false)
		if checkErr == nil {
			// Existing App and panel catalogs require the actual device model.
			f.Model = metadata.Model
			out = append(out, f)
		} else {
			var e *OTAEligibilityError
			if !errors.As(checkErr, &e) && !errors.Is(checkErr, ErrFirmwareNotPublished) && !errors.Is(checkErr, ErrFirmwareOutsideRollout) {
				return nil, checkErr
			}
		}
	}
	return out, nil
}

func (r *OTARepository) ListFirmware(ctx context.Context, modelFilter string) ([]model.Firmware, error) {
	// 管理端列表返回全部发布生命周期状态（draft/published/disabled）
	query := `
		SELECT ` + firmwareSelectCols("") + `
		FROM firmware_versions f WHERE TRUE
	`
	args := []interface{}{}
	if modelFilter != "" {
		query += " AND " + firmwareModelSQL("f", "$1")
		args = append(args, modelFilter)
	}
	query += " ORDER BY created_at DESC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.Firmware, 0)
	for rows.Next() {
		var f model.Firmware
		if err := scanFirmware(rows, &f); err != nil {
			continue
		}
		result = append(result, f)
	}
	return result, nil
}

func (r *OTARepository) GetFirmware(ctx context.Context, id int64) (*model.Firmware, error) {
	var f model.Firmware
	err := scanFirmware(r.db.QueryRow(ctx, `
		SELECT `+firmwareSelectCols("")+`
		FROM firmware_versions WHERE id = $1
	`, id), &f)
	return &f, err
}

func (r *OTARepository) DeleteFirmware(ctx context.Context, id int64) error {
	_, err := r.db.Exec(ctx, "UPDATE firmware_versions SET status = 0 WHERE id = $1", id)
	return err
}

// UpsertDeviceUpgrade creates a fresh attempt; migration 118 preserves history.
func (r *OTARepository) UpsertDeviceUpgrade(ctx context.Context, du *model.DeviceUpgrade) error {
	return r.db.QueryRow(ctx, `
		INSERT INTO device_upgrades (device_sn, firmware_id, firmware_version, target_chip,
		    old_version, status, progress, error_message, retry_count, pushed_by, upgrade_package_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NOW(), NOW())
		RETURNING id, created_at, updated_at
	`, du.DeviceSN, du.FirmwareID, du.FirmwareVersion, du.TargetChip,
		du.OldVersion, du.Status, du.Progress, du.ErrorMessage, du.RetryCount, du.PushedBy, du.UpgradePackageID).
		Scan(&du.ID, &du.CreatedAt, &du.UpdatedAt)
}

// GetPendingUpgradeForDevice 获取设备待执行的升级（管理员推送后，设备CheckUpdate用）
func (r *OTARepository) GetPendingUpgradeForDevice(ctx context.Context, sn string) (*model.DeviceUpgrade, *model.Firmware, error) {
	var du model.DeviceUpgrade
	var fw model.Firmware
	err := r.db.QueryRow(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at, du.task_id,
		       f.id, f.model, f.version, f.file_url, COALESCE(f.file_size,0), COALESCE(f.file_md5,''),
		       COALESCE(f.file_sha256,''), COALESCE(f.security_version,0), COALESCE(f.release_signature,''), COALESCE(f.changelog,''), f.is_force, COALESCE(f.target_chip,''), COALESCE(f.main_version,'')
		FROM device_upgrades du
		JOIN firmware_versions f ON du.firmware_id = f.id
		LEFT JOIN upgrade_tasks task ON task.id = du.task_id
		WHERE du.device_sn = $1 AND `+pendingDeliveryCondition+`
		ORDER BY du.created_at ASC, du.id ASC
		LIMIT 1
	`, sn).Scan(
		&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
		&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
		&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt, &du.TaskID,
		&fw.ID, &fw.Model, &fw.Version, &fw.FileURL, &fw.FileSize, &fw.FileMD5,
		&fw.FileSHA256, &fw.SecurityVersion, &fw.ReleaseSignature, &fw.Changelog, &fw.IsForce, &fw.TargetChip, &fw.MainVersion,
	)
	if err != nil {
		return nil, nil, err
	}
	return &du, &fw, nil
}

// GetActiveUpgradeBySN 获取设备当前活跃的升级记录（pending 或 upgrading 状态）
func (r *OTARepository) GetActiveUpgradeBySN(ctx context.Context, deviceSN string) (*model.DeviceUpgrade, error) {
	var du model.DeviceUpgrade
	err := r.db.QueryRow(ctx, `
		SELECT id, device_sn, firmware_id, firmware_version, target_chip, old_version,
		       status, COALESCE(stage,''), stage_progress, overall_progress, progress, COALESCE(error_message,''), retry_count
		FROM device_upgrades
		WHERE device_sn = $1 AND status IN ('pending', 'upgrading')
		ORDER BY updated_at DESC LIMIT 1
	`, deviceSN).Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion,
		&du.TargetChip, &du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage, &du.RetryCount)
	if err != nil {
		return nil, err
	}
	return &du, nil
}

// UpdateUpgradeStatusByID 按升级记录ID更新状态
func (r *OTARepository) UpdateUpgradeStatusByID(ctx context.Context, upgradeID int64, status string, progress int, errMsg string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE device_upgrades SET
			status = $2::varchar,
			progress = $3,
			error_message = CASE WHEN $2::varchar = 'failed' THEN $4 ELSE error_message END,
			completed_at = CASE WHEN $2::varchar IN ('success', 'failed') THEN NOW() ELSE completed_at END,
			updated_at = NOW()
		WHERE id = $1
	`, upgradeID, status, progress, errMsg)
	return err
}

// UpdateUpgradeStatus 更新升级状态（设备上报进度用）
func (r *OTARepository) UpdateUpgradeStatus(ctx context.Context, deviceSN string, status string, progress int, errMsg string) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE device_upgrades SET
			status = $2::varchar,
			progress = $3,
			error_message = CASE WHEN $2::varchar = 'failed' THEN $4 ELSE error_message END,
			started_at = CASE WHEN started_at IS NULL AND $2::varchar IN ('downloading','upgrading') THEN NOW() ELSE started_at END,
			completed_at = CASE WHEN $2::varchar IN ('success', 'failed') THEN NOW() ELSE completed_at END,
			updated_at = NOW()
		WHERE device_sn = $1 AND status NOT IN ('success', 'failed', 'cancelled')
	`, deviceSN, status, progress, errMsg)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ReconcileUpgradeStatusByID updates the exact upgrade row selected by version
// reconciliation and returns its parent task ID. Device-info reconciliation
// must not use the device-wide updater because another task may have become the
// latest row while the device was rebooting.
func (r *OTARepository) ReconcileUpgradeStatusByID(ctx context.Context, id int64, status string, progress int, errMsg string) (int64, error) {
	var taskID int64
	err := r.db.QueryRow(ctx, `
		UPDATE device_upgrades SET
			status = $2::varchar,
			progress = $3,
			stage = CASE WHEN $2::varchar = 'success' THEN 'succeeded' ELSE stage END,
			stage_progress = CASE WHEN $2::varchar = 'success' AND stage_progress IS NOT NULL THEN 100 ELSE stage_progress END,
			overall_progress = CASE WHEN $2::varchar = 'success' AND overall_progress IS NOT NULL THEN 100 ELSE overall_progress END,
			error_message = $4,
			completed_at = CASE WHEN $2::varchar IN ('success','failed') THEN NOW() ELSE completed_at END,
			updated_at = NOW()
		WHERE id = $1 AND status = 'upgrading'
		RETURNING COALESCE(task_id, 0)
	`, id, status, progress, errMsg).Scan(&taskID)
	return taskID, err
}

// ListUpgradesByFirmware 按固件分组聚合查询（管理后台Dashboard）
func (r *OTARepository) ListUpgradesByFirmware(ctx context.Context, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	var total int
	r.db.QueryRow(ctx, `SELECT COUNT(DISTINCT firmware_id) FROM device_upgrades`).Scan(&total)

	rows, err := r.db.Query(ctx, `
		SELECT 
		    du.firmware_id,
		    du.firmware_version,
		    COALESCE(f.model,'') AS device_model,
		    COALESCE(f.target_chip,'') AS target_chip,
		    COUNT(*) AS total_devices,
		    COUNT(*) FILTER (WHERE du.status = 'success') AS success_count,
		    COUNT(*) FILTER (WHERE du.status = 'failed') AS failed_count,
		    COUNT(*) FILTER (WHERE du.status IN ('pending','downloading','upgrading')) AS pending_count,
		    MAX(du.updated_at) AS last_updated
		FROM device_upgrades du
		JOIN firmware_versions f ON du.firmware_id = f.id
		GROUP BY du.firmware_id, du.firmware_version, f.model, f.target_chip
		ORDER BY MAX(du.updated_at) DESC
		LIMIT $1 OFFSET $2
	`, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var lastUpdated time.Time
		if err := rows.Scan(&du.FirmwareID, &du.FirmwareVersion, &du.DeviceModel, &du.TargetChip,
			&du.TotalDevices, &du.SuccessCount, &du.FailedCount, &du.PendingCount, &lastUpdated); err != nil {
			continue
		}
		result = append(result, du)
	}
	return result, total, nil
}

// ListUpgradesByFirmwareID 获取指定固件的所有设备升级详情（含设备当前芯片版本）
func (r *OTARepository) ListUpgradesByFirmwareID(ctx context.Context, firmwareID int64) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(dev.firmware_arm,'') AS current_arm_version,
		       COALESCE(dev.firmware_esp,'') AS current_esp_version,
		       COALESCE(dev.firmware_dsp,'') AS current_dsp_version,
		       COALESCE(dev.firmware_bms,'') AS current_bms_version
		FROM device_upgrades du
		LEFT JOIN devices dev ON du.device_sn = dev.sn
		WHERE du.firmware_id = $1
		ORDER BY du.updated_at DESC
	`, firmwareID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&du.CurrentArmVersion, &du.CurrentEspVersion, &du.CurrentDspVersion, &du.CurrentBmsVersion); err != nil {
			continue
		}
		result = append(result, du)
	}
	return result, nil
}

// DeleteUpgradesByFirmwareID 删除指定固件的所有设备升级记录
func (r *OTARepository) DeleteUpgradesByFirmwareID(ctx context.Context, firmwareID int64) error {
	_, err := r.db.Exec(ctx, "DELETE FROM device_upgrades WHERE firmware_id = $1", firmwareID)
	return err
}

// GetDeviceUpgradeHistory 获取指定设备的升级历史（分页）
func (r *OTARepository) GetDeviceUpgradeHistory(ctx context.Context, deviceSN string, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	var total int
	r.db.QueryRow(ctx, "SELECT COUNT(*) FROM device_upgrades WHERE device_sn = $1", deviceSN).Scan(&total)

	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at,
		       du.created_at, du.updated_at, COALESCE(f.changelog,'')
		FROM device_upgrades du
		LEFT JOIN firmware_versions f ON f.id = du.firmware_id
		WHERE du.device_sn = $1
		ORDER BY du.updated_at DESC
		LIMIT $2 OFFSET $3
	`, deviceSN, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt,
			&du.UpdatedAt, &du.Changelog); err != nil {
			continue
		}
		result = append(result, du)
	}
	return result, total, nil
}

// GetAllUpgradeHistory 全设备升级历史（分页）
// sns 为 nil 时不过滤设备（系统管理员查全部）；非 nil 但为空时直接返回空列表，不拼空 ANY。
// SELECT 字段与 GetDeviceUpgradeHistory 一致，并补充 source 与 upgrade_package_id（App 依赖）。
func (r *OTARepository) GetAllUpgradeHistory(ctx context.Context, sns []string, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	if sns != nil && len(sns) == 0 {
		return []model.DeviceUpgrade{}, 0, nil
	}

	countQuery := "SELECT COUNT(*) FROM device_upgrades"
	query := `
		SELECT id, device_sn, firmware_id, firmware_version, COALESCE(target_chip,''),
		       COALESCE(old_version,''), status, COALESCE(stage,''), stage_progress, overall_progress, COALESCE(progress,0), COALESCE(error_message,''),
		       COALESCE(retry_count,0), pushed_by, started_at, completed_at, created_at, updated_at,
		       COALESCE(source,''), upgrade_package_id, COALESCE(task_id, 0)
		FROM device_upgrades
	`
	args := []interface{}{}
	if sns != nil {
		countQuery += " WHERE device_sn = ANY($1)"
		query += " WHERE device_sn = ANY($1)"
		args = append(args, sns)
	}

	var total int
	r.db.QueryRow(ctx, countQuery, args...).Scan(&total)

	query += fmt.Sprintf(" ORDER BY updated_at DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, pageSize, (page-1)*pageSize)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID *int64
		var taskID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&du.Source, &pkgID, &taskID); err != nil {
			continue
		}
		du.UpgradePackageID = pkgID
		if taskID > 0 {
			du.TaskID = &taskID
		}
		result = append(result, du)
	}
	return result, total, nil
}

// RetryFailedUpgrades 重试失败的升级（批量重置为pending）
func (r *OTARepository) RetryFailedUpgrades(ctx context.Context, firmwareID int64, deviceSNs []string) error {
	if err := r.validateRetryCandidates(ctx, firmwareID, deviceSNs, 0); err != nil {
		return err
	}
	_, err := r.db.Exec(ctx, `
		UPDATE device_upgrades SET
		    status = 'pending',
		    progress = 0,
		    stage = '', stage_progress = NULL, overall_progress = NULL,
		    error_message = '',
		    retry_count = retry_count + 1,
		    started_at = NULL,
		    completed_at = NULL,
		    last_dispatched_at = NULL,
		    updated_at = NOW()
		WHERE firmware_id = $1 AND device_sn = ANY($2) AND status = 'failed'
	`, firmwareID, deviceSNs)
	return err
}

// CancelUpgrade 取消待执行的升级
func (r *OTARepository) CancelUpgrade(ctx context.Context, deviceSN string, firmwareID int64) error {
	_, err := r.db.Exec(ctx, `
		UPDATE device_upgrades SET status = 'cancelled', completed_at = NOW(), updated_at = NOW()
		WHERE device_sn = $1 AND firmware_id = $2 AND status = 'pending'
	`, deviceSN, firmwareID)
	return err
}

// GetDeviceUpgrade 获取指定设备+固件的升级记录
func (r *OTARepository) GetDeviceUpgrade(ctx context.Context, deviceSN string, firmwareID int64) (*model.DeviceUpgrade, error) {
	var du model.DeviceUpgrade
	err := r.db.QueryRow(ctx, `
		SELECT id, device_sn, firmware_id, firmware_version, COALESCE(target_chip,''),
		       COALESCE(old_version,''), status, COALESCE(stage,''), stage_progress, overall_progress, COALESCE(progress,0), COALESCE(error_message,''),
		       COALESCE(retry_count,0), pushed_by, started_at, completed_at, created_at, updated_at
		FROM device_upgrades
		WHERE device_sn = $1 AND firmware_id = $2
	`, deviceSN, firmwareID).Scan(
		&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
		&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
		&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &du, nil
}

// GetLatestTaskDevice 保留兼容，查询 device_upgrades
func (r *OTARepository) GetLatestTaskDevice(ctx context.Context, sn string) (*model.DeviceUpgrade, error) {
	return r.GetDeviceUpgradeBySN(ctx, sn)
}

// GetDeviceUpgradeBySN 获取设备最新的升级记录
func (r *OTARepository) GetDeviceUpgradeBySN(ctx context.Context, sn string) (*model.DeviceUpgrade, error) {
	var du model.DeviceUpgrade
	var taskID, pkgID int64
	err := r.db.QueryRow(ctx, `
		SELECT id, device_sn, firmware_id, firmware_version, COALESCE(target_chip,''),
		       COALESCE(old_version,''), status, COALESCE(stage,''), stage_progress, overall_progress, COALESCE(progress,0), COALESCE(error_message,''),
		       COALESCE(retry_count,0), pushed_by, COALESCE(source,'admin'), started_at, completed_at, created_at, updated_at,
		       COALESCE(task_id, 0), COALESCE(upgrade_package_id, 0)
		FROM device_upgrades
		WHERE device_sn = $1
		ORDER BY updated_at DESC
		LIMIT 1
	`, sn).Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
		&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
		&du.RetryCount, &du.PushedBy, &du.Source, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
		&taskID, &pkgID)
	if err != nil {
		return nil, err
	}
	if taskID > 0 {
		du.TaskID = &taskID
	}
	if pkgID > 0 {
		du.UpgradePackageID = &pkgID
	}
	return &du, nil
}

// ListDeviceUpgradesBySNAndTaskID 获取设备在指定任务中的全部芯片升级记录。
// 升级包可能包含多个芯片，调用方必须基于全部记录计算任务级状态。
func (r *OTARepository) ListDeviceUpgradesBySNAndTaskID(ctx context.Context, sn string, taskID int64) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, device_sn, firmware_id, firmware_version, COALESCE(target_chip,''),
		       COALESCE(old_version,''), status, COALESCE(stage,''), stage_progress, overall_progress, COALESCE(progress,0), COALESCE(error_message,''),
		       COALESCE(retry_count,0), pushed_by, COALESCE(source,'admin'), started_at, completed_at, created_at, updated_at,
		       COALESCE(task_id, 0), COALESCE(upgrade_package_id, 0)
		FROM device_upgrades
		WHERE device_sn = $1 AND task_id = $2
		ORDER BY target_chip, id
	`, sn, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var storedTaskID, pkgID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.Source, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&storedTaskID, &pkgID); err != nil {
			return nil, err
		}
		if storedTaskID > 0 {
			du.TaskID = &storedTaskID
		}
		if pkgID > 0 {
			du.UpgradePackageID = &pkgID
		}
		result = append(result, du)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// GetDeviceOTAHistory 兼容旧接口，查询 device_upgrades
func (r *OTARepository) GetDeviceOTAHistory(ctx context.Context, sn string, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	return r.GetDeviceUpgradeHistory(ctx, sn, page, pageSize)
}

// DeviceInfo 设备基本信息
type DeviceInfo struct {
	IdentityState    string `json:"identity_state"`
	IdentityRevision int64  `json:"identity_revision"`
	HardwareVersion  string `json:"hardware_version"`
	HardwareKnown    bool   `json:"-"`
	SN               string `json:"sn"`
	Model            string `json:"model"`
	FirmwareArm      string `json:"firmware_arm"`
	FirmwareEsp      string `json:"firmware_esp"`
	FirmwareDSP      string `json:"firmware_dsp"`
	FirmwareBMS      string `json:"firmware_bms"`
	MainVersion      string `json:"main_version"`
	IsOnline         bool   `json:"is_online"`
}

// VersionSummary 生成合并主版本号，如 "V1.2.3.20240510-V1.2.0.20260629"
func (d *DeviceInfo) VersionSummary() string {
	parts := []string{}
	if d.FirmwareArm != "" {
		parts = append(parts, d.FirmwareArm)
	}
	if d.FirmwareEsp != "" {
		parts = append(parts, d.FirmwareEsp)
	}
	if d.FirmwareDSP != "" {
		parts = append(parts, d.FirmwareDSP)
	}
	if d.FirmwareBMS != "" {
		parts = append(parts, d.FirmwareBMS)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "-")
}

// ChipVersions 返回各芯片当前版本的结构化 map
func (d *DeviceInfo) ChipVersions() map[string]string {
	m := map[string]string{}
	if d.FirmwareArm != "" {
		m["arm"] = d.FirmwareArm
	}
	if d.FirmwareEsp != "" {
		m["esp"] = d.FirmwareEsp
	}
	if d.FirmwareDSP != "" {
		m["dsp"] = d.FirmwareDSP
	}
	if d.FirmwareBMS != "" {
		m["bms"] = d.FirmwareBMS
	}
	return m
}

// GetDeviceBySN 根据SN获取设备信息
func (r *OTARepository) GetDeviceBySN(ctx context.Context, sn string) (*DeviceInfo, error) {
	return r.GetDeviceInfoForOTA(ctx, sn)
}

// CheckDeviceOwnership 检查设备是否在指定用户的管理范围内。
// 保留方法名以兼容现有调用方；管理范围包含系统管理员、组织层级下级用户、
// 设备直属用户以及 user_device_rel 显式共享关系。
func (r *OTARepository) CheckDeviceOwnership(ctx context.Context, sn string, userID int64) (bool, error) {
	var allowed bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM devices d
			WHERE d.sn = $2
			  AND d.deleted_at IS NULL
			  AND (
				d.user_id = $1
				OR EXISTS (
					SELECT 1
					FROM users actor
					WHERE actor.id = $1
					  AND actor.is_system_admin = TRUE
					  AND actor.status = 1
					  AND actor.deleted_at IS NULL
				)
				OR EXISTS (
					SELECT 1
					FROM v_user_hierarchy hierarchy
					WHERE hierarchy.ancestor_id = $1
					  AND hierarchy.descendant_id = d.user_id
				)
				OR EXISTS (
					SELECT 1
					FROM user_device_rel relation
					WHERE relation.user_id = $1
					  AND relation.device_sn = d.sn
				)
			  )
		)
	`, userID, sn).Scan(&allowed)
	return allowed, err
}

// GetLatestFirmware 获取指定型号的最新固件。sn 非空时按发布范围/灰度过滤。
func (r *OTARepository) GetLatestFirmware(ctx context.Context, sn, deviceModel, targetChip string) (*model.Firmware, error) {
	list, err := r.ListPublishedFirmwareForDevice(ctx, sn, targetChip)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 || (deviceModel != "" && list[0].Model != deviceModel) {
		return nil, pgx.ErrNoRows
	}
	return &list[0], nil
}

// GetLatestMainVersion 获取指定芯片的最大主版本号
func (r *OTARepository) GetLatestMainVersion(ctx context.Context, targetChip string) (string, error) {
	var mainVersion string
	err := r.db.QueryRow(ctx, `
		SELECT COALESCE(MAX(main_version), '') 
		FROM firmware_versions 
		WHERE target_chip = $1 AND status = 1
	`, targetChip).Scan(&mainVersion)
	if err != nil {
		return "", err
	}
	return mainVersion, nil
}

// ========== App版本管理 ==========

// GetLatestAppVersion only returns releases visible to all installations.
func (r *OTARepository) GetLatestAppVersion(ctx context.Context, platform string) (*model.AppVersion, error) {
	return r.GetAppVersionForRollout(ctx, platform, 100)
}

// Filter before sorting so a paused or ineligible release cannot hide a stable upgrade.
func (r *OTARepository) GetAppVersionForRollout(ctx context.Context, platform string, threshold int) (*model.AppVersion, error) {
	if threshold < 1 || threshold > 100 {
		return nil, errors.New("invalid installation rollout threshold")
	}
	var v model.AppVersion
	err := r.db.QueryRow(ctx, `
		SELECT id, platform, version_code, version_name, 
		       COALESCE(download_url,''), COALESCE(file_size,0), COALESCE(file_md5,''),
		       COALESCE(changelog,''), is_force, COALESCE(min_supported_version,0),
		       COALESCE(rollout_percentage,100), COALESCE(is_rolled_back,FALSE), rolled_back_at,
		       status, created_at,
		       COALESCE(file_sha256,''), COALESCE(package_name,''), COALESCE(file_name,''),
		       COALESCE(min_sdk,0), COALESCE(target_sdk,0)
		FROM app_versions
		WHERE platform = $1 AND status = 1 AND COALESCE(is_rolled_back, FALSE) = FALSE
         AND COALESCE(rollout_percentage,100) BETWEEN $2 AND 100
        ORDER BY version_code DESC, id DESC
		LIMIT 1
	`, platform, threshold).Scan(&v.ID, &v.Platform, &v.VersionCode, &v.VersionName,
		&v.DownloadURL, &v.FileSize, &v.FileMD5,
		&v.Changelog, &v.IsForce, &v.MinSupportedVersion,
		&v.RolloutPercentage, &v.IsRolledBack, &v.RolledBackAt,
		&v.Status, &v.CreatedAt,
		&v.FileSHA256, &v.PackageName, &v.FileName,
		&v.MinSDK, &v.TargetSDK)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// CreateAppVersion 创建App版本
func (r *OTARepository) CreateAppVersion(ctx context.Context, v *model.AppVersion) error {
	if v.RolloutPercentage < 0 || v.RolloutPercentage > 100 {
		return errors.New("invalid app rollout percentage")
	}
	return r.db.QueryRow(ctx, `
		INSERT INTO app_versions (platform, version_code, version_name, download_url, file_size, file_md5,
		                          changelog, is_force, min_supported_version, rollout_percentage, status, created_by,
		                          file_sha256, package_name, file_name, min_sdk, target_sdk)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,1,$11,$12,$13,$14,$15,$16)
		RETURNING id, created_at
	`, v.Platform, v.VersionCode, v.VersionName, v.DownloadURL, v.FileSize, v.FileMD5,
		v.Changelog, v.IsForce, v.MinSupportedVersion, v.RolloutPercentage, v.CreatedBy,
		v.FileSHA256, v.PackageName, v.FileName, v.MinSDK, v.TargetSDK).
		Scan(&v.ID, &v.CreatedAt)
}

// ListAppVersions 列出所有App版本
func (r *OTARepository) ListAppVersions(ctx context.Context, platform string) ([]model.AppVersion, error) {
	query := `
		SELECT id, platform, version_code, version_name, 
		       COALESCE(download_url,''), COALESCE(file_size,0), COALESCE(file_md5,''),
		       COALESCE(changelog,''), is_force, COALESCE(min_supported_version,0),
		       COALESCE(rollout_percentage,100), COALESCE(is_rolled_back,FALSE), rolled_back_at,
		       status, created_at,
		       COALESCE(file_sha256,''), COALESCE(package_name,''), COALESCE(file_name,''),
		       COALESCE(min_sdk,0), COALESCE(target_sdk,0)
		FROM app_versions WHERE status = 1
	`
	args := []interface{}{}
	if platform != "" {
		query += " AND platform = $1"
		args = append(args, platform)
	}
	query += " ORDER BY version_code DESC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.AppVersion, 0)
	for rows.Next() {
		var v model.AppVersion
		if err := rows.Scan(&v.ID, &v.Platform, &v.VersionCode, &v.VersionName,
			&v.DownloadURL, &v.FileSize, &v.FileMD5,
			&v.Changelog, &v.IsForce, &v.MinSupportedVersion,
			&v.RolloutPercentage, &v.IsRolledBack, &v.RolledBackAt,
			&v.Status, &v.CreatedAt,
			&v.FileSHA256, &v.PackageName, &v.FileName,
			&v.MinSDK, &v.TargetSDK); err != nil {
			continue
		}
		result = append(result, v)
	}
	return result, nil
}

// UpdateAppVersionRollout 更新App版本灰度比例
func (r *OTARepository) UpdateAppVersionRollout(ctx context.Context, id int64, percentage int) error {
	if percentage < 0 || percentage > 100 {
		return errors.New("invalid app rollout percentage")
	}
	_, err := r.db.Exec(ctx, "UPDATE app_versions SET rollout_percentage = $1, updated_at = NOW() WHERE id = $2", percentage, id)
	return err
}

// RollbackAppVersion 回滚App版本
func (r *OTARepository) RollbackAppVersion(ctx context.Context, id int64) error {
	_, err := r.db.Exec(ctx, "UPDATE app_versions SET is_rolled_back = TRUE, rolled_back_at = NOW(), rollout_percentage = 0, updated_at = NOW() WHERE id = $1", id)
	return err
}

// RestoreAppVersion 恢复已回滚的App版本
func (r *OTARepository) RestoreAppVersion(ctx context.Context, id int64, percentage int) error {
	if percentage < 0 || percentage > 100 {
		return errors.New("invalid app rollout percentage")
	}
	_, err := r.db.Exec(ctx, "UPDATE app_versions SET is_rolled_back = FALSE, rolled_back_at = NULL, rollout_percentage = $1, updated_at = NOW() WHERE id = $2", percentage, id)
	return err
}

// DeleteAppVersion 删除App版本（软删除）
func (r *OTARepository) DeleteAppVersion(ctx context.Context, id int64) error {
	_, err := r.db.Exec(ctx, "UPDATE app_versions SET status = 0 WHERE id = $1", id)
	return err
}

// ========== 升级包管理 ==========

// CreateUpgradePackage 创建升级包（事务）
func (r *OTARepository) CreateUpgradePackage(ctx context.Context, pkg *model.UpgradePackage) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = tx.QueryRow(ctx, `
		INSERT INTO upgrade_packages (model, main_version, changelog, is_force, created_by, status,
			user_version, user_changelog, rollout_type, rollout_targets, is_published)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $7, $8, $9, $10)
		RETURNING id, created_at, updated_at
	`, pkg.Model, pkg.MainVersion, pkg.Changelog, pkg.IsForce, pkg.CreatedBy,
		pkg.UserVersion, pkg.UserChangelog, pkg.RolloutType, pkg.RolloutTargets, pkg.IsPublished).
		Scan(&pkg.ID, &pkg.CreatedAt, &pkg.UpdatedAt)
	if err != nil {
		return err
	}

	for i := range pkg.Items {
		pkg.Items[i].PackageID = pkg.ID
		err = tx.QueryRow(ctx, `
			INSERT INTO upgrade_package_items (package_id, firmware_id, target_chip, firmware_version)
			VALUES ($1, $2, $3, $4)
			RETURNING id
		`, pkg.ID, pkg.Items[i].FirmwareID, pkg.Items[i].TargetChip, pkg.Items[i].FirmwareVersion).
			Scan(&pkg.Items[i].ID)
		if err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// GetUpgradePackage 查询升级包详情（含 items）
func (r *OTARepository) GetUpgradePackage(ctx context.Context, id int64) (*model.UpgradePackage, error) {
	var pkg model.UpgradePackage
	err := r.db.QueryRow(ctx, `
		SELECT id, model, main_version, COALESCE(changelog,''), is_force, status,
		       COALESCE(created_by,0), created_at, updated_at,
		       COALESCE(user_version,''), COALESCE(user_changelog,''),
		       COALESCE(rollout_type,'all'), COALESCE(rollout_targets,''), COALESCE(is_published,FALSE)
		FROM upgrade_packages WHERE id = $1 AND status = 1
	`, id).Scan(&pkg.ID, &pkg.Model, &pkg.MainVersion, &pkg.Changelog, &pkg.IsForce,
		&pkg.Status, &pkg.CreatedBy, &pkg.CreatedAt, &pkg.UpdatedAt,
		&pkg.UserVersion, &pkg.UserChangelog, &pkg.RolloutType, &pkg.RolloutTargets, &pkg.IsPublished)
	if err != nil {
		return nil, err
	}

	rows, err := r.db.Query(ctx, `
		SELECT upi.id, upi.package_id, upi.firmware_id, upi.target_chip, upi.firmware_version,
		       COALESCE(f.file_url,''), COALESCE(f.file_size,0), COALESCE(f.file_md5,''), COALESCE(f.file_sha256,''),
		       COALESCE(f.security_version,0), COALESCE(f.release_signature,''),
		       ARRAY(SELECT h.hardware_version FROM firmware_hardware_versions h WHERE h.firmware_id = f.id ORDER BY h.hardware_version)
		FROM upgrade_package_items upi
		JOIN firmware_versions f ON upi.firmware_id = f.id
		WHERE upi.package_id = $1
		ORDER BY upi.target_chip
	`, id)
	if err != nil {
		return &pkg, nil
	}
	defer rows.Close()

	for rows.Next() {
		var item model.UpgradePackageItem
		if err := rows.Scan(&item.ID, &item.PackageID, &item.FirmwareID, &item.TargetChip,
			&item.FirmwareVersion, &item.FileURL, &item.FileSize, &item.FileMD5, &item.FileSHA256,
			&item.SecurityVersion, &item.ReleaseSignature, &item.HardwareVersions); err != nil {
			continue
		}
		pkg.Items = append(pkg.Items, item)
	}
	return &pkg, nil
}

// ListUpgradePackages 升级包列表
func (r *OTARepository) ListUpgradePackages(ctx context.Context, modelFilter string) ([]model.UpgradePackage, error) {
	query := `
		SELECT id, model, main_version, COALESCE(changelog,''), is_force, status,
		       COALESCE(created_by,0), created_at, updated_at,
		       COALESCE(user_version,''), COALESCE(user_changelog,''),
		       COALESCE(rollout_type,'all'), COALESCE(rollout_targets,''), COALESCE(is_published,FALSE)
		FROM upgrade_packages WHERE status = 1
	`
	args := []interface{}{}
	if modelFilter != "" {
		query += " AND model = $1"
		args = append(args, modelFilter)
	}
	query += " ORDER BY created_at DESC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.UpgradePackage, 0)
	for rows.Next() {
		var pkg model.UpgradePackage
		if err := rows.Scan(&pkg.ID, &pkg.Model, &pkg.MainVersion, &pkg.Changelog, &pkg.IsForce,
			&pkg.Status, &pkg.CreatedBy, &pkg.CreatedAt, &pkg.UpdatedAt,
			&pkg.UserVersion, &pkg.UserChangelog, &pkg.RolloutType, &pkg.RolloutTargets, &pkg.IsPublished); err != nil {
			continue
		}
		result = append(result, pkg)
	}

	// 批量查询 items
	for i := range result {
		pkgRows, err := r.db.Query(ctx, `
			SELECT upi.id, upi.package_id, upi.firmware_id, upi.target_chip, upi.firmware_version,
			       COALESCE(f.file_url,''), COALESCE(f.file_size,0), COALESCE(f.file_md5,''), COALESCE(f.file_sha256,''),
			       COALESCE(f.security_version,0), COALESCE(f.release_signature,''),
		       ARRAY(SELECT h.hardware_version FROM firmware_hardware_versions h WHERE h.firmware_id = f.id ORDER BY h.hardware_version)
			FROM upgrade_package_items upi
			JOIN firmware_versions f ON upi.firmware_id = f.id
			WHERE upi.package_id = $1 ORDER BY upi.target_chip
		`, result[i].ID)
		if err == nil {
			for pkgRows.Next() {
				var item model.UpgradePackageItem
				if err := pkgRows.Scan(&item.ID, &item.PackageID, &item.FirmwareID, &item.TargetChip,
					&item.FirmwareVersion, &item.FileURL, &item.FileSize, &item.FileMD5, &item.FileSHA256,
					&item.SecurityVersion, &item.ReleaseSignature, &item.HardwareVersions); err == nil {
					result[i].Items = append(result[i].Items, item)
				}
			}
			pkgRows.Close()
		}
	}
	return result, nil
}

// GetPublishedPackagesForDevice 查询设备可见的已发布升级包
func (r *OTARepository) GetPublishedPackagesForDevice(ctx context.Context, sn string, userID int64) ([]model.UpgradePackage, error) {
	device, err := r.GetDeviceBySN(ctx, sn)
	if err != nil {
		return nil, fmt.Errorf("get device by sn: %w", err)
	}

	// model 规范化（trim + 大小写归一）：降低设备上报 model 与升级包 model 格式差异（空格/大小写）导致的空列表；
	// 仍保持精确匹配语义，避免跨型号误配。
	deviceModel := strings.ToUpper(strings.TrimSpace(device.Model))

	rows, err := r.db.Query(ctx, `
		SELECT id, model, main_version, COALESCE(changelog,''), is_force, status,
		       COALESCE(created_by,0), created_at, updated_at,
		       COALESCE(user_version,''), COALESCE(user_changelog,''),
		       COALESCE(rollout_type,'all'), COALESCE(rollout_targets,''), COALESCE(is_published,FALSE)
		FROM upgrade_packages
		WHERE status = 1
		  AND is_published = TRUE
		  AND model = $1
		  AND (
		      rollout_type = 'all'
		      OR (rollout_type = 'model' AND $2 = ANY(string_to_array(rollout_targets, ',')))
		      OR (rollout_type = 'user' AND $3::text = ANY(string_to_array(rollout_targets, ',')))
		      OR (rollout_type = 'device' AND $4 = ANY(string_to_array(rollout_targets, ',')))
		  )
		ORDER BY created_at DESC
	`, deviceModel, deviceModel, fmt.Sprintf("%d", userID), sn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	candidates := make([]model.UpgradePackage, 0)
	for rows.Next() {
		var pkg model.UpgradePackage
		if err := rows.Scan(&pkg.ID, &pkg.Model, &pkg.MainVersion, &pkg.Changelog, &pkg.IsForce,
			&pkg.Status, &pkg.CreatedBy, &pkg.CreatedAt, &pkg.UpdatedAt,
			&pkg.UserVersion, &pkg.UserChangelog, &pkg.RolloutType, &pkg.RolloutTargets, &pkg.IsPublished); err != nil {
			continue
		}
		candidates = append(candidates, pkg)
	}

	if len(candidates) == 0 {
		return nil, nil
	}

	result := make([]model.UpgradePackage, 0)
	for i := range candidates {
		pkgRows, err := r.db.Query(ctx, `
			SELECT upi.id, upi.package_id, upi.firmware_id, upi.target_chip, upi.firmware_version,
			       COALESCE(f.file_url,''), COALESCE(f.file_size,0), COALESCE(f.file_md5,''), COALESCE(f.file_sha256,''),
			       COALESCE(f.security_version,0), COALESCE(f.release_signature,''),
		       ARRAY(SELECT h.hardware_version FROM firmware_hardware_versions h WHERE h.firmware_id = f.id ORDER BY h.hardware_version)
			FROM upgrade_package_items upi
			JOIN firmware_versions f ON upi.firmware_id = f.id
			WHERE upi.package_id = $1 ORDER BY upi.target_chip
		`, candidates[i].ID)
		if err != nil {
			continue
		}

		hasItem := false
		for pkgRows.Next() {
			var item model.UpgradePackageItem
			if err := pkgRows.Scan(&item.ID, &item.PackageID, &item.FirmwareID, &item.TargetChip,
				&item.FirmwareVersion, &item.FileURL, &item.FileSize, &item.FileMD5, &item.FileSHA256,
				&item.SecurityVersion, &item.ReleaseSignature, &item.HardwareVersions); err != nil {
				continue
			}
			candidates[i].Items = append(candidates[i].Items, item)
			hasItem = true
		}
		pkgRows.Close()

		// 显示所有已发布的升级包，让用户自己选择是否升级
		if hasItem {
			result = append(result, candidates[i])
		}
	}

	return result, nil
}

// DeleteUpgradePackage 软删除升级包
func (r *OTARepository) DeleteUpgradePackage(ctx context.Context, id int64) error {
	_, err := r.db.Exec(ctx, "UPDATE upgrade_packages SET status = 0, updated_at = NOW() WHERE id = $1", id)
	return err
}

// RollbackToPackage 将设备回退到指定升级包版本
func (r *OTARepository) RollbackToPackage(ctx context.Context, sn string, packageID int64) (int64, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 事务内查询升级包（避免 TOCTOU 竞态）
	var pkg model.UpgradePackage
	err = tx.QueryRow(ctx, `
		SELECT id, model, main_version, COALESCE(changelog,''), is_force, status,
		       COALESCE(created_by,0), created_at, updated_at
		FROM upgrade_packages WHERE id = $1 AND status = 1
	`, packageID).Scan(&pkg.ID, &pkg.Model, &pkg.MainVersion, &pkg.Changelog, &pkg.IsForce,
		&pkg.Status, &pkg.CreatedBy, &pkg.CreatedAt, &pkg.UpdatedAt)
	if err != nil {
		return 0, fmt.Errorf("upgrade package not found")
	}

	pkgItemRows, err := tx.Query(ctx, `
		SELECT upi.id, upi.package_id, upi.firmware_id, upi.target_chip, upi.firmware_version,
		       COALESCE(f.file_url,''), COALESCE(f.file_size,0), COALESCE(f.file_md5,''), COALESCE(f.file_sha256,''),
		       COALESCE(f.security_version,0), COALESCE(f.release_signature,''),
		       ARRAY(SELECT h.hardware_version FROM firmware_hardware_versions h WHERE h.firmware_id = f.id ORDER BY h.hardware_version)
		FROM upgrade_package_items upi
		JOIN firmware_versions f ON upi.firmware_id = f.id
		WHERE upi.package_id = $1
		ORDER BY upi.target_chip
	`, packageID)
	if err == nil {
		for pkgItemRows.Next() {
			var item model.UpgradePackageItem
			if err := pkgItemRows.Scan(&item.ID, &item.PackageID, &item.FirmwareID, &item.TargetChip,
				&item.FirmwareVersion, &item.FileURL, &item.FileSize, &item.FileMD5, &item.FileSHA256,
				&item.SecurityVersion, &item.ReleaseSignature, &item.HardwareVersions); err == nil {
				pkg.Items = append(pkg.Items, item)
			}
		}
		pkgItemRows.Close()
	}

	// 事务内查询设备信息（避免 TOCTOU 竞态）
	var device DeviceInfo
	err = tx.QueryRow(ctx, `
		SELECT sn, COALESCE(model,''), COALESCE(firmware_arm,''), COALESCE(firmware_esp,''),
		       COALESCE(firmware_dsp,''), COALESCE(firmware_bms,''), COALESCE(main_version,'')
		FROM devices WHERE sn = $1
	`, sn).Scan(&device.SN, &device.Model, &device.FirmwareArm, &device.FirmwareEsp, &device.FirmwareDSP, &device.FirmwareBMS, &device.MainVersion)
	if err != nil {
		return 0, fmt.Errorf("get device by sn: %w", err)
	}

	task := &model.UpgradeTask{
		Name:          fmt.Sprintf("回退到 %s", pkg.MainVersion),
		TaskType:      model.TaskTypePackage,
		PackageID:     &packageID,
		Model:         pkg.Model,
		TargetVersion: pkg.MainVersion,
		Status:        model.TaskStatusPending,
		ExecuteMode:   model.ExecuteModeManual,
		TotalDevices:  1,
		Source:        model.OTASourceAdmin,
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO upgrade_tasks (name, task_type, firmware_id, package_id, model, target_version,
		    status, execute_mode, scheduled_at, rollout_percent, total_devices, created_by,
		    source, triggered_by, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING id, created_at, updated_at
	`, task.Name, task.TaskType, task.FirmwareID, task.PackageID, task.Model, task.TargetVersion,
		task.Status, task.ExecuteMode, task.ScheduledAt, task.RolloutPercent, task.TotalDevices, task.CreatedBy,
		task.Source, task.TriggeredBy, task.Notes).
		Scan(&task.ID, &task.CreatedAt, &task.UpdatedAt)
	if err != nil {
		return 0, fmt.Errorf("insert upgrade task: %w", err)
	}

	chipVersions := map[string]string{
		"arm": device.FirmwareArm,
		"esp": device.FirmwareEsp,
		"dsp": device.FirmwareDSP,
		"bms": device.FirmwareBMS,
	}

	for _, item := range pkg.Items {
		currentVer := chipVersions[item.TargetChip]
		if currentVer == item.FirmwareVersion {
			continue
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO device_upgrades (device_sn, firmware_id, firmware_version, target_chip,
			    old_version, status, progress, error_message, retry_count, pushed_by,
			    upgrade_package_id, task_id, source, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW(), NOW())
			ON CONFLICT (task_id, device_sn, target_chip) WHERE task_id IS NOT NULL DO UPDATE SET
			    status = CASE
			        WHEN device_upgrades.status = 'success' THEN device_upgrades.status
			        ELSE $6
			    END,
			    firmware_version = $3,
			    old_version = CASE WHEN device_upgrades.old_version = '' THEN $5 ELSE device_upgrades.old_version END,
			    progress = $7,
			    task_id = COALESCE($12, device_upgrades.task_id),
			    source = $13,
			    updated_at = NOW()
		`, sn, item.FirmwareID, item.FirmwareVersion, item.TargetChip, currentVer,
			model.UpgradeStatusPending, 0, "", 0, nil, packageID, task.ID, model.OTASourceAdmin)
		if err != nil {
			return 0, fmt.Errorf("insert device upgrade: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit transaction: %w", err)
	}
	return task.ID, nil
}

// GetLatestPackageVersion 获取指定型号的最新升级包主版本号。
// 不按 status 过滤：软删除(status=0)的行仍占用 (model, main_version) 唯一键，
// 生成新版本号时必须越过它们，否则"删包后重建"会撞 uq_package_model_version。
func (r *OTARepository) GetLatestPackageVersion(ctx context.Context, model string) (string, error) {
	var mainVersion string
	err := r.db.QueryRow(ctx, `
		SELECT COALESCE(main_version, '') FROM upgrade_packages
		WHERE model = $1
		ORDER BY created_at DESC LIMIT 1
	`, model).Scan(&mainVersion)
	if err != nil {
		return "", err
	}
	return mainVersion, nil
}

// UpsertPackageUpgrade 升级包模式 UPSERT device_upgrades
func (r *OTARepository) UpsertPackageUpgrade(ctx context.Context, du *model.DeviceUpgrade) error {
	return r.db.QueryRow(ctx, `
		INSERT INTO device_upgrades (device_sn, firmware_id, firmware_version, target_chip,
		    old_version, status, progress, error_message, retry_count, pushed_by, upgrade_package_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NOW(), NOW())
		ON CONFLICT (task_id, device_sn, target_chip) WHERE task_id IS NOT NULL DO UPDATE SET
		    status = CASE
		        WHEN device_upgrades.status = 'success' THEN device_upgrades.status
		        WHEN $6 = 'pending' AND device_upgrades.status = 'failed' THEN 'pending'
		        ELSE $6
		    END,
		    firmware_version = $3,
		    old_version = CASE WHEN device_upgrades.old_version = '' THEN $5 ELSE device_upgrades.old_version END,
		    progress = $7,
		    error_message = CASE WHEN $6 = 'failed' THEN $8 ELSE device_upgrades.error_message END,
		    retry_count = CASE WHEN $6 = 'pending' AND device_upgrades.status = 'failed'
		                  THEN device_upgrades.retry_count + 1 ELSE device_upgrades.retry_count END,
		    pushed_by = COALESCE($10, device_upgrades.pushed_by),
		    started_at = CASE WHEN $6 IN ('downloading','upgrading') AND device_upgrades.started_at IS NULL
		                THEN NOW() ELSE device_upgrades.started_at END,
		    completed_at = CASE WHEN $6 IN ('success','failed') THEN NOW() ELSE device_upgrades.completed_at END,
		    updated_at = NOW()
		RETURNING id, created_at, updated_at
	`, du.DeviceSN, du.FirmwareID, du.FirmwareVersion, du.TargetChip,
		du.OldVersion, du.Status, du.Progress, du.ErrorMessage, du.RetryCount, du.PushedBy, du.UpgradePackageID).
		Scan(&du.ID, &du.CreatedAt, &du.UpdatedAt)
}

// GetPendingPackageUpgradeForDevice 获取设备待执行的升级包升级（返回所有芯片的升级记录）
func (r *OTARepository) GetPendingPackageUpgradeForDevice(ctx context.Context, sn string) ([]model.DeviceUpgrade, *model.UpgradePackage, error) {
	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(du.upgrade_package_id, 0),
		       COALESCE(up.main_version,''), COALESCE(up.changelog,''), COALESCE(up.is_force,FALSE)
		FROM device_upgrades du
		LEFT JOIN upgrade_packages up ON du.upgrade_package_id = up.id
		WHERE du.device_sn = $1 AND du.status = 'pending' AND du.upgrade_package_id IS NOT NULL
		ORDER BY du.updated_at DESC
	`, sn)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	upgrades := make([]model.DeviceUpgrade, 0)
	var pkg model.UpgradePackage
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID int64
		var mainVer, changelog string
		var isForce bool
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&pkgID, &mainVer, &changelog, &isForce); err != nil {
			continue
		}
		du.UpgradePackageID = &pkgID
		du.PackageMainVersion = mainVer
		pkg.ID = pkgID
		pkg.MainVersion = mainVer
		pkg.Changelog = changelog
		pkg.IsForce = isForce
		upgrades = append(upgrades, du)
	}
	if len(upgrades) == 0 {
		return nil, nil, nil
	}
	return upgrades, &pkg, nil
}

// UpdateDeviceMainVersion 更新设备主版本号
func (r *OTARepository) UpdateDeviceMainVersion(ctx context.Context, sn string, mainVersion string) error {
	_, err := r.db.Exec(ctx, "UPDATE devices SET main_version = $1, updated_at = NOW() WHERE sn = $2", mainVersion, sn)
	return err
}

// GetSuccessfulUpgradesByPackage 获取升级包下所有成功升级的记录
func (r *OTARepository) GetSuccessfulUpgradesByPackage(ctx context.Context, packageID int64) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(du.upgrade_package_id, 0)
		FROM device_upgrades du
		WHERE du.upgrade_package_id = $1 AND du.status = 'success'
		ORDER BY du.updated_at DESC
	`, packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	upgrades := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&pkgID); err != nil {
			continue
		}
		du.UpgradePackageID = &pkgID
		upgrades = append(upgrades, du)
	}
	return upgrades, nil
}

// FindFirmwareByVersion 按 model+version+target_chip 查找固件
func (r *OTARepository) FindFirmwareByVersion(ctx context.Context, deviceModel, version, targetChip string, _ ...string) (*model.Firmware, error) {
	var f model.Firmware
	err := scanFirmware(r.db.QueryRow(ctx, `SELECT `+firmwareSelectCols("f")+` FROM firmware_versions f
 WHERE `+firmwareModelSQL("f", "$1")+` AND f.version=$2 AND f.target_chip=$3 AND f.release_status='published' AND f.status=1
 ORDER BY f.published_at DESC NULLS LAST,f.id DESC LIMIT 1`, deviceModel, version, targetChip), &f)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// GetPackageUpgradesByPackageID 获取指定升级包的所有设备升级记录
func (r *OTARepository) GetPackageUpgradesByPackageID(ctx context.Context, packageID int64) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(du.upgrade_package_id, 0)
		FROM device_upgrades du
		WHERE du.upgrade_package_id = $1
		ORDER BY du.device_sn, du.target_chip
	`, packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&pkgID); err != nil {
			continue
		}
		du.UpgradePackageID = &pkgID
		result = append(result, du)
	}
	return result, nil
}

// GetUpgradeBySNAndPackage 获取设备在某个升级包下的所有升级记录
func (r *OTARepository) GetUpgradeBySNAndPackage(ctx context.Context, sn string, packageID int64) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(du.upgrade_package_id, 0)
		FROM device_upgrades du
		WHERE du.device_sn = $1 AND du.upgrade_package_id = $2
		ORDER BY du.target_chip
	`, sn, packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&pkgID); err != nil {
			continue
		}
		du.UpgradePackageID = &pkgID
		result = append(result, du)
	}
	return result, nil
}

// GetUpgradeByID 根据 ID 获取单条升级记录
func (r *OTARepository) GetUpgradeByID(ctx context.Context, id int64) (*model.DeviceUpgrade, error) {
	var du model.DeviceUpgrade
	err := r.db.QueryRow(ctx, `
		SELECT id, device_sn, firmware_id, firmware_version, COALESCE(target_chip,''),
		       COALESCE(old_version,''), status, COALESCE(stage,''), stage_progress, overall_progress, COALESCE(progress,0), COALESCE(error_message,''),
		       COALESCE(retry_count,0), pushed_by, started_at, completed_at, created_at, updated_at,
		       COALESCE(upgrade_package_id, 0)
		FROM device_upgrades WHERE id = $1
	`, id).Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
		&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
		&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
		&du.UpgradePackageID)
	if err != nil {
		return nil, err
	}
	return &du, nil
}

// GetPendingUpgradesBySN 获取设备所有待执行的升级记录
func (r *OTARepository) GetPendingUpgradesBySN(ctx context.Context, sn string) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, device_sn, firmware_id, firmware_version, COALESCE(target_chip,''),
		       COALESCE(old_version,''), COALESCE(status,''), COALESCE(stage,''), stage_progress, overall_progress, COALESCE(progress,0), COALESCE(error_message,''),
		       COALESCE(retry_count,0), pushed_by, started_at, completed_at, created_at, updated_at,
		       COALESCE(upgrade_package_id, 0)
		FROM device_upgrades
		WHERE device_sn = $1 AND status = 'pending'
		ORDER BY created_at DESC
	`, sn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	upgrades := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&pkgID); err != nil {
			continue
		}
		if pkgID > 0 {
			du.UpgradePackageID = &pkgID
		}
		upgrades = append(upgrades, du)
	}
	return upgrades, nil
}

// ========== 升级任务管理 ==========

// CreateUpgradeTask 创建升级任务
func (r *OTARepository) CreateUpgradeTask(ctx context.Context, t *model.UpgradeTask) error {
	if t.Source == "" {
		t.Source = model.OTASourceAdmin
	}
	return r.db.QueryRow(ctx, `
		INSERT INTO upgrade_tasks (name, task_type, firmware_id, package_id, model, target_version,
		    status, execute_mode, scheduled_at, rollout_percent, total_devices, created_by,
		    source, triggered_by, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING id, created_at, updated_at
	`, t.Name, t.TaskType, t.FirmwareID, t.PackageID, t.Model, t.TargetVersion,
		t.Status, t.ExecuteMode, t.ScheduledAt, t.RolloutPercent, t.TotalDevices, t.CreatedBy,
		t.Source, t.TriggeredBy, t.Notes).
		Scan(&t.ID, &t.CreatedAt, &t.UpdatedAt)
}

// CreateTaskFromAppTrigger App 端触发升级时创建任务与升级记录
func (r *OTARepository) CreateTaskFromAppTrigger(ctx context.Context, userID int64, sn string, firmwareID int64, packageID *int64) (int64, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 事务内查询设备信息（避免 TOCTOU 竞态）
	var device DeviceInfo
	err = tx.QueryRow(ctx, `
		SELECT sn, COALESCE(model,''), COALESCE(firmware_arm,''), COALESCE(firmware_esp,''),
		       COALESCE(firmware_dsp,''), COALESCE(firmware_bms,''), COALESCE(main_version,'')
		FROM devices WHERE sn = $1
	`, sn).Scan(&device.SN, &device.Model, &device.FirmwareArm, &device.FirmwareEsp, &device.FirmwareDSP, &device.FirmwareBMS, &device.MainVersion)
	if err != nil {
		return 0, fmt.Errorf("get device by sn: %w", err)
	}

	var taskName, taskType, deviceModel string
	var fwID *int64
	var pkgID *int64
	var targetVersion string
	items := make([]model.UpgradePackageItem, 0)

	if packageID != nil && *packageID > 0 {
		// 事务内查询升级包（避免 TOCTOU 竞态）
		var pkg model.UpgradePackage
		err = tx.QueryRow(ctx, `
			SELECT id, model, main_version, COALESCE(changelog,''), is_force, status,
			       COALESCE(created_by,0), created_at, updated_at
			FROM upgrade_packages WHERE id = $1 AND status = 1
		`, *packageID).Scan(&pkg.ID, &pkg.Model, &pkg.MainVersion, &pkg.Changelog, &pkg.IsForce,
			&pkg.Status, &pkg.CreatedBy, &pkg.CreatedAt, &pkg.UpdatedAt)
		if err != nil {
			return 0, fmt.Errorf("upgrade package not found")
		}
		pkgItemRows, pkgErr := tx.Query(ctx, `
			SELECT upi.id, upi.package_id, upi.firmware_id, upi.target_chip, upi.firmware_version,
			       COALESCE(f.file_url,''), COALESCE(f.file_size,0), COALESCE(f.file_md5,''), COALESCE(f.file_sha256,''),
			       COALESCE(f.security_version,0), COALESCE(f.release_signature,''),
		       ARRAY(SELECT h.hardware_version FROM firmware_hardware_versions h WHERE h.firmware_id = f.id ORDER BY h.hardware_version)
			FROM upgrade_package_items upi
			JOIN firmware_versions f ON upi.firmware_id = f.id
			WHERE upi.package_id = $1
			ORDER BY upi.target_chip
		`, *packageID)
		if pkgErr == nil {
			for pkgItemRows.Next() {
				var item model.UpgradePackageItem
				if scanErr := pkgItemRows.Scan(&item.ID, &item.PackageID, &item.FirmwareID, &item.TargetChip,
					&item.FirmwareVersion, &item.FileURL, &item.FileSize, &item.FileMD5, &item.FileSHA256,
					&item.SecurityVersion, &item.ReleaseSignature, &item.HardwareVersions); scanErr == nil {
					pkg.Items = append(pkg.Items, item)
				}
			}
			pkgItemRows.Close()
		}
		taskName = fmt.Sprintf("升级到 %s", pkg.MainVersion)
		taskType = model.TaskTypePackage
		deviceModel = pkg.Model
		pkgID = &pkg.ID
		targetVersion = pkg.MainVersion
		items = pkg.Items
	} else if firmwareID > 0 {
		// 事务内查询固件（避免 TOCTOU 竞态）
		var fw model.Firmware
		err = tx.QueryRow(ctx, `
			SELECT id, model, version, file_url, COALESCE(file_size,0), COALESCE(file_md5,''),
			       COALESCE(file_sha256,''), COALESCE(security_version,0), COALESCE(release_signature,''), COALESCE(changelog,''), is_force, COALESCE(uploaded_by,0), status, created_at,
			       COALESCE(target_chip,''), COALESCE(main_version,'')
			FROM firmware_versions WHERE id = $1
		`, firmwareID).Scan(&fw.ID, &fw.Model, &fw.Version, &fw.FileURL, &fw.FileSize,
			&fw.FileMD5, &fw.FileSHA256, &fw.SecurityVersion, &fw.ReleaseSignature, &fw.Changelog, &fw.IsForce, &fw.UploadedBy,
			&fw.Status, &fw.CreatedAt, &fw.TargetChip, &fw.MainVersion)
		if err != nil {
			return 0, fmt.Errorf("firmware not found")
		}
		taskName = fmt.Sprintf("升级到 %s", fw.Version)
		taskType = model.TaskTypeSingle
		deviceModel = device.Model
		fwID = &fw.ID
		targetVersion = fw.Version
		items = []model.UpgradePackageItem{{
			FirmwareID:       fw.ID,
			TargetChip:       fw.TargetChip,
			FirmwareVersion:  fw.Version,
			SecurityVersion:  fw.SecurityVersion,
			ReleaseSignature: fw.ReleaseSignature,
		}}
	} else {
		return 0, fmt.Errorf("firmware_id or package_id required")
	}

	triggeredBy := userID
	totalDevices := 1
	task := &model.UpgradeTask{
		Name:          taskName,
		TaskType:      taskType,
		FirmwareID:    fwID,
		PackageID:     pkgID,
		Model:         deviceModel,
		TargetVersion: targetVersion,
		Status:        model.TaskStatusRunning,
		ExecuteMode:   model.ExecuteModeImmediate,
		TotalDevices:  totalDevices,
		Source:        model.OTASourceApp,
		TriggeredBy:   &triggeredBy,
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO upgrade_tasks (name, task_type, firmware_id, package_id, model, target_version,
		    status, execute_mode, scheduled_at, rollout_percent, total_devices, created_by,
		    source, triggered_by, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING id, created_at, updated_at
	`, task.Name, task.TaskType, task.FirmwareID, task.PackageID, task.Model, task.TargetVersion,
		task.Status, task.ExecuteMode, task.ScheduledAt, task.RolloutPercent, task.TotalDevices, task.CreatedBy,
		task.Source, task.TriggeredBy, task.Notes).
		Scan(&task.ID, &task.CreatedAt, &task.UpdatedAt)
	if err != nil {
		return 0, fmt.Errorf("insert upgrade task: %w", err)
	}

	chipVersions := map[string]string{
		"arm": device.FirmwareArm,
		"esp": device.FirmwareEsp,
		"dsp": device.FirmwareDSP,
		"bms": device.FirmwareBMS,
	}

	for _, item := range items {
		currentVer := chipVersions[item.TargetChip]
		// 不再比较版本，总是创建升级记录

		var firmwareIDVal int64
		if item.FirmwareID > 0 {
			firmwareIDVal = item.FirmwareID
		} else if fwID != nil {
			firmwareIDVal = *fwID
		}
		if firmwareIDVal == 0 {
			continue
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO device_upgrades (device_sn, firmware_id, firmware_version, target_chip,
			    old_version, status, progress, error_message, retry_count, pushed_by,
			    upgrade_package_id, task_id, source, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW(), NOW())
			ON CONFLICT (task_id, device_sn, target_chip) WHERE task_id IS NOT NULL
			DO UPDATE SET
			    status = EXCLUDED.status,
			    task_id = EXCLUDED.task_id,
			    old_version = EXCLUDED.old_version,
			    firmware_version = EXCLUDED.firmware_version,
			    source = EXCLUDED.source,
			    progress = 0,
			    error_message = '',
			    started_at = NULL,
			    completed_at = NULL,
			    updated_at = NOW()
		`, sn, firmwareIDVal, item.FirmwareVersion, item.TargetChip, currentVer,
			model.UpgradeStatusPending, 0, "", 0, userID, pkgID, task.ID, model.OTASourceApp)
		if err != nil {
			return 0, fmt.Errorf("insert device upgrade: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit transaction: %w", err)
	}
	return task.ID, nil
}

// CreateTaskFromLocalOTA 本地 OTA 完成后记录任务并更新设备版本
func (r *OTARepository) CreateTaskFromLocalOTA(ctx context.Context, userID int64, sn, targetChip, newVersion, mainVersion string, firmwareIDs ...int64) (int64, error) {
	column, ok := otaTargetVersionColumn(targetChip)
	if !ok {
		return 0, &OTAEligibilityError{"firmware_incompatible"}
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	d, err := queryDeviceInfoForOTA(ctx, tx, sn, true)
	if err != nil {
		return 0, err
	}
	var f model.Firmware
	if len(firmwareIDs) > 0 && firmwareIDs[0] > 0 {
		err = scanFirmware(tx.QueryRow(ctx, `SELECT `+firmwareSelectCols("f")+` FROM firmware_versions f WHERE f.id=$1 FOR SHARE`, firmwareIDs[0]), &f)
	} else {
		err = scanFirmware(tx.QueryRow(ctx, `SELECT `+firmwareSelectCols("f")+` FROM firmware_versions f WHERE `+firmwareModelSQL("f", "$1")+` AND f.target_chip=$2 AND f.version=$3 AND f.release_status='published' AND f.status=1 ORDER BY f.published_at DESC NULLS LAST,f.id DESC LIMIT 1 FOR SHARE`, d.Model, targetChip, newVersion), &f)
	}
	if err != nil {
		return 0, err
	}
	if f.TargetChip != targetChip || f.Version != newVersion {
		return 0, &OTAEligibilityError{"firmware_incompatible"}
	}
	if _, err = validateFirmwareForDevice(ctx, tx, sn, &f, true); err != nil {
		return 0, err
	}
	old := map[string]string{"arm": d.FirmwareArm, "esp": d.FirmwareEsp, "dsp": d.FirmwareDSP, "bms": d.FirmwareBMS}[targetChip]
	var taskID int64
	err = tx.QueryRow(ctx, `INSERT INTO upgrade_tasks(name,task_type,firmware_id,model,target_version,status,execute_mode,total_devices,success_count,created_by,source,triggered_by,completed_at)
 VALUES($1,'single',$2,$3,$4,'completed','immediate',1,1,$5,'local',$5,NOW()) RETURNING id`, "本地升级 "+targetChip+" "+newVersion, f.ID, d.Model, newVersion, userID).Scan(&taskID)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO device_upgrades(device_sn,firmware_id,firmware_version,target_chip,old_version,status,progress,stage_progress,overall_progress,pushed_by,task_id,source,completed_at)
 VALUES($1,$2,$3,$4,$5,'success',100,100,100,$6,$7,'local',NOW())`, sn, f.ID, newVersion, targetChip, old, userID, taskID)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE devices SET %s=$2,updated_at=NOW() WHERE sn=$1`, column), sn, newVersion)
	if err != nil {
		return 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return taskID, nil
}

// GetUpgradeTask 获取升级任务详情
func (r *OTARepository) GetUpgradeTask(ctx context.Context, id int64) (*model.UpgradeTask, error) {
	var t model.UpgradeTask
	err := r.db.QueryRow(ctx, `
		SELECT id, COALESCE(name,''), task_type, firmware_id, package_id, model,
		       COALESCE(target_version,''), status, execute_mode, scheduled_at,
		       rollout_percent, total_devices, success_count, failed_count,
		       created_by, COALESCE(source,'admin'), triggered_by, COALESCE(notes,''),
		       created_at, executed_at, completed_at, updated_at
		FROM upgrade_tasks WHERE id = $1
	`, id).Scan(&t.ID, &t.Name, &t.TaskType, &t.FirmwareID, &t.PackageID, &t.Model,
		&t.TargetVersion, &t.Status, &t.ExecuteMode, &t.ScheduledAt,
		&t.RolloutPercent, &t.TotalDevices, &t.SuccessCount, &t.FailedCount,
		&t.CreatedBy, &t.Source, &t.TriggeredBy, &t.Notes,
		&t.CreatedAt, &t.ExecutedAt, &t.CompletedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListUpgradeTasks 升级任务列表（分页+状态筛选）
func (r *OTARepository) ListUpgradeTasks(ctx context.Context, page, pageSize int, statusFilter string) ([]model.UpgradeTask, int, error) {
	var total int
	countQuery := "SELECT COUNT(*) FROM upgrade_tasks"
	query := `
		SELECT id, COALESCE(name,''), task_type, firmware_id, package_id, model,
		       COALESCE(target_version,''), status, execute_mode, scheduled_at,
		       rollout_percent, total_devices, success_count, failed_count,
		       created_by, COALESCE(source,'admin'), triggered_by, COALESCE(notes,''),
		       created_at, executed_at, completed_at, updated_at
		FROM upgrade_tasks
	`
	args := []interface{}{}
	if statusFilter != "" {
		if statusFilter == "active" {
			// "active" 表示进行中的任务（排除已完成、已取消）
			countQuery += " WHERE status NOT IN ('completed','cancelled')"
			query += " WHERE status NOT IN ('completed','cancelled')"
		} else {
			countQuery += " WHERE status = $1"
			query += " WHERE status = $1"
			args = append(args, statusFilter)
		}
	}
	r.db.QueryRow(ctx, countQuery, args...).Scan(&total)

	query += " ORDER BY created_at DESC"
	offset := (page - 1) * pageSize
	query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, pageSize, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	result := make([]model.UpgradeTask, 0)
	for rows.Next() {
		var t model.UpgradeTask
		if err := rows.Scan(&t.ID, &t.Name, &t.TaskType, &t.FirmwareID, &t.PackageID, &t.Model,
			&t.TargetVersion, &t.Status, &t.ExecuteMode, &t.ScheduledAt,
			&t.RolloutPercent, &t.TotalDevices, &t.SuccessCount, &t.FailedCount,
			&t.CreatedBy, &t.Source, &t.TriggeredBy, &t.Notes,
			&t.CreatedAt, &t.ExecutedAt, &t.CompletedAt, &t.UpdatedAt); err != nil {
			continue
		}
		result = append(result, t)
	}
	return result, total, nil
}

// UpdateUpgradeTaskStatus 更新任务状态
func (r *OTARepository) UpdateUpgradeTaskStatus(ctx context.Context, id int64, status string) error {
	var executedAt, completedAt *time.Time
	now := timezone.NowUTC()

	if status == "running" {
		// 只有 executed_at 为 NULL 时才设置
		executedAt = &now
	}
	if status == "completed" || status == "partial_success" || status == "failed" || status == "cancelled" {
		completedAt = &now
	}

	// 使用 COALESCE 保留已有值：若新值为 NULL 则保持原值
	_, err := r.db.Exec(ctx, `
		UPDATE upgrade_tasks SET
		    status = $2,
		    executed_at = CASE WHEN $3::timestamp IS NOT NULL AND executed_at IS NULL THEN $3::timestamp ELSE executed_at END,
		    completed_at = CASE WHEN $4::timestamp IS NOT NULL AND completed_at IS NULL THEN $4::timestamp ELSE completed_at END,
		    updated_at = NOW()
		WHERE id = $1
	`, id, status, executedAt, completedAt)
	return err
}

// MarkTimedOutUpgradeTasks 批量收口超时的升级任务：将处于非终态（pending/running）
// 且 updated_at 超过 timeout 无任何更新的任务置为 failed，追加失败原因备注，
// 并同步将这些任务下仍未终态的设备升级记录置为 failed。
// 尚有从未下发的 pending 记录时继续等待；首次在线下发会刷新任务的超时起点。
// 已终态任务不受影响，重复调用幂等。返回被收口的任务数量。
func (r *OTARepository) MarkTimedOutUpgradeTasks(ctx context.Context, timeout time.Duration, reason string) (int64, error) {
	minutes := int(timeout.Minutes())
	if minutes < 1 {
		minutes = 1
	}
	rows, err := r.db.Query(ctx, `
		UPDATE upgrade_tasks task SET
		    status = 'failed',
		    -- $2 需显式 cast：CONCAT_WS 为 variadic "any" 签名，unknown 参数
		    -- 无法被推断类型（SQLSTATE 42P18），导致超时收口持续失败。
		    notes = CONCAT_WS(E'\n', NULLIF(notes, ''), $2::text),
		    completed_at = COALESCE(completed_at, NOW()),
		    updated_at = NOW()
		WHERE status IN ('pending', 'running')
		  AND updated_at < NOW() - make_interval(mins => $1)
		  AND NOT EXISTS (
		      SELECT 1 FROM device_upgrades du
		      WHERE du.task_id = task.id AND du.status = 'pending' AND du.last_dispatched_at IS NULL
		  )
		RETURNING id
	`, minutes, reason)
	if err != nil {
		return 0, fmt.Errorf("mark timed-out upgrade tasks: %w", err)
	}
	var taskIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan timed-out task id: %w", err)
		}
		taskIDs = append(taskIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate timed-out task ids: %w", err)
	}

	if len(taskIDs) > 0 {
		if _, err := r.db.Exec(ctx, `
			UPDATE device_upgrades SET
			    status = 'failed',
			    error_message = $2,
			    updated_at = NOW()
			WHERE task_id = ANY($1)
			  AND status IN ('pending', 'downloading', 'upgrading')
		`, taskIDs, reason); err != nil {
			return int64(len(taskIDs)), fmt.Errorf("mark device upgrades timed out: %w", err)
		}
	}
	return int64(len(taskIDs)), nil
}

// UpdateUpgradeTaskCounts 更新任务统计
func (r *OTARepository) UpdateUpgradeTaskCounts(ctx context.Context, taskID int64) error {
	_, err := r.db.Exec(ctx, `
		UPDATE upgrade_tasks SET
		    success_count = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'success'),
		    failed_count = (SELECT COUNT(*) FROM device_upgrades WHERE task_id = $1 AND status = 'failed'),
		    updated_at = NOW()
		WHERE id = $1
	`, taskID)
	return err
}

// DeleteUpgradeTask 删除升级任务
func (r *OTARepository) DeleteUpgradeTask(ctx context.Context, id int64) error {
	_, err := r.db.Exec(ctx, "DELETE FROM upgrade_tasks WHERE id = $1", id)
	return err
}

// ListUpgradeDevicesByTaskID 获取任务下的设备升级详情
func (r *OTARepository) ListUpgradeDevicesByTaskID(ctx context.Context, taskID int64) ([]model.DeviceUpgrade, error) {
	rows, err := r.db.Query(ctx, `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(dev.firmware_arm,'') AS current_arm_version,
		       COALESCE(dev.firmware_esp,'') AS current_esp_version,
		       COALESCE(dev.firmware_dsp,'') AS current_dsp_version,
		       COALESCE(dev.firmware_bms,'') AS current_bms_version
		FROM device_upgrades du
		LEFT JOIN devices dev ON du.device_sn = dev.sn
		WHERE du.task_id = $1
		ORDER BY du.device_sn, du.target_chip
	`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&du.CurrentArmVersion, &du.CurrentEspVersion, &du.CurrentDspVersion, &du.CurrentBmsVersion); err != nil {
			continue
		}
		result = append(result, du)
	}
	return result, nil
}

// UpsertDeviceUpgradeWithTask 带 task_id 的 UPSERT
func (r *OTARepository) UpsertDeviceUpgradeWithTask(ctx context.Context, du *model.DeviceUpgrade) error {
	return r.db.QueryRow(ctx, `
		INSERT INTO device_upgrades (device_sn, firmware_id, firmware_version, target_chip,
		    old_version, status, progress, error_message, retry_count, pushed_by, upgrade_package_id, task_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW(), NOW())
		ON CONFLICT (task_id, device_sn, target_chip) WHERE task_id IS NOT NULL DO UPDATE SET
		    status = CASE
		        WHEN device_upgrades.status = 'success' THEN device_upgrades.status
		        WHEN $6 = 'pending' AND device_upgrades.status = 'failed' THEN 'pending'
		        ELSE $6
		    END,
		    firmware_version = $3,
		    old_version = CASE WHEN device_upgrades.old_version = '' THEN $5 ELSE device_upgrades.old_version END,
		    progress = $7,
		    error_message = CASE WHEN $6 = 'failed' THEN $8 ELSE device_upgrades.error_message END,
		    retry_count = CASE WHEN $6 = 'pending' AND device_upgrades.status = 'failed'
		                  THEN device_upgrades.retry_count + 1 ELSE device_upgrades.retry_count END,
		    last_dispatched_at = CASE WHEN $6 = 'pending' AND device_upgrades.status = 'failed'
		                  THEN NULL ELSE device_upgrades.last_dispatched_at END,
		    pushed_by = COALESCE($10, device_upgrades.pushed_by),
		    task_id = COALESCE($12, device_upgrades.task_id),
		    started_at = CASE WHEN $6 IN ('downloading','upgrading') AND device_upgrades.started_at IS NULL
		                THEN NOW() ELSE device_upgrades.started_at END,
		    completed_at = CASE WHEN $6 IN ('success','failed') THEN NOW() ELSE device_upgrades.completed_at END,
		    updated_at = NOW()
		RETURNING id, created_at, updated_at, retry_count
	`, du.DeviceSN, du.FirmwareID, du.FirmwareVersion, du.TargetChip,
		du.OldVersion, du.Status, du.Progress, du.ErrorMessage, du.RetryCount, du.PushedBy, du.UpgradePackageID, du.TaskID).
		Scan(&du.ID, &du.CreatedAt, &du.UpdatedAt, &du.RetryCount)
}

// RetryFailedUpgradesByTask 重试任务下失败的升级
func (r *OTARepository) RetryFailedUpgradesByTask(ctx context.Context, taskID int64) error {
	if err := r.validateRetryCandidates(ctx, 0, nil, taskID); err != nil {
		return err
	}
	_, err := r.db.Exec(ctx, `
		UPDATE device_upgrades SET
		    status = 'pending',
		    progress = 0,
		    stage = '', stage_progress = NULL, overall_progress = NULL,
		    error_message = '',
		    retry_count = retry_count + 1,
		    started_at = NULL,
		    completed_at = NULL,
		    last_dispatched_at = NULL,
		    updated_at = NOW()
		WHERE task_id = $1 AND status = 'failed'
	`, taskID)
	return err
}

// CancelUpgradesByTask 取消任务下的全部未终态升级。
// 只取消 pending 会留下 downloading/upgrading 的孤儿记录：设备队列判定
// （pendingDeliveryCondition）会把任何同设备进行中的记录视为占用，导致用户在
// 取消任务后新建的升级一直停在「待执行」，直到 20 分钟记录超时收口。
func (r *OTARepository) CancelUpgradesByTask(ctx context.Context, taskID int64) error {
	_, err := r.db.Exec(ctx, `
		UPDATE device_upgrades SET status = 'cancelled', completed_at = NOW(), updated_at = NOW()
		WHERE task_id = $1 AND status IN ('pending', 'downloading', 'upgrading')
	`, taskID)
	return err
}

// GetTaskStats 获取任务统计
func (r *OTARepository) GetTaskStats(ctx context.Context, tz string) (pending, running, todayCompleted, failed int, err error) {
	todayStr := timezone.TodayInTimezone(tz)
	todayStart, _ := timezone.DateRangeInTimezone(todayStr, tz)

	err = r.db.QueryRow(ctx, `
		SELECT
		    COUNT(*) FILTER (WHERE status IN ('pending','scheduled')),
		    COUNT(*) FILTER (WHERE status = 'running'),
		    COUNT(*) FILTER (WHERE status IN ('completed','partial_success') AND completed_at >= $1),
		    COUNT(*) FILTER (WHERE status = 'failed')
		FROM upgrade_tasks
	`, todayStart).Scan(&pending, &running, &todayCompleted, &failed)
	return
}

// ReportLocalOTAResult 本地OTA完成后，更新设备固件版本并记录升级历史
func (r *OTARepository) ReportLocalOTAResult(ctx context.Context, sn string, targetChip string, newVersion string, mainVersion string) error {
	return &OTAEligibilityError{"verification_pending"}
}

func (r *OTARepository) GetDevicesByFirmwareVersion(ctx context.Context, deviceModel string, targetChip string, firmwareVersion string) ([]DeviceInfo, error) {
	colMap := map[string]string{
		"arm": "firmware_arm", "esp": "firmware_esp",
		"dsp": "firmware_dsp", "bms": "firmware_bms",
	}
	col, ok := colMap[targetChip]
	if !ok {
		return nil, fmt.Errorf("invalid target_chip: %s", targetChip)
	}

	query := fmt.Sprintf(`
		SELECT sn, COALESCE(model,''), COALESCE(firmware_arm,''), COALESCE(firmware_esp,''),
		       COALESCE(firmware_dsp,''), COALESCE(firmware_bms,''), COALESCE(main_version,''), COALESCE(hardware_version,'')
		FROM devices
		WHERE model = ANY($1::text[]) AND %s = $2 AND deleted_at IS NULL
		ORDER BY sn
	`, col)

	rows, err := r.db.Query(ctx, query, otarelease.DeviceModels(deviceModel, targetChip), firmwareVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]DeviceInfo, 0)
	for rows.Next() {
		var d DeviceInfo
		if err := rows.Scan(&d.SN, &d.Model, &d.FirmwareArm, &d.FirmwareEsp,
			&d.FirmwareDSP, &d.FirmwareBMS, &d.MainVersion, &d.HardwareVersion); err != nil {
			continue
		}
		result = append(result, d)
	}
	return result, nil
}

// GetDevicesByUpgradePackage 按升级包查询已安装/正在安装该升级包的设备
func (r *OTARepository) GetDevicesByUpgradePackage(ctx context.Context, packageID int64, status string) ([]model.DeviceUpgrade, error) {
	query := `
		SELECT du.id, du.device_sn, du.firmware_id, du.firmware_version, COALESCE(du.target_chip,''),
		       COALESCE(du.old_version,''), du.status, COALESCE(du.stage,''), du.stage_progress, du.overall_progress, COALESCE(du.progress,0), COALESCE(du.error_message,''),
		       COALESCE(du.retry_count,0), du.pushed_by, du.started_at, du.completed_at, du.created_at, du.updated_at,
		       COALESCE(du.upgrade_package_id, 0)
		FROM device_upgrades du
		WHERE du.upgrade_package_id = $1
	`
	args := []interface{}{packageID}
	if status != "" {
		query += " AND du.status = $2"
		args = append(args, status)
	}
	query += " ORDER BY du.device_sn, du.target_chip"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]model.DeviceUpgrade, 0)
	for rows.Next() {
		var du model.DeviceUpgrade
		var pkgID int64
		if err := rows.Scan(&du.ID, &du.DeviceSN, &du.FirmwareID, &du.FirmwareVersion, &du.TargetChip,
			&du.OldVersion, &du.Status, &du.Stage, &du.StageProgress, &du.OverallProgress, &du.Progress, &du.ErrorMessage,
			&du.RetryCount, &du.PushedBy, &du.StartedAt, &du.CompletedAt, &du.CreatedAt, &du.UpdatedAt,
			&pkgID); err != nil {
			continue
		}
		du.UpgradePackageID = &pkgID
		result = append(result, du)
	}
	return result, nil
}

// PublishPackage 更新升级包发布状态
func (r *OTARepository) PublishPackage(ctx context.Context, packageID int64, isPublished bool, rolloutType string, rolloutTargets string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE upgrade_packages
		SET is_published = $1, rollout_type = $2, rollout_targets = $3, updated_at = NOW()
		WHERE id = $4
	`, isPublished, rolloutType, rolloutTargets, packageID)
	return err
}

// GetDeviceSNsByModel 查询指定型号的所有设备SN
func (r *OTARepository) GetDeviceSNsByModel(ctx context.Context, deviceModel string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT sn FROM devices WHERE model = $1 AND deleted_at IS NULL ORDER BY sn
	`, deviceModel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sns := make([]string, 0)
	for rows.Next() {
		var sn string
		if err := rows.Scan(&sn); err != nil {
			continue
		}
		sns = append(sns, sn)
	}
	return sns, nil
}

// upgradePackageUpdatableColumns 允许通过 UpdateUpgradePackage 更新的列白名单。
// 列名会拼入 SQL（value 走参数），必须拒绝非白名单 key，防止未来调用方把
// 用户派生的 key 传入演变成 SQL 注入。
var upgradePackageUpdatableColumns = map[string]struct{}{
	"user_version":   {},
	"user_changelog": {},
	"changelog":      {},
	"is_force":       {},
}

// UpdateUpgradePackage 更新升级包字段
func (r *OTARepository) UpdateUpgradePackage(ctx context.Context, id int64, updates map[string]interface{}) error {
	if len(updates) == 0 {
		return nil
	}

	setClauses := []string{}
	args := []interface{}{}
	argIdx := 1

	for col, val := range updates {
		if _, ok := upgradePackageUpdatableColumns[col]; !ok {
			return fmt.Errorf("unsupported upgrade_packages column: %s", col)
		}
		setClauses = append(setClauses, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, val)
		argIdx++
	}

	setClauses = append(setClauses, fmt.Sprintf("updated_at = $%d", argIdx))
	args = append(args, timezone.NowUTC())
	argIdx++

	args = append(args, id)

	query := fmt.Sprintf("UPDATE upgrade_packages SET %s WHERE id = $%d",
		strings.Join(setClauses, ", "), argIdx)

	_, err := r.db.Exec(ctx, query, args...)
	return err
}
