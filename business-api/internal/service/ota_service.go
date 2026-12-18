package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
	"inv-api-server/internal/repository"
	"inv-api-server/pkg/logger"
	"inv-api-server/pkg/timezone"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

var (
	ErrInvalidTaskRollout       = errors.New("升级任务灰度比例必须为 1 至 100 的整数")
	ErrEmptyTaskRollout         = errors.New("当前灰度比例未选中任何设备，未创建任务")
	ErrDeviceAlreadyAtTarget    = errors.New("设备已是目标版本，无需重复升级")
	ErrUpgradeAlreadyInProgress = errors.New("设备已有进行中的升级任务")
)

type OTAService struct {
	firmwareValidator otaFirmwareValidator
	repo              *repository.OTARepository
	rdb               *redis.Client
	db                *pgxpool.Pool
	jpushService      *JPushService
	deviceServer      string
	internalKey       string
	uploadDir         string         // 固件上传存储目录
	serverURL         string         // 外部访问地址，用于构造ESP32下载URL
	downloadURL       string         // 固件下载域（环境变量默认值），可被运行时域名配置动态覆盖
	appDownloadURL    string         // App 安装包下载域（APP_DOWNLOAD_URL），仅用于手机端版本下载 URL；为空回退 downloadURL
	cfgSvc            *ConfigService // 运行时配置服务（域名配置动态覆盖），可空
	httpClient        *http.Client
	concurrency       int
	taskTimeout       time.Duration // 升级任务超时阈值，pending/running 任务超过该时长无更新自动置为 failed；<=0 表示禁用

	dataPermission *DataPermission // 数据权限：普通用户按可见设备 SN 过滤
}

func NewOTAService(repo *repository.OTARepository, rdb *redis.Client, deviceServer string, internalKey string, uploadDir string, serverURL string, downloadURL string, appDownloadURL string, db *pgxpool.Pool, jpushService *JPushService) *OTAService {
	if uploadDir == "" {
		uploadDir = "/data/firmware"
	}
	svc := &OTAService{
		repo:           repo,
		rdb:            rdb,
		db:             db,
		jpushService:   jpushService,
		deviceServer:   deviceServer,
		internalKey:    internalKey,
		uploadDir:      uploadDir,
		serverURL:      serverURL,
		downloadURL:    downloadURL,
		appDownloadURL: appDownloadURL,
		httpClient:     &http.Client{Timeout: 30 * time.Second},
		concurrency:    10,
		taskTimeout:    DefaultOTATaskTimeoutMinutes * time.Minute,
	}
	if db != nil {
		svc.dataPermission = NewDataPermission(db)
	}
	return svc
}

type CreateFirmwareReq struct {
	BoardCodes       []string
	HardwareVersions []string
	Model            string
	TargetChip       string
	Version          string
	FileURL          string
	FileSize         int64
	FileMD5          string
	FileSHA256       string
	SecurityVersion  uint32
	ReleaseSignature string
	Changelog        string
	IsForce          bool
	UploadedBy       int64
}

// CreateFirmware 落库固件（默认 draft，不再生成 main_version）
func (s *OTAService) CreateFirmware(ctx context.Context, req *CreateFirmwareReq) (*model.Firmware, error) {
	if err := ValidateFirmwareRequest(req); err != nil {
		return nil, err
	}
	if len(req.HardwareVersions) > 0 {
		versions, err := model.NormalizeHardwareVersions(req.HardwareVersions)
		if err != nil {
			return nil, err
		}
		req.HardwareVersions = versions
	}

	fw := &model.Firmware{
		BoardCodes:       req.BoardCodes,
		HardwareVersions: req.HardwareVersions,
		Model:            req.Model,
		TargetChip:       req.TargetChip,
		Version:          req.Version,
		FileURL:          req.FileURL,
		FileSize:         req.FileSize,
		FileMD5:          req.FileMD5,
		FileSHA256:       req.FileSHA256,
		SecurityVersion:  req.SecurityVersion,
		ReleaseSignature: req.ReleaseSignature,
		Changelog:        req.Changelog,
		IsForce:          req.IsForce,
		UploadedBy:       req.UploadedBy,
	}
	if err := s.repo.CreateFirmware(ctx, fw); err != nil {
		return nil, err
	}
	return fw, nil
}

var (
	firmwareTokenPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	firmwareVersionPattern = regexp.MustCompile(`^[A-Za-z0-9._+\-]{1,31}$`)
	firmwareSHA256Pattern  = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
	firmwareMD5Pattern     = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)
)

func verifyFirmwareReleaseSignature(req *CreateFirmwareReq) bool {
	m := otarelease.Manifest{Target: req.TargetChip, Version: req.Version, Size: req.FileSize,
		SHA256: req.FileSHA256, SecurityVersion: req.SecurityVersion}
	return m.Verify(otarelease.PublicKey(), req.ReleaseSignature)
}

// ValidateFirmwareRequest applies the same integrity and addressing rules to
// multipart uploads and JSON-created external firmware records.
func ValidateFirmwareRequest(req *CreateFirmwareReq) error {
	if req == nil {
		return fmt.Errorf("固件参数不能为空")
	}
	req.Model = strings.TrimSpace(req.Model)
	req.TargetChip = strings.ToLower(strings.TrimSpace(req.TargetChip))
	req.Version = strings.TrimSpace(req.Version)
	req.FileURL = strings.TrimSpace(req.FileURL)
	req.FileSHA256 = strings.ToLower(strings.TrimSpace(req.FileSHA256))
	req.FileMD5 = strings.ToLower(strings.TrimSpace(req.FileMD5))
	req.ReleaseSignature = strings.TrimSpace(req.ReleaseSignature)
	if req.Model == otarelease.UnifiedScope && (!otarelease.UnifiedPanel(req.TargetChip, req.Version) ||
		len(req.HardwareVersions) != 0 || len(req.BoardCodes) != 0 || !strings.HasPrefix(req.FileURL, "/firmware/") || !strings.HasSuffix(strings.ToLower(req.FileURL), ".bin")) {
		return fmt.Errorf("视源机型通用固件仅支持 ESP 面板统一版应用 BIN（版本须为 x.y.z-modbus-unified），不能指定单机型硬件范围")
	}
	if (req.TargetChip == "dsp" && otarelease.CVTESuffix(req.Model) != "") || strings.Contains(strings.ToLower(req.Version), "-cvte") {
		if !otarelease.CVTEMatches(req.Model, req.TargetChip, req.Version) || !strings.HasSuffix(strings.ToLower(req.FileURL), ".bin") ||
			req.FileSize < 768 || req.FileSize > otarelease.MaxCVTEBytes || req.FileSize%256 != 0 || !strings.HasPrefix(req.FileURL, "/firmware/") {
			return fmt.Errorf("CVTE 主控须上传对应机型的 DSP 原厂 BIN，并填写匹配的目标版本")
		}
	}
	if !firmwareTokenPattern.MatchString(req.Model) || !firmwareVersionPattern.MatchString(req.Version) {
		return fmt.Errorf("型号或版本号格式无效")
	}
	validChip := req.TargetChip == "arm" || req.TargetChip == "esp" || req.TargetChip == "dsp" || req.TargetChip == "bms"
	if !validChip {
		return fmt.Errorf("目标芯片必须是 arm、esp、dsp 或 bms")
	}
	if req.FileSize <= 0 {
		return fmt.Errorf("固件文件大小必须大于 0")
	}
	if req.FileSize > int64(^uint32(0)) {
		return fmt.Errorf("固件文件大小超出签名协议范围")
	}
	if !firmwareSHA256Pattern.MatchString(req.FileSHA256) {
		return fmt.Errorf("固件 SHA-256 必须是 64 位十六进制字符串")
	}
	if req.FileMD5 != "" && !firmwareMD5Pattern.MatchString(req.FileMD5) {
		return fmt.Errorf("固件 MD5 必须是 32 位十六进制字符串")
	}
	if !(strings.HasPrefix(req.FileURL, "/firmware/") || strings.HasPrefix(req.FileURL, "https://")) {
		return fmt.Errorf("固件地址必须是 /firmware/ 路径或 HTTPS URL")
	}
	// 前缀合法不代表设备能用：设备端 http_parser（STRICT）遇到空格或非 ASCII 字节会
	// 直接拒绝整条下载 URL（OTA 0% + "HTTP client init failed"）。JSON 方式创建的记录
	// 只受上面的前缀约束，故在此补上字符集检查，让脏地址在创建时就 400 而不是等推送时炸。
	if c, bad := deviceURLUnsafeByte(req.FileURL); bad {
		return fmt.Errorf("固件地址含空格或非 ASCII 字节（%q），设备端无法解析", string([]byte{c}))
	}
	// 允许未签名草稿。面板在显式发布时自动签名，随上传提交的签名必须先验签。
	if req.SecurityVersion > 0 || req.ReleaseSignature != "" {
		if !verifyFirmwareReleaseSignature(req) {
			return fmt.Errorf("固件 Ed25519 发布签名或安全版本无效")
		}
	}
	return nil
}

func (s *OTAService) ListFirmware(ctx context.Context, model string) ([]model.Firmware, error) {
	list, err := s.repo.ListFirmware(ctx, model)
	for i := range list {
		list[i].SignatureState = panelSignatureState(&list[i])
	}
	return list, err
}

func panelSignatureState(f *model.Firmware) string {
	if !otarelease.Required(f.TargetChip, f.Version) {
		return ""
	}
	if f.SecurityVersion == 0 && f.ReleaseSignature == "" {
		if f.ReleaseStatus == model.FirmwareReleasePublished {
			return "missing"
		}
		return "pending"
	}
	m := otarelease.Manifest{Target: f.TargetChip, Version: f.Version, Size: f.FileSize,
		SHA256: f.FileSHA256, SecurityVersion: f.SecurityVersion}
	if m.Signable() && m.Verify(otarelease.PublicKey(), f.ReleaseSignature) {
		return "verified"
	}
	return "invalid"
}

func (s *OTAService) GetFirmware(ctx context.Context, id int64) (*model.Firmware, error) {
	return s.repo.GetFirmware(ctx, id)
}

func (s *OTAService) DeleteFirmware(ctx context.Context, id int64) error {
	return s.repo.DeleteFirmware(ctx, id)
}

type PushUpgradeReq struct {
	FirmwareID int64
	DeviceSNs  []string
	PushedBy   int64
	Immediate  bool   // true=立即执行升级, false=仅通知
	TaskID     *int64 // 可选：已有任务ID，未传则自动创建 source='admin' 的任务
}

// PushUpgrade 管理员推送升级到设备（支持批量）
// 替代原 CreateTask + DispatchTask + NotifyDevices
func (s *OTAService) PushUpgrade(ctx context.Context, req *PushUpgradeReq) error {
	if err := s.validateFirmwareTargets(ctx, req.FirmwareID, req.DeviceSNs); err != nil {
		return err
	}
	// 1. 一次性查询固件信息
	fw, err := s.repo.GetFirmware(ctx, req.FirmwareID)
	if err != nil || fw == nil {
		return fmt.Errorf("固件不存在")
	}

	// 2. 构造下载URL
	downloadURL := s.downloadURLFor(fw.FileURL)

	// 2.5 如果调用方未传 taskID，自动创建一个 source='admin' 的 upgrade_task
	taskID := req.TaskID
	if taskID == nil {
		createdBy := req.PushedBy
		status := model.TaskStatusPending
		if req.Immediate {
			// The command is sent below in the same request. Without this the
			// parent task stays pending, and the durable delivery retry (which
			// only selects running tasks) can never recover an offline device.
			status = model.TaskStatusRunning
		}
		task := &model.UpgradeTask{
			Name:          fmt.Sprintf("管理员推送升级 %s", fw.Version),
			TaskType:      model.TaskTypeSingle,
			FirmwareID:    &fw.ID,
			Model:         fw.Model,
			TargetVersion: fw.Version,
			Status:        status,
			ExecuteMode:   model.ExecuteModeImmediate,
			TotalDevices:  len(req.DeviceSNs),
			CreatedBy:     &createdBy,
			Source:        model.OTASourceAdmin,
		}
		if err := s.repo.CreateUpgradeTask(ctx, task); err != nil {
			return fmt.Errorf("创建升级任务失败: %w", err)
		}
		taskID = &task.ID
		logger.Info("Auto-created admin upgrade task",
			zap.Int64("task_id", task.ID),
			zap.Int64("firmware_id", req.FirmwareID))
	}

	// 3. 对每个设备 UPSERT device_upgrades 记录并发送命令
	sem := make(chan struct{}, s.concurrency)
	var wg sync.WaitGroup

	for _, sn := range req.DeviceSNs {
		wg.Add(1)
		go func(deviceSN string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			// 查询设备当前固件版本作为 old_version（只记录目标芯片的版本）
			device, err := s.repo.GetDeviceBySN(ctx, deviceSN)
			oldVersion := ""
			if err == nil && device != nil {
				switch fw.TargetChip {
				case "arm":
					oldVersion = device.FirmwareArm
				case "esp":
					oldVersion = device.FirmwareEsp
				case "dsp":
					oldVersion = device.FirmwareDSP
				case "bms":
					oldVersion = device.FirmwareBMS
				default:
					oldVersion = device.VersionSummary()
				}
			}

			// UPSERT 升级记录（带 task_id）
			du := &model.DeviceUpgrade{
				DeviceSN:        deviceSN,
				FirmwareID:      fw.ID,
				FirmwareVersion: fw.Version,
				TargetChip:      fw.TargetChip,
				OldVersion:      oldVersion,
				Status:          "pending",
				PushedBy:        &req.PushedBy,
				TaskID:          taskID,
				Source:          model.OTASourceAdmin,
			}
			if err := s.repo.UpsertDeviceUpgradeWithTask(ctx, du); err != nil {
				logger.Error("UpsertDeviceUpgradeWithTask failed",
					zap.String("sn", deviceSN), zap.Error(err))
				return
			}

			// 根据 immediate 参数决定立即升级还是仅通知
			if req.Immediate {
				s.SendUpgradeCommand(ctx, du, fw, downloadURL)
			}
		}(sn)
	}

	wg.Wait()

	logger.Info("OTA upgrade pushed",
		zap.Int64("firmware_id", req.FirmwareID),
		zap.Int("devices", len(req.DeviceSNs)),
		zap.Bool("immediate", req.Immediate))
	return nil
}

// SendUpgradeCommand 发送MQTT升级命令到设备
func (s *OTAService) SendUpgradeCommand(ctx context.Context, du *model.DeviceUpgrade, _ *model.Firmware, _ string) {
	current, device, compatibilityErr := s.validateFirmwareForDevice(ctx, du.DeviceSN, du.FirmwareID)
	if compatibilityErr != nil {
		logger.Warn("OTA compatibility rejected before dispatch", zap.String("sn", du.DeviceSN), zap.Error(compatibilityErr))
		if s.markUpgradeFailedBeforeDispatch(ctx, du, compatibilityErr) {
			s.dispatchHeadPending(ctx, du.DeviceSN)
		}
		return
	}
	if device != nil && !device.IsOnline {
		logger.Info("OTA delivery deferred: device offline",
			zap.String("sn", du.DeviceSN), zap.Int64("upgrade_id", du.ID))
		return // Keep the durable pending record until the device reconnects.
	}
	if s.repo != nil {
		if err := s.repo.ValidateUpgradeSnapshot(ctx, du.ID, du.DeviceSN, du.FirmwareID); err != nil {
			s.markUpgradeFailedBeforeDispatch(ctx, du, err)
			return
		}
	}
	fw := current
	downloadURL := s.BuildDownloadURL(fw.FileURL)
	// 下发前先校验地址：设备端解析不了时它只会回报一句 "HTTP client init failed"
	// （进度 0%、无 trace），云端无从定位。拦在这里，原因进日志与升级记录。
	if err := ValidateDeviceDownloadURL(downloadURL); err != nil {
		logger.Error("OTA download URL rejected before dispatch",
			zap.String("sn", du.DeviceSN),
			zap.String("target", fw.TargetChip),
			zap.String("version", fw.Version),
			zap.String("url", downloadURL),
			zap.Error(err))
		s.markUpgradeFailedBeforeDispatch(ctx, du, err)
		return
	}

	if s.repo != nil {
		claimed, err := s.repo.ClaimUpgradeDelivery(ctx, du.ID, du.DeviceSN, du.RetryCount)
		if err != nil {
			logger.Error("claim OTA delivery failed", zap.String("sn", du.DeviceSN), zap.Error(err))
		}
		if err != nil || !claimed {
			return
		}
	}

	cmdBody := map[string]interface{}{
		"v":       1,
		"t":       time.Now().Unix(),
		"command": "start",
		"action":  "start",
		// A manual retry is a new device execution; redelivery of that attempt
		// keeps its token so the device's replay protection remains effective.
		"task_id":          model.OTACommandTaskID(du.ID, du.RetryCount),
		"target":           fw.TargetChip,
		"url":              downloadURL,
		"version":          fw.Version,
		"file_md5":         fw.FileMD5,
		"sha256":           fw.FileSHA256,
		"size":             fw.FileSize,
		"security_version": fw.SecurityVersion,
		"signature":        fw.ReleaseSignature,
		"timeout":          300,
		"upgrade_id":       du.ID,
		// The database retries with fresh eligibility checks; avoid replaying a
		// cached Redis command after cancellation or firmware withdrawal.
		"queue_if_offline": false,
	}
	body, err := json.Marshal(cmdBody)
	if err != nil {
		logger.Error("marshal OTA command failed",
			zap.String("sn", du.DeviceSN), zap.Error(err))
		return
	}

	url := fmt.Sprintf("%s/api/v1/device/%s/command", s.deviceServer, du.DeviceSN)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		logger.Error("create OTA request failed",
			zap.String("sn", du.DeviceSN), zap.Error(err))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if s.internalKey != "" {
		req.Header.Set("X-Internal-Key", s.internalKey)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		logger.Error("OTA dispatch failed",
			zap.String("sn", du.DeviceSN), zap.Error(err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest {
		respBody, _ := io.ReadAll(resp.Body)
		logger.Error("device server error",
			zap.String("sn", du.DeviceSN),
			zap.Int("status", resp.StatusCode),
			zap.String("body", string(respBody)))
		return
	}

	logger.Info("OTA command sent to device",
		zap.String("sn", du.DeviceSN),
		zap.String("target", fw.TargetChip),
		zap.String("version", fw.Version),
		zap.String("url", downloadURL))
}

// markUpgradeFailedBeforeDispatch 把"地址非法、命令根本没发出去"如实写回升级记录。
// 不写的话记录会一直停在 pending，重推/对账还会继续推一条设备必然拒绝的命令；
// 写进去的 message 就是管理后台「错误信息」列看到的那句话。
func (s *OTAService) markUpgradeFailedBeforeDispatch(ctx context.Context, du *model.DeviceUpgrade, cause error) bool {
	if s.repo == nil || du == nil || du.ID <= 0 {
		return false
	}
	msg := fmt.Sprintf("升级检查未通过，命令未下发：%v", cause)
	if err := s.repo.UpdateUpgradeStatusByID(ctx, du.ID, "failed", 0, msg); err != nil {
		logger.Error("mark upgrade failed (invalid download URL) failed",
			zap.Int64("upgrade_id", du.ID), zap.Error(err))
		return false
	}
	if du.TaskID != nil && *du.TaskID > 0 {
		// 与设备回报 failed 走同一条收尾：重算任务计数，全部终态时把任务置为
		// partial_success/completed，否则页面上任务会一直停在"进行中"。
		go func(taskID int64) {
			if err := s.syncUpgradeTaskStatus(context.Background(), taskID); err != nil {
				logger.Error("sync task status after URL rejection failed",
					zap.Int64("task_id", taskID), zap.Error(err))
			}
		}(*du.TaskID)
	}
	return true
}

// CheckPendingUpgrade 设备CheckUpdate时调用
func (s *OTAService) CheckPendingUpgrade(ctx context.Context, sn string) (*model.DeviceUpgrade, *model.Firmware, error) {
	du, _, err := s.repo.GetPendingUpgradeForDevice(ctx, sn)
	if err != nil {
		return nil, nil, err
	}
	fw, _, err := s.repo.ValidateFirmwareForDevice(ctx, sn, du.FirmwareID)
	if err != nil {
		return nil, nil, err
	}
	return du, fw, nil
}

// UpdateDeviceUpgradeStatus 设备上报OTA状态时调用
func (s *OTAService) UpdateDeviceUpgradeStatus(ctx context.Context, deviceSN string, status string, progress int, message string) (int64, error) {
	rows, err := s.repo.UpdateUpgradeStatus(ctx, deviceSN, status, progress, message)
	if err != nil {
		return 0, err
	}

	// 更新关联任务的统计
	if status == "downloading" || status == "upgrading" || status == "success" || status == "failed" {
		go func() {
			bgCtx := context.Background()
			du, _ := s.repo.GetLatestTaskDevice(bgCtx, deviceSN)
			if du != nil && du.TaskID != nil && *du.TaskID > 0 {
				task, _ := s.repo.GetUpgradeTask(bgCtx, *du.TaskID)
				if task == nil {
					return
				}

				// 设备开始升级时，自动将 pending/scheduled 任务转为 running
				if task.Status == "pending" || task.Status == "scheduled" || task.Status == "draft" {
					s.repo.UpdateUpgradeTaskStatus(bgCtx, *du.TaskID, "running")
					task.Status = "running"
				}

				// 设备升级完成时，更新任务统计并检查任务是否全部完成
				if status == "success" || status == "failed" {
					s.syncUpgradeTaskStatus(bgCtx, *du.TaskID)
					if du.UpgradePackageID == nil || *du.UpgradePackageID == 0 {
						s.dispatchHeadPending(bgCtx, deviceSN)
					}
				}
			}
		}()
	}

	// 单芯片升级成功时，自动触发同升级包中下一个芯片
	if status == "success" {
		go func() {
			bgCtx := context.Background()
			// 查找该设备最近的升级包升级记录
			du, _ := s.repo.GetLatestTaskDevice(bgCtx, deviceSN)
			if du != nil && du.UpgradePackageID != nil && *du.UpgradePackageID > 0 {
				s.OnChipUpgradeComplete(bgCtx, deviceSN, *du.UpgradePackageID)
			}
		}()
	}

	return rows, nil
}

// ReconcileDeviceUpgradeStatus closes an exact upgrade row after the device
// reboots and reports its installed firmware, then synchronously closes the
// parent task so the App cannot remain stuck in "running".
func (s *OTAService) ReconcileDeviceUpgradeStatus(ctx context.Context, upgradeID int64, status string, progress int, message string) error {
	taskID, err := s.repo.ReconcileUpgradeStatusByID(ctx, upgradeID, status, progress, message)
	if err != nil {
		return err
	}
	if taskID > 0 {
		return s.syncUpgradeTaskStatus(ctx, taskID)
	}
	return nil
}

func (s *OTAService) syncUpgradeTaskStatus(ctx context.Context, taskID int64) error {
	if err := s.repo.UpdateUpgradeTaskCounts(ctx, taskID); err != nil {
		return err
	}
	devices, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		return nil
	}
	terminalStatus := upgradeTaskTerminalStatus(devices)
	if terminalStatus == "" {
		return nil
	}
	return s.repo.UpdateUpgradeTaskStatus(ctx, taskID, terminalStatus)
}

func upgradeTaskTerminalStatus(devices []model.DeviceUpgrade) string {
	if len(devices) == 0 {
		return ""
	}
	hasFailure := false
	for _, d := range devices {
		if d.Status == "pending" || d.Status == "downloading" || d.Status == "upgrading" {
			return ""
		}
		if d.Status == "failed" {
			hasFailure = true
		}
	}
	if hasFailure {
		return "partial_success"
	}
	return "completed"
}

// RetryUpgrade 重试失败的升级
func (s *OTAService) RetryUpgrade(ctx context.Context, firmwareID int64, deviceSNs []string) error {
	if err := s.validateFirmwareTargets(ctx, firmwareID, deviceSNs); err != nil {
		return err
	}
	fw, err := s.repo.GetFirmware(ctx, firmwareID)
	if err != nil || fw == nil {
		return fmt.Errorf("固件不存在")
	}

	if err := s.repo.RetryFailedUpgrades(ctx, firmwareID, deviceSNs); err != nil {
		return err
	}

	// 重新发送升级命令
	downloadURL := s.downloadURLFor(fw.FileURL)

	for _, sn := range deviceSNs {
		du, err := s.repo.GetDeviceUpgrade(ctx, sn, firmwareID)
		if err != nil || du == nil || du.Status != "pending" {
			continue
		}
		go s.SendUpgradeCommand(context.Background(), du, fw, downloadURL)
	}

	return nil
}

// GetUpgradeDashboard 获取升级管理面板数据
func (s *OTAService) GetUpgradeDashboard(ctx context.Context, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	return s.repo.ListUpgradesByFirmware(ctx, page, pageSize)
}

// GetFirmwareUpgradeDetails 获取指定固件的升级详情列表
func (s *OTAService) GetFirmwareUpgradeDetails(ctx context.Context, firmwareID int64) ([]model.DeviceUpgrade, error) {
	return s.repo.ListUpgradesByFirmwareID(ctx, firmwareID)
}

// GetDeviceUpgradeHistory 获取设备升级历史
func (s *OTAService) GetDeviceUpgradeHistory(ctx context.Context, sn string, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	return s.repo.GetDeviceUpgradeHistory(ctx, sn, page, pageSize)
}

// CancelUpgrade 取消待执行的升级
func (s *OTAService) CancelUpgrade(ctx context.Context, deviceSN string, firmwareID int64) error {
	return s.repo.CancelUpgrade(ctx, deviceSN, firmwareID)
}

// DeleteUpgradesByFirmwareID 删除指定固件的所有升级记录
func (s *OTAService) DeleteUpgradesByFirmwareID(ctx context.Context, firmwareID int64) error {
	return s.repo.DeleteUpgradesByFirmwareID(ctx, firmwareID)
}

// GetDeviceBySN 获取设备信息
func (s *OTAService) GetDeviceBySN(ctx context.Context, sn string) (*repository.DeviceInfo, error) {
	return s.repo.GetDeviceBySN(ctx, sn)
}

// CheckDeviceOwnership 检查设备是否属于指定用户
func (s *OTAService) CheckDeviceOwnership(ctx context.Context, sn string, userID int64) (bool, error) {
	return s.repo.CheckDeviceOwnership(ctx, sn, userID)
}

func (s *OTAService) CheckDevicePermission(ctx context.Context, actor model.ActorContext, permissionCode, sn string) (bool, error) {
	if !actor.Valid() {
		return false, nil
	}
	return s.repo.CheckDevicePermission(ctx, actor, permissionCode, sn)
}

// DevicePackageUpgradeInfo 设备在某升级包下的各芯片升级详情
type DevicePackageUpgradeInfo struct {
	DeviceSN        string              `json:"device_sn"`
	DeviceModel     string              `json:"device_model"`
	MainVersion     string              `json:"main_version"`
	PackageID       int64               `json:"package_id"`
	PackageVersion  string              `json:"package_version"`
	Chips           []ChipUpgradeDetail `json:"chips"`
	OverallStatus   string              `json:"overall_status"` // idle/pending/upgrading/success/failed/partial
	OverallProgress int                 `json:"overall_progress"`
}

// ChipUpgradeDetail 单个芯片的升级详情
type ChipUpgradeDetail struct {
	Chip           string `json:"chip"`
	CurrentVersion string `json:"current_version"`
	TargetVersion  string `json:"target_version"`
	Status         string `json:"status"` // pending/downloading/upgrading/success/failed/cancelled
	Progress       int    `json:"progress"`
	ErrorMessage   string `json:"error_message,omitempty"`
}

// GetDevicePackageUpgradeInfo 获取设备在指定升级包下的各芯片升级进度
func (s *OTAService) GetDevicePackageUpgradeInfo(ctx context.Context, sn string, packageID int64) (*DevicePackageUpgradeInfo, error) {
	// 1. 获取设备信息
	device, err := s.repo.GetDeviceBySN(ctx, sn)
	if err != nil || device == nil {
		return nil, fmt.Errorf("设备不存在")
	}

	// 2. 获取升级包信息
	pkg, err := s.repo.GetUpgradePackage(ctx, packageID)
	if err != nil || pkg == nil {
		return nil, fmt.Errorf("升级包不存在")
	}

	// 3. 获取该设备在该升级包下的所有升级记录
	upgrades, err := s.repo.GetUpgradeBySNAndPackage(ctx, sn, packageID)
	if err != nil {
		return nil, fmt.Errorf("查询升级记录失败: %w", err)
	}

	// 4. 构造各芯片当前版本 map
	chipCurrentVersions := device.ChipVersions()

	// 5. 构造升级记录 map（按芯片）
	upgradeMap := map[string]*model.DeviceUpgrade{}
	for i := range upgrades {
		upgradeMap[upgrades[i].TargetChip] = &upgrades[i]
	}

	// 6. 遍历升级包中的芯片项，组装详情
	var chips []ChipUpgradeDetail
	totalProgress := 0
	chipCount := 0
	allSuccess := true
	anyFailed := false
	anyInProgress := false

	for _, item := range pkg.Items {
		currentVer := chipCurrentVersions[item.TargetChip]
		detail := ChipUpgradeDetail{
			Chip:           item.TargetChip,
			CurrentVersion: currentVer,
			TargetVersion:  item.FirmwareVersion,
			Status:         "success", // 默认已完成（版本一致时）
			Progress:       100,
		}

		if du, ok := upgradeMap[item.TargetChip]; ok {
			detail.Status = du.Status
			detail.Progress = du.Progress
			if du.ErrorMessage != "" {
				detail.ErrorMessage = du.ErrorMessage
			}
		}

		totalProgress += detail.Progress
		chipCount++

		switch detail.Status {
		case "success":
			// ok
		case "failed":
			allSuccess = false
			anyFailed = true
		case "pending", "downloading", "upgrading":
			allSuccess = false
			anyInProgress = true
		default:
			allSuccess = false
		}

		chips = append(chips, detail)
	}

	// 7. 计算整体状态和进度
	overallStatus := "idle"
	overallProgress := 0
	if chipCount > 0 {
		overallProgress = totalProgress / chipCount
	}
	if chipCount == 0 {
		overallStatus = "idle"
	} else if allSuccess {
		overallStatus = "success"
	} else if anyFailed && !anyInProgress {
		overallStatus = "failed"
	} else if anyFailed && anyInProgress {
		overallStatus = "partial"
	} else if anyInProgress {
		overallStatus = "upgrading"
	} else {
		overallStatus = "pending"
	}

	return &DevicePackageUpgradeInfo{
		DeviceSN:        sn,
		DeviceModel:     device.Model,
		MainVersion:     device.MainVersion,
		PackageID:       packageID,
		PackageVersion:  pkg.MainVersion,
		Chips:           chips,
		OverallStatus:   overallStatus,
		OverallProgress: overallProgress,
	}, nil
}

// GetLatestFirmware 获取指定型号的最新固件
func (s *OTAService) GetLatestFirmware(ctx context.Context, deviceModel string, targetChip string) (*model.Firmware, error) {
	return s.repo.GetLatestFirmware(ctx, "", deviceModel, targetChip)
}

// GetLatestFirmwareForDevice 获取设备在发布范围内的最新固件
func (s *OTAService) GetLatestFirmwareForDevice(ctx context.Context, sn, deviceModel, targetChip string) (*model.Firmware, error) {
	return s.repo.GetLatestFirmware(ctx, sn, deviceModel, targetChip)
}

// GetLatestTaskDevice 兼容旧接口
func (s *OTAService) GetLatestTaskDevice(ctx context.Context, sn string) (*model.DeviceUpgrade, error) {
	return s.repo.GetLatestTaskDevice(ctx, sn)
}

// DeviceTaskOTAStatus 是设备在一个升级任务中的聚合状态。
// package 任务可能包含多个芯片记录，只有全部成功时才返回 success。
type DeviceTaskOTAStatus struct {
	DeviceSN        string                `json:"device_sn"`
	TaskID          int64                 `json:"task_id"`
	Status          string                `json:"status"`
	Progress        int                   `json:"progress"`
	Stage           string                `json:"stage"`
	TargetChip      string                `json:"target_chip"`
	StageProgress   *int                  `json:"stage_progress,omitempty"`
	OverallProgress *int                  `json:"overall_progress,omitempty"`
	ErrorMessage    string                `json:"error_message"`
	Items           []model.DeviceUpgrade `json:"items"`
}

// GetTaskDeviceStatus 获取设备在指定升级任务中的聚合状态，供任务详情页精确轮询。
func (s *OTAService) GetTaskDeviceStatus(ctx context.Context, sn string, taskID int64) (*DeviceTaskOTAStatus, error) {
	items, err := s.repo.ListDeviceUpgradesBySNAndTaskID(ctx, sn, taskID)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, pgx.ErrNoRows
	}
	return aggregateDeviceTaskOTAStatus(sn, taskID, items), nil
}

func aggregateDeviceTaskOTAStatus(sn string, taskID int64, items []model.DeviceUpgrade) *DeviceTaskOTAStatus {
	if len(items) == 0 {
		return nil
	}

	progressTotal := 0
	allSucceeded := true
	anySucceeded := false
	anyDownloading := false
	anyUpgrading := false
	anyFailed := false
	anyCancelled := false
	errorMessage := ""
	var active *model.DeviceUpgrade
	hasOverall := false

	for i := range items {
		item := items[i]
		if active == nil || (active.Status != "upgrading" && active.Status != "downloading" &&
			(item.Status == "upgrading" || item.Status == "downloading")) ||
			(active.Status != "upgrading" && active.Status != "downloading" && active.Status != "pending" && item.Status == "pending") {
			active = &items[i]
		}
		progress := item.Progress
		if item.OverallProgress != nil {
			progress = *item.OverallProgress
			hasOverall = true
		}
		if progress < 0 {
			progress = 0
		} else if progress > 100 {
			progress = 100
		}
		progressTotal += progress

		switch item.Status {
		case model.UpgradeStatusSuccess:
			anySucceeded = true
		case model.UpgradeStatusFailed:
			allSucceeded = false
			anyFailed = true
			if errorMessage == "" {
				errorMessage = item.ErrorMessage
			}
		case model.UpgradeStatusCancelled:
			allSucceeded = false
			anyCancelled = true
			if errorMessage == "" {
				errorMessage = item.ErrorMessage
			}
		case model.UpgradeStatusDownloading:
			allSucceeded = false
			anyDownloading = true
		case model.UpgradeStatusUpgrading:
			allSucceeded = false
			anyUpgrading = true
		default:
			allSucceeded = false
		}
	}

	status := model.UpgradeStatusPending
	switch {
	case anyFailed:
		status = model.UpgradeStatusFailed
	case anyCancelled:
		status = model.UpgradeStatusCancelled
	case allSucceeded:
		status = model.UpgradeStatusSuccess
	case anyDownloading:
		status = model.UpgradeStatusDownloading
	case anyUpgrading || anySucceeded:
		status = model.UpgradeStatusUpgrading
	}

	result := &DeviceTaskOTAStatus{
		DeviceSN:     sn,
		TaskID:       taskID,
		Status:       status,
		Progress:     progressTotal / len(items),
		ErrorMessage: errorMessage,
		Items:        items,
	}
	result.Stage = active.Stage
	result.TargetChip = active.TargetChip
	result.StageProgress = active.StageProgress
	if hasOverall {
		result.OverallProgress = &result.Progress
	}
	return result
}

// GetDeviceOTAHistory 兼容旧接口
func (s *OTAService) GetDeviceOTAHistory(ctx context.Context, sn string, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	return s.repo.GetDeviceUpgradeHistory(ctx, sn, page, pageSize)
}

// GetAllOTAHistory 全设备升级历史：系统管理员查看全部；普通用户按数据权限取可见设备 SN 后过滤查询。
func (s *OTAService) GetAllOTAHistory(ctx context.Context, userID int64, isSystemAdmin bool, page, pageSize int) ([]model.DeviceUpgrade, int, error) {
	if isSystemAdmin {
		history, total, err := s.repo.GetAllUpgradeHistory(ctx, nil, page, pageSize)
		if err != nil {
			return nil, 0, fmt.Errorf("query all upgrade history: %w", err)
		}
		return history, total, nil
	}

	if s.dataPermission == nil {
		return nil, 0, fmt.Errorf("data permission not initialized")
	}
	sns, err := s.dataPermission.GetAllowedDeviceSNs(ctx, userID)
	if err != nil {
		return nil, 0, fmt.Errorf("get allowed device sns: %w", err)
	}
	if len(sns) == 0 {
		return []model.DeviceUpgrade{}, 0, nil
	}

	history, total, err := s.repo.GetAllUpgradeHistory(ctx, sns, page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("query upgrade history: %w", err)
	}
	return history, total, nil
}

// ========== App版本管理 ==========

var installationIDPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{16,128}$")

// A stable threshold in [1,100] keeps existing installations in the cohort as
// the percentage grows. Clients without an identifier see public releases only.
func appRolloutThreshold(installationID string) int {
	if !installationIDPattern.MatchString(installationID) {
		return 100
	}
	digest := sha256.Sum256([]byte(installationID))
	return 1 + int(binary.BigEndian.Uint32(digest[:4])%100)
}

func (s *OTAService) CheckAppUpdate(ctx context.Context, platform string, currentVersionCode int, installationID string) (*model.AppVersion, bool, error) {
	latest, err := s.repo.GetAppVersionForRollout(ctx, platform, appRolloutThreshold(installationID))
	if err != nil {
		return nil, false, err
	}
	return latest, latest.VersionCode > currentVersionCode, nil
}

func (s *OTAService) GetLatestAppVersion(ctx context.Context, platform string) (*model.AppVersion, error) {
	return s.repo.GetLatestAppVersion(ctx, platform)
}

// CreateAppVersion 创建App版本
func (s *OTAService) CreateAppVersion(ctx context.Context, v *model.AppVersion) error {
	return s.repo.CreateAppVersion(ctx, v)
}

// ListAppVersions 列出App版本
func (s *OTAService) ListAppVersions(ctx context.Context, platform string) ([]model.AppVersion, error) {
	return s.repo.ListAppVersions(ctx, platform)
}

// DeleteAppVersion 删除App版本
func (s *OTAService) DeleteAppVersion(ctx context.Context, id int64) error {
	return s.repo.DeleteAppVersion(ctx, id)
}

// UpdateAppVersionRollout 更新灰度比例
func (s *OTAService) UpdateAppVersionRollout(ctx context.Context, id int64, percentage int) error {
	return s.repo.UpdateAppVersionRollout(ctx, id, percentage)
}

// RollbackAppVersion 回滚App版本
func (s *OTAService) RollbackAppVersion(ctx context.Context, id int64) error {
	return s.repo.RollbackAppVersion(ctx, id)
}

// RestoreAppVersion 恢复已回滚的App版本
func (s *OTAService) RestoreAppVersion(ctx context.Context, id int64, percentage int) error {
	return s.repo.RestoreAppVersion(ctx, id, percentage)
}

// ========== 升级包管理 ==========

type CreatePackageReq struct {
	Model          string
	FirmwareIDs    []int64
	Changelog      string
	IsForce        bool
	UserVersion    string
	UserChangelog  string
	RolloutType    string
	RolloutTargets string
	IsPublished    bool
	CreatedBy      int64
}

// CreateUpgradePackage 创建升级包，返回创建后的包（含自动生成的主版本号与落库 ID）。
func (s *OTAService) CreateUpgradePackage(ctx context.Context, req *CreatePackageReq) (*model.UpgradePackage, error) {
	if len(req.FirmwareIDs) == 0 {
		return nil, fmt.Errorf("请至少选择一个固件")
	}

	// 查询所有固件并校验
	chipSeen := map[string]bool{}
	var items []model.UpgradePackageItem
	for _, fwID := range req.FirmwareIDs {
		fw, err := s.repo.GetFirmware(ctx, fwID)
		if err != nil || fw == nil {
			return nil, fmt.Errorf("固件 %d 不存在", fwID)
		}
		if chipSeen[fw.TargetChip] {
			return nil, fmt.Errorf("同一芯片 %s 不能选择多个固件", fw.TargetChip)
		}
		chipSeen[fw.TargetChip] = true
		items = append(items, model.UpgradePackageItem{
			FirmwareID:      fw.ID,
			TargetChip:      fw.TargetChip,
			FirmwareVersion: fw.Version,
		})
	}

	// 生成主版本号
	mainVersion, err := s.generateMainVersion(ctx, req.Model)
	if err != nil {
		return nil, fmt.Errorf("生成主版本号失败: %w", err)
	}

	// 自动生成 user_version: 从 mainVersion (如 V1.0.0.20260703) 提取 (如 V1.0.0)
	userVersion := req.UserVersion
	if userVersion == "" {
		re := regexp.MustCompile(`^(V\d+\.\d+\.\d+)\.\d{8}$`)
		matches := re.FindStringSubmatch(mainVersion)
		if len(matches) == 2 {
			userVersion = matches[1]
		} else {
			userVersion = mainVersion
		}
	}

	// 自动生成 user_changelog: 如果为空，从各固件的 changelog 汇总
	userChangelog := req.UserChangelog
	if userChangelog == "" && req.Changelog != "" {
		userChangelog = req.Changelog
	} else if userChangelog == "" {
		var changelogs []string
		for _, item := range items {
			fw, _ := s.repo.GetFirmware(ctx, item.FirmwareID)
			if fw != nil && fw.Changelog != "" {
				changelogs = append(changelogs, fmt.Sprintf("[%s] %s", strings.ToUpper(fw.TargetChip), fw.Changelog))
			}
		}
		if len(changelogs) > 0 {
			userChangelog = strings.Join(changelogs, "\n")
		} else {
			userChangelog = fmt.Sprintf("型号 %s 固件升级", req.Model)
		}
	}

	pkg := &model.UpgradePackage{
		Model:          req.Model,
		MainVersion:    mainVersion,
		Changelog:      req.Changelog,
		IsForce:        req.IsForce,
		UserVersion:    userVersion,
		UserChangelog:  userChangelog,
		RolloutType:    req.RolloutType,
		RolloutTargets: req.RolloutTargets,
		IsPublished:    req.IsPublished,
		CreatedBy:      req.CreatedBy,
		Items:          items,
	}
	if err := s.repo.CreateUpgradePackage(ctx, pkg); err != nil {
		return nil, err
	}
	return pkg, nil
}

// ListUpgradePackages 升级包列表
func (s *OTAService) ListUpgradePackages(ctx context.Context, modelFilter string) ([]model.UpgradePackage, error) {
	return s.repo.ListUpgradePackages(ctx, modelFilter)
}

// GetUpgradePackage 升级包详情
func (s *OTAService) GetUpgradePackage(ctx context.Context, id int64) (*model.UpgradePackage, error) {
	return s.repo.GetUpgradePackage(ctx, id)
}

// DeleteUpgradePackage 删除升级包
func (s *OTAService) DeleteUpgradePackage(ctx context.Context, id int64) error {
	return s.repo.DeleteUpgradePackage(ctx, id)
}

// UpdateUpgradePackage 更新升级包（用户可见信息）
func (s *OTAService) UpdateUpgradePackage(ctx context.Context, id int64, userVersion, userChangelog, changelog *string, isForce *bool) error {
	// 先查询升级包是否存在
	pkg, err := s.repo.GetUpgradePackage(ctx, id)
	if err != nil || pkg == nil {
		return fmt.Errorf("升级包不存在")
	}

	updates := map[string]interface{}{}
	if userVersion != nil {
		updates["user_version"] = *userVersion
	}
	if userChangelog != nil {
		updates["user_changelog"] = *userChangelog
	}
	if changelog != nil {
		updates["changelog"] = *changelog
	}
	if isForce != nil {
		updates["is_force"] = *isForce
	}

	if len(updates) == 0 {
		return nil
	}

	return s.repo.UpdateUpgradePackage(ctx, id, updates)
}

type PublishPackageReq struct {
	IsPublished    bool   `json:"is_published"`
	RolloutType    string `json:"rollout_type"`    // 'all' | 'model' | 'user' | 'device'
	RolloutTargets string `json:"rollout_targets"` // JSON string or comma-separated
	AutoPush       bool   `json:"auto_push"`       // 是否立即推送
	RolloutPercent int    `json:"rollout_percent"` // 灰度百分比
}

// PublishPackage 发布升级包：更新发布状态，可选自动推送
func (s *OTAService) PublishPackage(ctx context.Context, packageID int64, req PublishPackageReq) error {
	// 1. 校验升级包存在且 status=1
	pkg, err := s.repo.GetUpgradePackage(ctx, packageID)
	if err != nil || pkg == nil {
		return fmt.Errorf("升级包不存在")
	}

	// 1.5 校验用户可见信息是否完整
	if req.IsPublished {
		if pkg.UserVersion == "" {
			return fmt.Errorf("请先编辑升级包的用户版本号再发布")
		}
		if pkg.UserChangelog == "" {
			return fmt.Errorf("请先编辑升级包的用户更新说明再发布")
		}
	}

	// 2. 更新发布状态
	if err := s.repo.PublishPackage(ctx, packageID, req.IsPublished, req.RolloutType, req.RolloutTargets); err != nil {
		return fmt.Errorf("更新发布状态失败: %w", err)
	}

	// 3. 如果 AutoPush=true 且已发布，使用确定性灰度推送
	if req.AutoPush && req.IsPublished {
		if err := s.publishUpgradeToDevices(ctx, pkg, req.RolloutPercent); err != nil {
			return fmt.Errorf("自动推送失败: %w", err)
		}
	}

	// 4. 发布成功后推送通知
	if req.IsPublished && s.jpushService != nil {
		go s.pushOtaNotification(pkg, req)
	}

	return nil
}

// pushOtaNotification 根据 rollout_type 推送 OTA 可用通知
func (s *OTAService) pushOtaNotification(pkg *model.UpgradePackage, req PublishPackageReq) {
	ctx := context.Background()
	title := "固件更新可用"
	content := fmt.Sprintf("%s %s: %s", pkg.Model, pkg.UserVersion, pkg.UserChangelog)

	var userIDs []int64
	switch req.RolloutType {
	case "all":
		if req.RolloutPercent >= 100 || req.RolloutPercent <= 0 {
			s.jpushService.SendBroadcastAsync(ctx, title, content, map[string]string{
				"notify_type": "ota_available",
			})
			return
		}
		// 灰度：查询所有用户再按比例选取
		ids, err := s.GetAllUserIDs(ctx)
		if err != nil || len(ids) == 0 {
			logger.Error("failed to get all users for OTA push", zap.Error(err))
			return
		}
		userIDs = ids
	case "model":
		ids, err := s.getUserIDsByModel(ctx, pkg.Model)
		if err != nil || len(ids) == 0 {
			logger.Error("failed to get users for model", zap.String("model", pkg.Model), zap.Error(err))
			return
		}
		userIDs = ids
	case "device":
		sns := strings.Split(req.RolloutTargets, ",")
		ids, err := s.getUserIDsByDeviceSNs(ctx, sns)
		if err != nil || len(ids) == 0 {
			logger.Error("failed to get users for devices", zap.Error(err))
			return
		}
		userIDs = ids
	case "user":
		for _, idStr := range strings.Split(req.RolloutTargets, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64); err == nil {
				userIDs = append(userIDs, id)
			}
		}
	}

	// 灰度百分比过滤
	if req.RolloutPercent > 0 && req.RolloutPercent < 100 {
		userIDs = SelectByRollout(userIDs, pkg.ID, req.RolloutPercent)
	}
	if len(userIDs) > 0 {
		s.jpushService.SendNotificationAsync(ctx, userIDs, "ota_available", "", title, content)
	}
}

func (s *OTAService) getUserIDsByModel(ctx context.Context, model string) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT user_id FROM devices WHERE model=$1 AND user_id>0 AND deleted_at IS NULL`, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *OTAService) getUserIDsByDeviceSNs(ctx context.Context, sns []string) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT user_id FROM devices WHERE sn=ANY($1) AND user_id>0 AND deleted_at IS NULL`, sns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// parseRolloutTargets 解析 RolloutTargets 为 SN 列表
// 支持 JSON 数组和逗号分隔两种格式
func (s *OTAService) parseRolloutTargets(targets string) []string {
	if targets == "" {
		return nil
	}

	// 尝试 JSON 解析
	var sns []string
	if err := json.Unmarshal([]byte(targets), &sns); err == nil {
		return sns
	}

	// 回退到逗号分隔
	parts := strings.Split(targets, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		sn := strings.TrimSpace(p)
		if sn != "" {
			result = append(result, sn)
		}
	}
	return result
}

type PushPackageUpgradeReq struct {
	PackageID      int64
	DeviceSNs      []string
	PushedBy       int64
	Immediate      bool
	RolloutPercent int
}

// PushPackageUpgrade 推送升级包升级
func (s *OTAService) PushPackageUpgrade(ctx context.Context, req *PushPackageUpgradeReq) error {
	// 1. 查询升级包
	pkg, err := s.repo.GetUpgradePackage(ctx, req.PackageID)
	if err != nil || pkg == nil {
		return fmt.Errorf("升级包不存在")
	}

	// 1.5 灰度推送：确定性哈希选取设备
	deviceSNs := req.DeviceSNs
	if req.RolloutPercent > 0 && req.RolloutPercent < 100 {
		var selected []string
		for _, sn := range deviceSNs {
			if isDeviceInRollout(sn, pkg.ID, req.RolloutPercent) {
				selected = append(selected, sn)
			}
		}
		deviceSNs = selected
		logger.Info("Gray rollout (deterministic)",
			zap.Int("percent", req.RolloutPercent),
			zap.Int("total", len(req.DeviceSNs)),
			zap.Int("selected", len(deviceSNs)),
			zap.Int64("package_id", pkg.ID))
	}

	// 2. 对每个设备处理
	sem := make(chan struct{}, s.concurrency)
	var wg sync.WaitGroup

	for _, sn := range deviceSNs {
		wg.Add(1)
		go func(deviceSN string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			// 查询设备当前各芯片版本
			device, err := s.repo.GetDeviceBySN(ctx, deviceSN)
			if err != nil || device == nil {
				logger.Error("PushPackageUpgrade: device not found", zap.String("sn", deviceSN))
				return
			}

			chipVersions := map[string]string{
				"arm": device.FirmwareArm,
				"esp": device.FirmwareEsp,
				"dsp": device.FirmwareDSP,
				"bms": device.FirmwareBMS,
			}

			var firstPendingDU *model.DeviceUpgrade
			var firstPendingFW *model.Firmware

			// 3. 为每个芯片创建升级记录（不再比较版本，让用户自己决定是否升级）
			for _, item := range pkg.Items {
				currentVer := chipVersions[item.TargetChip]

				// 获取固件详情
				fw, err := s.repo.GetFirmware(ctx, item.FirmwareID)
				if err != nil || fw == nil {
					logger.Error("PushPackageUpgrade: firmware not found",
						zap.Int64("firmware_id", item.FirmwareID))
					continue
				}

				pkgID := pkg.ID
				du := &model.DeviceUpgrade{
					DeviceSN:         deviceSN,
					FirmwareID:       fw.ID,
					FirmwareVersion:  fw.Version,
					TargetChip:       fw.TargetChip,
					OldVersion:       currentVer,
					Status:           "pending",
					PushedBy:         &req.PushedBy,
					UpgradePackageID: &pkgID,
				}
				if err := s.repo.UpsertPackageUpgrade(ctx, du); err != nil {
					logger.Error("PushPackageUpgrade: UpsertPackageUpgrade failed",
						zap.String("sn", deviceSN), zap.String("chip", fw.TargetChip), zap.Error(err))
					continue
				}

				// 记录第一个待升级的芯片
				if firstPendingDU == nil {
					firstPendingDU = du
					firstPendingFW = fw
				}
			}

			// 4. 如果 immediate=true，发送第一个芯片的升级命令
			if req.Immediate && firstPendingDU != nil && firstPendingFW != nil {
				s.SendUpgradeCommand(ctx, firstPendingDU, firstPendingFW, s.BuildDownloadURL(firstPendingFW.FileURL))
			}
		}(sn)
	}

	wg.Wait()

	logger.Info("Package upgrade pushed",
		zap.Int64("package_id", req.PackageID),
		zap.Int("devices", len(req.DeviceSNs)),
		zap.Bool("immediate", req.Immediate))
	return nil
}

// RollbackPackageUpgrade 回滚升级包：对已成功升级的设备恢复到旧固件
func (s *OTAService) RollbackPackageUpgrade(ctx context.Context, packageID int64, immediate bool, pushedBy int64) error {
	// 1. 获取升级包信息
	pkg, err := s.repo.GetUpgradePackage(ctx, packageID)
	if err != nil || pkg == nil {
		return fmt.Errorf("升级包不存在")
	}

	// 2. 查询该包下所有成功升级的记录
	successUpgrades, err := s.repo.GetSuccessfulUpgradesByPackage(ctx, packageID)
	if err != nil {
		return fmt.Errorf("查询升级记录失败: %w", err)
	}
	if len(successUpgrades) == 0 {
		return fmt.Errorf("无可回滚的设备（无成功升级记录）")
	}

	// 3. 对每条记录查找旧固件并创建回滚升级记录
	sem := make(chan struct{}, s.concurrency)
	var wg sync.WaitGroup

	for _, du := range successUpgrades {
		wg.Add(1)
		go func(origDU model.DeviceUpgrade) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			if origDU.OldVersion == "" {
				logger.Warn("RollbackPackageUpgrade: no old_version recorded",
					zap.String("sn", origDU.DeviceSN), zap.String("chip", origDU.TargetChip))
				return
			}

			// 查找旧固件（按型号+版本+芯片）
			device, err := s.repo.GetDeviceInfoForOTA(ctx, origDU.DeviceSN)
			if err != nil {
				return
			}
			oldFW, err := s.repo.FindFirmwareByVersion(ctx, pkg.Model, origDU.OldVersion, origDU.TargetChip, device.HardwareVersion)
			if err != nil || oldFW == nil {
				logger.Error("RollbackPackageUpgrade: old firmware not found",
					zap.String("model", pkg.Model),
					zap.String("version", origDU.OldVersion),
					zap.String("chip", origDU.TargetChip))
				return
			}

			pkgID := pkg.ID
			rollbackDU := &model.DeviceUpgrade{
				DeviceSN:         origDU.DeviceSN,
				FirmwareID:       oldFW.ID,
				FirmwareVersion:  oldFW.Version,
				TargetChip:       oldFW.TargetChip,
				OldVersion:       origDU.FirmwareVersion, // 当前版本作为“旧版本”
				Status:           "pending",
				PushedBy:         &pushedBy,
				UpgradePackageID: &pkgID,
			}
			if err := s.repo.UpsertPackageUpgrade(ctx, rollbackDU); err != nil {
				logger.Error("RollbackPackageUpgrade: upsert failed",
					zap.String("sn", origDU.DeviceSN), zap.Error(err))
				return
			}

			// 4. 如果 immediate=true，发送升级命令
			if immediate {
				s.SendUpgradeCommand(ctx, rollbackDU, oldFW, s.BuildDownloadURL(oldFW.FileURL))
			}
		}(du)
	}

	wg.Wait()

	logger.Info("Package rollback completed",
		zap.Int64("package_id", packageID),
		zap.Int("devices", len(successUpgrades)),
		zap.Bool("immediate", immediate))
	return nil
}

// OnChipUpgradeComplete 单芯片升级完成后自动触发下一芯片
func (s *OTAService) OnChipUpgradeComplete(ctx context.Context, deviceSN string, packageID int64) {
	if packageID <= 0 {
		return
	}

	// 获取该设备在该升级包下的所有升级记录
	upgrades, err := s.repo.GetUpgradeBySNAndPackage(ctx, deviceSN, packageID)
	if err != nil || len(upgrades) == 0 {
		return
	}

	// 查找下一个 pending 的芯片
	var nextDU *model.DeviceUpgrade
	allDone := true
	for _, du := range upgrades {
		if du.Status == "pending" {
			if nextDU == nil {
				du2 := du // copy
				nextDU = &du2
			}
			allDone = false
		} else if du.Status != "success" && du.Status != "cancelled" {
			allDone = false
		}
	}

	// Legacy package tasks are read-only compatibility history. Never chain
	// another module and never synthesize/write a device main_version.
	_ = nextDU
	_ = allDone
}

// CheckPendingPackageUpgrade 设备CheckUpdate时检查升级包模式
func (s *OTAService) CheckPendingPackageUpgrade(ctx context.Context, sn string) ([]model.DeviceUpgrade, *model.UpgradePackage, error) {
	items, pkg, err := s.repo.GetPendingPackageUpgradeForDevice(ctx, sn)
	if err != nil {
		return nil, nil, err
	}
	for _, du := range items {
		if _, _, err := s.repo.ValidateFirmwareForDevice(ctx, sn, du.FirmwareID); err != nil {
			return nil, nil, err
		}
	}
	return items, pkg, nil
}

// GetPackageUpgradesByPackageID 获取升级包的所有升级记录
func (s *OTAService) GetPackageUpgradesByPackageID(ctx context.Context, packageID int64) ([]model.DeviceUpgrade, error) {
	return s.repo.GetPackageUpgradesByPackageID(ctx, packageID)
}

// generateMainVersion 生成 Va.b.c.YYYYMMDD 格式版本号
func (s *OTAService) generateMainVersion(ctx context.Context, model string) (string, error) {
	latest, _ := s.repo.GetLatestPackageVersion(ctx, model)

	now := timezone.NowUTC()
	dateStr := now.Format("20060102")

	if latest == "" {
		// 第一个版本
		return fmt.Sprintf("V1.0.0.%s", dateStr), nil
	}

	// 解析已有版本号: Va.b.c.YYYYMMDD
	re := regexp.MustCompile(`^V(\d+)\.(\d+)\.(\d+)\.(\d{8})$`)
	matches := re.FindStringSubmatch(latest)
	if len(matches) != 5 {
		// 无法解析，从 V1.0.0 开始
		return fmt.Sprintf("V1.0.0.%s", dateStr), nil
	}

	a, _ := strconv.Atoi(matches[1])
	b, _ := strconv.Atoi(matches[2])
	c, _ := strconv.Atoi(matches[3])
	latestDate := matches[4]

	if latestDate == dateStr {
		// 同一天，c+1
		c++
	} else {
		// 不同天，c 归零，b+1；如果 b >= 10 则 a+1, b 归零
		c = 0
		b++
		if b >= 10 {
			b = 0
			a++
		}
	}

	return fmt.Sprintf("V%d.%d.%d.%s", a, b, c, dateStr), nil
}

// BuildDownloadURL 构造固件下载URL（公开方法）
func (s *OTAService) BuildDownloadURL(fileURL string) string {
	return s.downloadURLFor(fileURL)
}

// BuildAppDownloadURL 构造 App 安装包下载 URL（公开方法）。
// 仅用于手机端读取「App 版本下载地址」的场景（检查更新/下载页/版本列表）；
// 设备 OTA 命令与固件 bin 一律走 BuildDownloadURL（设备对下载域的连通性
// 未经验证，且历史上有 ESA 边缘导致设备下载失败的记录）。
// APP_DOWNLOAD_URL 未配置时回退 BuildDownloadURL，行为与历史版本一致。
func (s *OTAService) BuildAppDownloadURL(fileURL string) string {
	if base := s.appDownloadBase(); base != "" && strings.HasPrefix(fileURL, "/") {
		return strings.TrimRight(base, "/") + fileURL
	}
	return s.downloadURLFor(fileURL)
}

// appDownloadBase 解析 App 安装包下载域：环境变量 APP_DOWNLOAD_URL（构造时注入）。
// 不读运行时域名配置——那个配置同时驱动设备 URL，不能混用。
func (s *OTAService) appDownloadBase() string {
	return s.appDownloadURL
}

// AttachConfigService 注入运行时配置服务：下载域可被管理后台「域名配置」
// （system_configs.domains.download_base_url）动态覆盖，无需重启或重新部署。
func (s *OTAService) AttachConfigService(cfgSvc *ConfigService) {
	s.cfgSvc = cfgSvc
}

// downloadBase 解析当前生效的下载基地址：管理后台配置 > 环境变量（构造时注入）。
func (s *OTAService) downloadBase() string {
	if s.cfgSvc != nil {
		if v := s.cfgSvc.ResolveDomainConfig(context.Background()).DownloadBaseURL; v != "" {
			return v
		}
	}
	return s.downloadURL
}

// downloadURLFor 构造固件下载 URL：优先使用生效下载域（见 downloadBase），
// 未配置时回退 serverURL；两者均未配置时返回原相对路径。
func (s *OTAService) downloadURLFor(fileURL string) string {
	if base := s.downloadBase(); base != "" && strings.HasPrefix(fileURL, "/") {
		return strings.TrimRight(base, "/") + fileURL
	}
	if s.serverURL != "" && strings.HasPrefix(fileURL, "/") {
		return strings.TrimRight(s.serverURL, "/") + fileURL
	}
	return fileURL
}

// ResendPendingUpgradeCommand 重新发送设备待执行的升级命令
func (s *OTAService) ResendPendingUpgradeCommand(ctx context.Context, sn string) error {
	upgrades, err := s.repo.GetPendingUpgradesBySN(ctx, sn)
	if err != nil {
		return fmt.Errorf("查询待升级记录失败: %w", err)
	}
	if len(upgrades) == 0 {
		return fmt.Errorf("没有待执行的升级任务")
	}
	for _, du := range upgrades {
		fw, _, err := s.repo.ValidateFirmwareForDevice(ctx, sn, du.FirmwareID)
		if err != nil || fw == nil {
			logger.Error("ResendPendingUpgradeCommand: firmware not found",
				zap.Int64("firmware_id", du.FirmwareID))
			return err
		}
		go s.SendUpgradeCommand(context.Background(), &du, fw, s.BuildDownloadURL(fw.FileURL))
		break
	}
	logger.Info("Pending upgrade commands resent",
		zap.String("sn", sn), zap.Int("count", len(upgrades)))
	return nil
}

// ========== 升级任务管理 ==========

type CreateUpgradeTaskReq struct {
	Name           string
	TaskType       string // 'single' | 'package'
	FirmwareID     *int64 // 单芯片模式
	PackageID      *int64 // 升级包模式
	Model          string
	DeviceSNs      []string
	ExecuteMode    string // 'immediate' | 'scheduled' | 'manual'
	ScheduledAt    *time.Time
	RolloutPercent int
	CreatedBy      int64
}

// CreateUpgradeTask 创建升级任务（统一入口）
func (s *OTAService) CreateUpgradeTask(ctx context.Context, req *CreateUpgradeTaskReq) (*model.UpgradeTask, error) {
	if len(req.DeviceSNs) == 0 {
		return nil, fmt.Errorf("请至少选择一台设备")
	}

	if req.RolloutPercent < 1 || req.RolloutPercent > 100 {
		return nil, ErrInvalidTaskRollout
	}

	// 确定目标版本
	targetVersion := ""
	if req.TaskType == "single" && req.FirmwareID != nil {
		if err := s.validateFirmwareTargets(ctx, *req.FirmwareID, req.DeviceSNs); err != nil {
			return nil, err
		}
		fw, err := s.repo.GetFirmware(ctx, *req.FirmwareID)
		if err != nil || fw == nil {
			return nil, fmt.Errorf("固件不存在")
		}
		targetVersion = fw.Version
		req.Model = fw.Model
	} else if req.TaskType == "package" && req.PackageID != nil {
		pkg, err := s.repo.GetUpgradePackage(ctx, *req.PackageID)
		if err != nil || pkg == nil {
			return nil, fmt.Errorf("升级包不存在")
		}
		targetVersion = pkg.MainVersion
		req.Model = pkg.Model
	} else {
		return nil, fmt.Errorf("请选择固件或升级包")
	}

	// 灰度处理（确定性哈希）
	deviceSNs := req.DeviceSNs
	if req.RolloutPercent < 100 {
		var entityID int64
		if req.PackageID != nil {
			entityID = *req.PackageID
		} else if req.FirmwareID != nil {
			entityID = *req.FirmwareID
		}
		var selected []string
		for _, sn := range deviceSNs {
			if isDeviceInRollout(sn, entityID, req.RolloutPercent) {
				selected = append(selected, sn)
			}
		}
		if len(selected) == 0 {
			return nil, ErrEmptyTaskRollout
		}
		deviceSNs = selected
	}

	// 确定初始状态
	status := "pending"
	if req.ExecuteMode == "scheduled" {
		status = "scheduled"
	}

	createdBy := req.CreatedBy
	task := &model.UpgradeTask{
		Name:           req.Name,
		TaskType:       req.TaskType,
		FirmwareID:     req.FirmwareID,
		PackageID:      req.PackageID,
		Model:          req.Model,
		TargetVersion:  targetVersion,
		Status:         status,
		ExecuteMode:    req.ExecuteMode,
		ScheduledAt:    req.ScheduledAt,
		RolloutPercent: req.RolloutPercent,
		TotalDevices:   len(deviceSNs),
		CreatedBy:      &createdBy,
	}

	if err := s.repo.CreateUpgradeTask(ctx, task); err != nil {
		return nil, fmt.Errorf("创建任务失败: %w", err)
	}

	// 为每个设备创建 device_upgrades 记录
	if req.TaskType == "single" && req.FirmwareID != nil {
		fw, _ := s.repo.GetFirmware(ctx, *req.FirmwareID)
		if fw != nil {
			for _, sn := range deviceSNs {
				device, _ := s.repo.GetDeviceBySN(ctx, sn)
				oldVersion := ""
				if device != nil {
					switch fw.TargetChip {
					case "arm":
						oldVersion = device.FirmwareArm
					case "esp":
						oldVersion = device.FirmwareEsp
					case "dsp":
						oldVersion = device.FirmwareDSP
					case "bms":
						oldVersion = device.FirmwareBMS
					default:
						oldVersion = device.VersionSummary()
					}
				}
				taskID := task.ID
				du := &model.DeviceUpgrade{
					DeviceSN:        sn,
					FirmwareID:      fw.ID,
					FirmwareVersion: fw.Version,
					TargetChip:      fw.TargetChip,
					OldVersion:      oldVersion,
					Status:          "pending",
					PushedBy:        &createdBy,
					TaskID:          &taskID,
				}
				s.repo.UpsertDeviceUpgradeWithTask(ctx, du)
			}
		}
	} else if req.TaskType == "package" && req.PackageID != nil {
		pkg, _ := s.repo.GetUpgradePackage(ctx, *req.PackageID)
		if pkg != nil {
			for _, sn := range deviceSNs {
				device, _ := s.repo.GetDeviceBySN(ctx, sn)
				if device == nil {
					continue
				}
				chipVersions := map[string]string{
					"arm": device.FirmwareArm,
					"esp": device.FirmwareEsp,
					"dsp": device.FirmwareDSP,
					"bms": device.FirmwareBMS,
				}
				taskID := task.ID
				pkgID := pkg.ID
				for _, item := range pkg.Items {
					currentVer := chipVersions[item.TargetChip]
					if currentVer == item.FirmwareVersion {
						continue
					}
					du := &model.DeviceUpgrade{
						DeviceSN:         sn,
						FirmwareID:       item.FirmwareID,
						FirmwareVersion:  item.FirmwareVersion,
						TargetChip:       item.TargetChip,
						OldVersion:       currentVer,
						Status:           "pending",
						PushedBy:         &createdBy,
						UpgradePackageID: &pkgID,
						TaskID:           &taskID,
					}
					s.repo.UpsertDeviceUpgradeWithTask(ctx, du)
				}
			}
		}
	}

	// 如果 execute_mode = immediate，自动执行
	if req.ExecuteMode == "immediate" {
		go s.ExecuteTask(context.Background(), task.ID)
	}

	logger.Info("Upgrade task created",
		zap.Int64("task_id", task.ID),
		zap.String("type", req.TaskType),
		zap.Int("devices", len(deviceSNs)),
		zap.String("execute_mode", req.ExecuteMode))

	return task, nil
}

// ExecuteTask 执行升级任务
func (s *OTAService) ExecuteTask(ctx context.Context, taskID int64) error {
	task, err := s.repo.GetUpgradeTask(ctx, taskID)
	if err != nil || task == nil {
		return fmt.Errorf("任务不存在")
	}

	if task.Status != "pending" && task.Status != "scheduled" {
		return fmt.Errorf("任务状态不允许执行: %s", task.Status)
	}

	// 更新状态为 running
	s.repo.UpdateUpgradeTaskStatus(ctx, taskID, "running")

	// 获取任务下的所有 pending device_upgrades
	devices, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("查询设备列表失败: %w", err)
	}

	if task.TaskType == "single" && task.FirmwareID != nil {
		// 单芯片模式：直接发送命令
		fw, err := s.repo.GetFirmware(ctx, *task.FirmwareID)
		if err != nil || fw == nil {
			return fmt.Errorf("固件不存在")
		}
		downloadURL := s.BuildDownloadURL(fw.FileURL)
		sem := make(chan struct{}, s.concurrency)
		var wg sync.WaitGroup
		for _, du := range devices {
			if du.Status != "pending" {
				continue
			}
			wg.Add(1)
			go func(d model.DeviceUpgrade) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				s.SendUpgradeCommand(ctx, &d, fw, downloadURL)
			}(du)
		}
		wg.Wait()
	} else if task.TaskType == "package" && task.PackageID != nil {
		// 升级包模式：对每个设备发送第一个芯片的命令（链式升级由 OnChipUpgradeComplete 触发）
		sentDevices := map[string]bool{}
		sem := make(chan struct{}, s.concurrency)
		var wg sync.WaitGroup
		for _, du := range devices {
			if du.Status != "pending" || sentDevices[du.DeviceSN] {
				continue
			}
			sentDevices[du.DeviceSN] = true
			fw, err := s.repo.GetFirmware(ctx, du.FirmwareID)
			if err != nil || fw == nil {
				continue
			}
			wg.Add(1)
			go func(d model.DeviceUpgrade, f *model.Firmware) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				s.SendUpgradeCommand(ctx, &d, f, s.BuildDownloadURL(f.FileURL))
			}(du, fw)
		}
		wg.Wait()
	}

	logger.Info("Upgrade task executed", zap.Int64("task_id", taskID))
	return nil
}

// ListUpgradeTasks 升级任务列表
func (s *OTAService) ListUpgradeTasks(ctx context.Context, page, pageSize int, statusFilter string) ([]model.UpgradeTask, int, error) {
	// 双保险收口：查询时顺带将超时任务置为 failed（幂等、单条带索引 UPDATE，开销小），
	// 保证前端刷新立即看到最新状态；失败不阻断列表查询。
	if _, err := s.FailTimedOutUpgradeTasks(ctx); err != nil {
		logger.Warn("list upgrade tasks: timeout sweep failed", zap.Error(err))
	}

	tasks, total, err := s.repo.ListUpgradeTasks(ctx, page, pageSize, statusFilter)
	if err != nil {
		return nil, 0, err
	}

	// 填充关联信息
	for i := range tasks {
		if tasks[i].TaskType == "single" && tasks[i].FirmwareID != nil {
			fw, _ := s.repo.GetFirmware(ctx, *tasks[i].FirmwareID)
			if fw != nil {
				tasks[i].FirmwareVersion = fw.Version
				tasks[i].FirmwareTargetChip = fw.TargetChip
			}
		} else if tasks[i].TaskType == "package" && tasks[i].PackageID != nil {
			pkg, _ := s.repo.GetUpgradePackage(ctx, *tasks[i].PackageID)
			if pkg != nil {
				tasks[i].PackageMainVersion = pkg.MainVersion
				tasks[i].PackageItems = pkg.Items
			}
		}
	}
	return tasks, total, nil
}

// SetTaskTimeout 设置升级任务超时阈值；<=0 表示禁用超时收口。
func (s *OTAService) SetTaskTimeout(d time.Duration) {
	s.taskTimeout = d
}

// FailTimedOutUpgradeTasks 收口卡在非终态（pending/running）且超过阈值无任何
// 更新的升级任务，将其置为 failed 并记录失败原因。幂等，可被后台定时器与
// 列表查询重复调用。
func (s *OTAService) FailTimedOutUpgradeTasks(ctx context.Context) (int64, error) {
	if s.taskTimeout <= 0 {
		return 0, nil
	}
	count, err := s.repo.MarkTimedOutUpgradeTasks(ctx, s.taskTimeout, TaskTimeoutReason)
	if err != nil {
		return 0, fmt.Errorf("fail timed-out upgrade tasks: %w", err)
	}
	if count > 0 {
		logger.Warn("upgrade tasks marked failed due to timeout",
			zap.Int64("task_count", count), zap.Duration("timeout", s.taskTimeout))
	}
	return count, nil
}

// GetUpgradeTask 获取任务详情
func (s *OTAService) GetUpgradeTask(ctx context.Context, taskID int64) (*model.UpgradeTask, error) {
	task, err := s.repo.GetUpgradeTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	// 填充关联信息
	if task.TaskType == "single" && task.FirmwareID != nil {
		fw, _ := s.repo.GetFirmware(ctx, *task.FirmwareID)
		if fw != nil {
			task.FirmwareVersion = fw.Version
			task.FirmwareTargetChip = fw.TargetChip
		}
	} else if task.TaskType == "package" && task.PackageID != nil {
		pkg, _ := s.repo.GetUpgradePackage(ctx, *task.PackageID)
		if pkg != nil {
			task.PackageMainVersion = pkg.MainVersion
			task.PackageItems = pkg.Items
		}
	}
	return task, nil
}

// GetUpgradeTaskDevices 获取任务下设备详情
func (s *OTAService) GetUpgradeTaskDevices(ctx context.Context, taskID int64) ([]model.DeviceUpgrade, error) {
	return s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
}

// RetryTaskFailed 重试任务下失败的设备
func (s *OTAService) RetryTaskFailed(ctx context.Context, taskID int64) error {
	task, err := s.repo.GetUpgradeTask(ctx, taskID)
	if err != nil || task == nil {
		return fmt.Errorf("任务不存在")
	}
	before, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return err
	}
	for _, du := range before {
		if du.Status == "failed" {
			if err := s.repo.ValidateUpgradeSnapshot(ctx, du.ID, du.DeviceSN, du.FirmwareID); err != nil {
				return err
			}
			if err := s.validateFirmwareTargets(ctx, du.FirmwareID, []string{du.DeviceSN}); err != nil {
				return err
			}
		}
	}

	// 重置失败记录
	if err := s.repo.RetryFailedUpgradesByTask(ctx, taskID); err != nil {
		return err
	}

	// 重新发送命令
	devices, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return err
	}

	sentDevices := map[string]bool{}
	for _, du := range devices {
		if du.Status != "pending" || sentDevices[du.DeviceSN] {
			continue
		}
		fw, err := s.repo.GetFirmware(ctx, du.FirmwareID)
		if err != nil || fw == nil {
			continue
		}
		sentDevices[du.DeviceSN] = true
		go s.SendUpgradeCommand(context.Background(), &du, fw, s.BuildDownloadURL(fw.FileURL))
	}

	// 更新任务状态为 running
	s.repo.UpdateUpgradeTaskStatus(ctx, taskID, "running")
	return nil
}

// CancelTask 取消任务
func (s *OTAService) CancelTask(ctx context.Context, taskID int64) error {
	task, err := s.repo.GetUpgradeTask(ctx, taskID)
	if err != nil || task == nil {
		return fmt.Errorf("任务不存在")
	}
	if task.Status == "completed" || task.Status == "cancelled" {
		return fmt.Errorf("任务状态不允许取消: %s", task.Status)
	}

	// 取消待执行的设备升级
	if err := s.repo.CancelUpgradesByTask(ctx, taskID); err != nil {
		return fmt.Errorf("取消设备升级失败: %w", err)
	}
	// 更新任务状态
	if err := s.repo.UpdateUpgradeTaskStatus(ctx, taskID, "cancelled"); err != nil {
		return fmt.Errorf("更新任务状态失败: %w", err)
	}
	return nil
}

// DeleteUpgradeTask 删除任务
func (s *OTAService) DeleteUpgradeTask(ctx context.Context, taskID int64) error {
	task, err := s.repo.GetUpgradeTask(ctx, taskID)
	if err != nil || task == nil {
		return fmt.Errorf("任务不存在")
	}
	if task.Status == "running" {
		return fmt.Errorf("执行中的任务不能删除")
	}
	return s.repo.DeleteUpgradeTask(ctx, taskID)
}

// GetTaskStats 获取任务统计
func (s *OTAService) GetTaskStats(ctx context.Context, tz string) (pending, running, todayCompleted, failed int, err error) {
	return s.repo.GetTaskStats(ctx, tz)
}

// ReportLocalOTAResult 本地OTA完成后，更新设备固件版本并记录升级历史
func (s *OTAService) ReportLocalOTAResult(ctx context.Context, userID int64, sn, targetChip, newVersion, mainVersion string, firmwareIDs ...int64) (int64, error) {
	taskID, err := s.repo.CreateTaskFromLocalOTA(ctx, userID, sn, targetChip, newVersion, mainVersion, firmwareIDs...)
	if err != nil {
		logger.Error("ReportLocalOTAResult: CreateTaskFromLocalOTA failed",
			zap.String("sn", sn), zap.String("chip", targetChip), zap.Error(err))
		return 0, err
	}
	logger.Info("Local OTA result reported",
		zap.String("sn", sn),
		zap.String("chip", targetChip),
		zap.String("version", newVersion),
		zap.Int64("task_id", taskID))
	return taskID, nil
}

// GetDevicesByFirmwareVersion 按固件版本查询正在使用该版本的设备
func (s *OTAService) GetDevicesByFirmwareVersion(ctx context.Context, deviceModel string, targetChip string, firmwareVersion string) ([]repository.DeviceInfo, error) {
	return s.repo.GetDevicesByFirmwareVersion(ctx, deviceModel, targetChip, firmwareVersion)
}

// GetDevicesByUpgradePackage 按升级包查询已安装/正在安装该升级包的设备
func (s *OTAService) GetDevicesByUpgradePackage(ctx context.Context, packageID int64, status string) ([]model.DeviceUpgrade, error) {
	return s.repo.GetDevicesByUpgradePackage(ctx, packageID, status)
}

// ========== 统一升级入口（App / 本地 OTA / 回退） ==========

// TriggerUpgradeFromApp App 端触发升级：创建任务并发送 MQTT 升级命令
func (s *OTAService) TriggerUpgradeFromApp(ctx context.Context, userID int64, sn string, packageID int64) (int64, error) {
	// 1. 校验设备归属
	owned, err := s.repo.CheckDeviceOwnership(ctx, sn, userID)
	if err != nil {
		return 0, fmt.Errorf("校验设备归属失败: %w", err)
	}
	if !owned {
		return 0, fmt.Errorf("设备不属于该用户")
	}

	// 2. 获取升级包信息，验证包存在且已发布
	pkg, err := s.repo.GetUpgradePackage(ctx, packageID)
	if err != nil || pkg == nil {
		return 0, fmt.Errorf("升级包不存在")
	}
	if !pkg.IsPublished {
		return 0, fmt.Errorf("升级包未发布")
	}
	if _, activeErr := s.repo.GetActiveUpgradeBySN(ctx, sn); activeErr == nil {
		return 0, ErrUpgradeAlreadyInProgress
	} else if !errors.Is(activeErr, pgx.ErrNoRows) {
		return 0, fmt.Errorf("查询进行中的升级任务失败: %w", activeErr)
	}
	device, err := s.repo.GetDeviceBySN(ctx, sn)
	if err != nil {
		return 0, fmt.Errorf("查询设备版本失败: %w", err)
	}
	if strings.EqualFold(strings.TrimSpace(device.MainVersion), strings.TrimSpace(pkg.MainVersion)) {
		return 0, ErrDeviceAlreadyAtTarget
	}

	// 3. 调用 repo.CreateTaskFromAppTrigger 创建任务与升级记录
	taskID, err := s.repo.CreateTaskFromAppTrigger(ctx, userID, sn, 0, &packageID)
	if err != nil {
		return 0, fmt.Errorf("创建App升级任务失败: %w", err)
	}

	logger.Info("App upgrade task created",
		zap.Int64("task_id", taskID),
		zap.String("sn", sn),
		zap.Int64("package_id", packageID))

	// 4. 发送 MQTT 升级命令（获取包的第一个芯片固件，调用已有的发送逻辑）
	devices, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return taskID, nil
	}
	for _, du := range devices {
		if du.Status != model.UpgradeStatusPending {
			continue
		}
		fw, err := s.repo.GetFirmware(ctx, du.FirmwareID)
		if err != nil || fw == nil {
			continue
		}
		duCopy := du
		go s.SendUpgradeCommand(context.Background(), &duCopy, fw, s.BuildDownloadURL(fw.FileURL))
		break // 只发送第一个芯片，后续由 OnChipUpgradeComplete 触发
	}

	return taskID, nil
}

// RollbackUpgrade 回退到指定升级包版本：创建回退任务并发送升级命令
func (s *OTAService) RollbackUpgrade(ctx context.Context, sn string, targetPackageID int64) (int64, error) {
	// 1. 调用 repo.RollbackToPackage 创建回退任务
	taskID, err := s.repo.RollbackToPackage(ctx, sn, targetPackageID)
	if err != nil {
		return 0, fmt.Errorf("创建回退任务失败: %w", err)
	}

	logger.Info("Rollback task created",
		zap.Int64("task_id", taskID),
		zap.String("sn", sn),
		zap.Int64("package_id", targetPackageID))

	// 2. 获取回退任务下的 pending 升级记录并发送命令
	devices, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return taskID, nil
	}

	for _, du := range devices {
		if du.Status != model.UpgradeStatusPending {
			continue
		}
		fw, err := s.repo.GetFirmware(ctx, du.FirmwareID)
		if err != nil || fw == nil {
			continue
		}
		duCopy := du
		go s.SendUpgradeCommand(context.Background(), &duCopy, fw, s.BuildDownloadURL(fw.FileURL))
		break // 只发送第一个芯片，后续由 OnChipUpgradeComplete 触发
	}

	return taskID, nil
}

// RollbackToPublishedVersion 回滚到最新已发布的升级包版本
func (s *OTAService) RollbackToPublishedVersion(ctx context.Context, sn string) (int64, error) {
	// 1. 查找设备对应的最新已发布升级包
	packages, err := s.repo.GetPublishedPackagesForDevice(ctx, sn, 0)
	if err != nil || len(packages) == 0 {
		return 0, fmt.Errorf("没有已发布的升级包")
	}
	targetPkg := packages[0] // 按 created_at DESC 排序，取最新的

	// 2. 创建回退任务
	taskID, err := s.repo.RollbackToPackage(ctx, sn, targetPkg.ID)
	if err != nil {
		return 0, fmt.Errorf("创建回退任务失败: %w", err)
	}

	logger.Info("Rollback to published version",
		zap.Int64("task_id", taskID),
		zap.String("sn", sn),
		zap.Int64("package_id", targetPkg.ID),
		zap.String("version", targetPkg.MainVersion))

	// 3. 发送升级命令
	devices, err := s.repo.ListUpgradeDevicesByTaskID(ctx, taskID)
	if err != nil {
		return taskID, nil
	}
	for _, du := range devices {
		if du.Status != model.UpgradeStatusPending {
			continue
		}
		fw, err := s.repo.GetFirmware(ctx, du.FirmwareID)
		if err != nil || fw == nil {
			continue
		}
		duCopy := du
		go s.SendUpgradeCommand(context.Background(), &duCopy, fw, s.BuildDownloadURL(fw.FileURL))
		break
	}

	return taskID, nil
}

// GetAvailablePackagesForDevice 查询设备可见的已发布升级包
func (s *OTAService) GetAvailablePackagesForDevice(ctx context.Context, sn string, userID int64) ([]model.UpgradePackage, error) {
	packages, err := s.repo.GetPublishedPackagesForDevice(ctx, sn, userID)
	if err != nil {
		return nil, err
	}
	compatible := []model.UpgradePackage{}
	for _, pkg := range packages {
		ok := len(pkg.Items) > 0
		for _, item := range pkg.Items {
			if _, _, err := s.repo.ValidateFirmwareForDevice(ctx, sn, item.FirmwareID); err != nil {
				ok = false
				break
			}
		}
		if ok {
			compatible = append(compatible, pkg)
		}
	}
	return compatible, nil
}

// GetAllUserIDs 查询所有未删除的用户ID
func (s *OTAService) GetAllUserIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM users WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			continue
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// SelectByRollout 确定性灰度选取：基于 userID + entityID 哈希
// 同一个 userID + entityID 组合，结果始终一致
func SelectByRollout(userIDs []int64, entityID int64, percent int) []int64 {
	if percent <= 0 || percent > 100 {
		return nil
	}
	if percent == 100 {
		return userIDs
	}
	var selected []int64
	for _, uid := range userIDs {
		if isInRollout(uid, entityID, percent) {
			selected = append(selected, uid)
		}
	}
	return selected
}

// isInRollout 判断用户是否在灰度范围内（确定性哈希）
func isInRollout(userID, entityID int64, percent int) bool {
	if percent >= 100 {
		return true
	}
	if percent <= 0 {
		return false
	}
	hash := (userID*31 + entityID) % 100
	if hash < 0 {
		hash = -hash
	}
	return hash < int64(percent)
}

// isDeviceInRollout 判断设备是否在灰度范围内（确定性哈希，基于设备SN）
func isDeviceInRollout(deviceSN string, entityID int64, percent int) bool {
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

// publishUpgradeToDevices 确定性灰度发布升级
func (s *OTAService) publishUpgradeToDevices(ctx context.Context, pkg *model.UpgradePackage, rolloutPercent int) error {
	deviceSNs, err := s.repo.GetDeviceSNsByModel(ctx, pkg.Model)
	if err != nil {
		return fmt.Errorf("查询设备列表失败: %w", err)
	}

	// 确定性灰度过滤
	var selected []string
	for _, sn := range deviceSNs {
		if isDeviceInRollout(sn, pkg.ID, rolloutPercent) {
			selected = append(selected, sn)
		}
	}
	deviceSNs = selected

	if len(deviceSNs) == 0 {
		logger.Info("publishUpgradeToDevices: no devices selected after rollout filter",
			zap.Int64("package_id", pkg.ID),
			zap.Int("percent", rolloutPercent))
		return nil
	}

	pushReq := &PushPackageUpgradeReq{
		PackageID: pkg.ID,
		DeviceSNs: deviceSNs,
		Immediate: true,
	}
	return s.PushPackageUpgrade(ctx, pushReq)
}
