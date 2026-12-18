package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"inv-api-server/internal/config"
	"inv-api-server/internal/middleware"
	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/apkmeta"
	"inv-api-server/pkg/logger"
	"inv-api-server/pkg/response"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

type OTAHandler struct {
	otaService         *service.OTAService
	deviceScopeChecker otaDeviceScopeChecker
	db                 *pgxpool.Pool
	jpushService       *service.JPushService
	notifyPrefs        *repository.NotifyPrefsRepository
	emailService       *service.EmailService
	userService        *service.UserService
	cachePurger        service.CachePurger
}

type otaDeviceScopeChecker interface {
	CheckDevicePermission(ctx context.Context, actor model.ActorContext, permissionCode, sn string) (bool, error)
}

// toUserVersion 将 main_version (V1.0.0.20260703) 转换为 user_version 格式 (V1.0.0)
func toUserVersion(mainVersion string) string {
	re := regexp.MustCompile(`^(V\d+\.\d+\.\d+)\.\d{8}$`)
	matches := re.FindStringSubmatch(mainVersion)
	if len(matches) == 2 {
		return matches[1]
	}
	return mainVersion
}

func NewOTAHandler(otaService *service.OTAService, db *pgxpool.Pool, jpushService *service.JPushService, notifyPrefs *repository.NotifyPrefsRepository, emailService *service.EmailService, userService *service.UserService) *OTAHandler {
	return &OTAHandler{
		otaService: otaService, deviceScopeChecker: otaService, db: db,
		jpushService: jpushService, notifyPrefs: notifyPrefs,
		emailService: emailService, userService: userService,
		cachePurger: service.NoopCachePurger{},
	}
}

// SetCachePurger 注入边缘缓存刷新器（App 发布后刷新下载页元数据接口）。
func (h *OTAHandler) SetCachePurger(p service.CachePurger) {
	if p == nil {
		h.cachePurger = service.NoopCachePurger{}
		return
	}
	h.cachePurger = p
}

// refreshAppReleaseCache 发布/回滚 App 版本后异步刷新 ESA 上的最新版本元数据缓存。
func (h *OTAHandler) refreshAppReleaseCache() {
	if h.cachePurger == nil {
		return
	}
	h.cachePurger.RefreshAsync()
}

// ensureDeviceScope couples the requested capability to the selected
// organization context and its data_scope. A global permission-code match is
// not sufficient for device-scoped OTA operations.
func (h *OTAHandler) ensureDeviceScope(c *gin.Context, sn, permissionCode string) bool {
	if middleware.GetIsSystemAdmin(c) {
		return true
	}
	userID := middleware.GetUserID(c)
	allowed, err := h.deviceScopeChecker.CheckDevicePermission(c.Request.Context(), middleware.GetActorContext(c), permissionCode, sn)
	if err != nil {
		logger.Error("query OTA device management scope failed",
			zap.String("device_sn", sn), zap.Int64("user_id", userID), zap.Error(err))
		response.Error(c, 500, "查询设备信息失败")
		return false
	}
	if !allowed {
		response.Error(c, 403, "无权管理该设备")
		return false
	}
	return true
}

func (h *OTAHandler) ensureDeviceViewScope(c *gin.Context, sn string) bool {
	return h.ensureDeviceScope(c, sn, "devices:view")
}

func (h *OTAHandler) ensureDeviceControlScope(c *gin.Context, sn string) bool {
	return h.ensureDeviceScope(c, sn, "devices:control")
}

// logOTAAudit 记录OTA相关审计日志的辅助函数
func (h *OTAHandler) logOTAAudit(c *gin.Context, action, resourceID, detail string) {
	h.logOTAAuditTyped(c, action, "firmware", resourceID, detail)
}

// logOTAAuditTyped 带资源类型的审计日志
func (h *OTAHandler) logOTAAuditTyped(c *gin.Context, action, resourceType, resourceID, detail string) {
	if h.userService == nil {
		return
	}
	userID := middleware.GetUserID(c)
	phone := middleware.GetPhone(c)
	ip := c.ClientIP()
	go func() {
		// 请求结束后 Context 已取消，必须用 Background 写审计
		h.userService.LogAudit(context.Background(), userID, phone, action, resourceType, resourceID, detail, ip)
	}()
}

type CreateFirmwareRequest struct {
	BoardCodes       []string `json:"board_codes"`
	HardwareVersions []string `json:"hardware_versions"`
	Model            string   `json:"model" binding:"required"`
	TargetChip       string   `json:"target_chip" binding:"required"`
	Version          string   `json:"version"`
	FileURL          string   `json:"file_url" binding:"required"`
	FileSize         int64    `json:"file_size"`
	FileMD5          string   `json:"file_md5"`
	FileSHA256       string   `json:"file_sha256"`
	SecurityVersion  uint32   `json:"security_version"`
	ReleaseSignature string   `json:"release_signature"`
	Changelog        string   `json:"changelog"`
	IsForce          bool     `json:"is_force"`
}

// 上传物料的存储与命名约定。
const (
	// stagingDirName 是固件目录下的上传暂存目录。文件在校验通过后会被
	// rename 到最终路径；该目录不对设备开放（见 cmd/main.go 的静态路由）。
	stagingDirName = ".staging"

	// appPackageSubdir 放置 Android 安装包，对外路径为 /firmware/apps/android/。
	appPackageSubdir = "apps/android"

	// maxFirmwareSize 限制固件上传体积，避免无界 multipart 请求。
	maxFirmwareSize = 64 << 20 // 64 MiB

	// maxAppPackageSize 限制安装包体积。当前 APK 约 100 MB，留出余量；
	// 该上限与生产 nginx 的 client_max_body_size 200m 保持一致。
	maxAppPackageSize = 200 << 20 // 200 MiB
)

// fileTokenPattern 用于校验写入磁盘的文件名片段与扩展名。
var fileTokenPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// firmwareUploadDir 返回固件存储根目录，与 /firmware/ 静态路由指向同一目录。
func firmwareUploadDir() string {
	dir := config.FirmwareDataDir()
	_ = os.MkdirAll(dir, 0755)
	return dir
}

// stageUploadedFile 先把上传内容落到暂存目录，使调用方能够在确定最终文件名
// 之前读取文件本体（解析内嵌版本号、包名、摘要）。返回临时文件路径，
// 调用方负责清理。
func stageUploadedFile(c *gin.Context, file *multipart.FileHeader) (string, error) {
	ext := filepath.Ext(file.Filename)
	if ext != "" && !fileTokenPattern.MatchString(ext[1:]) {
		return "", fmt.Errorf("文件扩展名包含非法字符")
	}
	dir := filepath.Join(firmwareUploadDir(), stagingDirName)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf("upload_%d%s", time.Now().UnixNano(), ext))
	if err := c.SaveUploadedFile(file, tmpPath); err != nil {
		return "", err
	}
	return tmpPath, nil
}

// hashFileSHA256 计算文件 SHA-256 并返回其大小。
// 摘要由服务端从文件本体计算，不接受客户端上报，保证与下载内容一致。
func hashFileSHA256(f *os.File) (string, int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), size, nil
}

// sanitizeFileNamePart 把外部来源的文本收敛为可安全写入文件名的片段。
func sanitizeFileNamePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		return "unknown"
	}
	return out
}

// versionTokenPattern 从固件文件名中提取形如 1.2 / 1.2.3 的版本号片段。
var versionTokenPattern = regexp.MustCompile(`(?:^|[^0-9])(\d+\.\d+(?:\.\d+)?)`)

// respondFirmwareCreateError 统一固件创建失败的响应。
// 唯一键冲突是可修正的输入问题（版本号已被同型号同芯片的启用固件占用），返回 400
// 并给出可操作提示；其余错误记录日志后返回 500 —— 此前该路径不落任何日志，
// 「创建固件失败」在生产无从排查。
func respondFirmwareCreateError(c *gin.Context, model, targetChip, version string, err error) {
	logger.Error("create firmware failed",
		zap.String("model", model),
		zap.String("target_chip", targetChip),
		zap.String("version", version),
		zap.Error(err))
	// 114 创建了旧索引名，118 为独立模块发布重建为新索引名。
	// 兼容处于不同迁移阶段的环境，避免把可修正的版本重复误报为 500。
	errText := err.Error()
	if strings.Contains(errText, "uq_firmware_hardware_software") {
		response.Error(c, 409, "所选硬件已存在该模块的软件版本，请调整硬件范围或版本号")
		return
	}
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == "23503" {
		response.Error(c, 400, "请先在对应型号下登记所选硬件版本")
		return
	}
	if strings.Contains(errText, "uq_firmware_versions_model_chip_version") ||
		strings.Contains(errText, "uq_firmware_model_target_version") {
		response.Error(c, 400, fmt.Sprintf("该型号的 %s 固件已有版本 %s，请更换版本号后重新上传",
			strings.ToUpper(targetChip), version))
		return
	}
	response.Error(c, 500, "创建固件失败")
}

// detectFirmwareVersion 在操作员未填写版本号时，从固件本体或原文件名推断版本。
// ESP-IDF 镜像优先以镜像内嵌的工程版本号为准；其他芯片没有统一的内嵌格式，
// 回退到规范文件名（如 CSL10_6K2_arm_1.2.3.bin）。
func detectFirmwareVersion(f *os.File, targetChip, originalName string) string {
	if strings.EqualFold(targetChip, "esp") {
		if v, err := service.ReadESPImageVersion(f); err == nil && v != "" {
			return v
		}
	}
	base := strings.TrimSuffix(filepath.Base(originalName), filepath.Ext(originalName))
	matches := versionTokenPattern.FindAllStringSubmatch(base, -1)
	if len(matches) > 0 {
		return matches[len(matches)-1][1]
	}
	return ""
}

func (h *OTAHandler) CreateFirmware(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxFirmwareSize)
	contentType := c.ContentType()

	// 支持 multipart/form-data 文件上传
	if contentType == "multipart/form-data" {
		model := strings.TrimSpace(c.PostForm("model"))
		targetChip := strings.ToLower(strings.TrimSpace(c.PostForm("target_chip")))
		version := strings.TrimSpace(c.PostForm("version"))
		changelog := c.PostForm("changelog")
		isForce := c.PostForm("is_force") == "true"
		securityVersionText := strings.TrimSpace(c.PostForm("security_version"))
		var securityVersion64 uint64
		var securityVersionErr error
		if securityVersionText != "" {
			securityVersion64, securityVersionErr = strconv.ParseUint(securityVersionText, 10, 32)
		}
		if securityVersionErr != nil {
			response.Error(c, 400, "安全版本必须是正 uint32 整数")
			return
		}
		releaseSignature := strings.TrimSpace(c.PostForm("release_signature"))
		var hardwareVersions, boardCodes []string
		var hardwareErr error
		if raw := c.PostForm("hardware_versions"); raw != "" {
			hardwareVersions, hardwareErr = parseHardwareVersionsForm(raw)
		}
		if raw := c.PostForm("board_codes"); raw != "" {
			boardCodes, hardwareErr = parseBoardCodesForm(raw)
		}
		if hardwareErr != nil {
			response.Error(c, 400, hardwareErr.Error())
			return
		}

		if model == "" || targetChip == "" {
			response.Error(c, 400, "型号和目标芯片必填")
			return
		}
		if _, err := service.NormalizeFirmwareTarget(targetChip); err != nil {
			response.Error(c, 400, "目标芯片必须是 arm、esp、dsp 或 bms")
			return
		}
		if !fileTokenPattern.MatchString(model) {
			response.Error(c, 400, "型号包含非法字符")
			return
		}
		if version != "" && !fileTokenPattern.MatchString(version) {
			response.Error(c, 400, "版本号包含非法字符")
			return
		}

		file, err := c.FormFile("file")
		if err != nil {
			response.Error(c, 400, "请选择固件文件")
			return
		}
		if file.Size <= 0 || file.Size > maxFirmwareSize {
			response.Error(c, 400, "固件文件大小必须在 1 字节到 64 MiB 之间")
			return
		}

		tmpPath, err := stageUploadedFile(c, file)
		if err != nil {
			response.Error(c, 500, "保存文件失败")
			return
		}
		// 成功路径会 rename 到最终路径，删除不再存在的暂存文件是无害的空操作。
		defer func() { _ = os.Remove(tmpPath) }()

		f, err := os.Open(tmpPath)
		if err != nil {
			response.Error(c, 500, "读取文件失败")
			return
		}
		defer f.Close()

		var header [26]byte
		n, _ := f.ReadAt(header[:], 0)
		isCVTE := n >= 2 && header[0] == 0x18 && header[1] == 0xbe
		suffix := otarelease.CVTESuffix(model)
		if isCVTE || (suffix != "" && targetChip == "dsp") || strings.Contains(strings.ToLower(version), "-cvte") {
			if suffix == "" || targetChip != "dsp" {
				response.Error(c, 400, "CVTE 主控固件请选择对应的 2KU、3KU、6KU 并机或 12KU 型号及 DSP 模块")
				return
			}
			if !strings.EqualFold(filepath.Ext(file.Filename), ".bin") || otarelease.CVTEImageSuffix(header[:n], file.Size) != suffix {
				response.Error(c, 400, "原厂 BIN 包头或长度与所选机型不匹配，请核对型号和文件")
				return
			}
			if !otarelease.CVTEMatches(model, targetChip, version) {
				if model == "6KU" {
					response.Error(c, 400, "6KU 并机主控请填写准确的主、次版本")
				} else {
					response.Error(c, 400, "请填写该机型的目标 APP 版本（x.y.z），并使用新版上传页面")
				}
				return
			}
		}
		// 版本号以固件本体为权威来源：ESP 读镜像内嵌版本，其余芯片回退文件名。
		if version == "" {
			version = detectFirmwareVersion(f, targetChip, file.Filename)
			if version == "" {
				response.Error(c, 400, "无法从固件识别版本号，请按“型号_芯片_版本号.bin”规范命名后重新上传")
				return
			}
		}
		if !fileTokenPattern.MatchString(version) {
			response.Error(c, 400, "识别出的版本号包含非法字符，请按规范重命名固件后重新上传")
			return
		}
		if strings.EqualFold(targetChip, "esp") {
			if err := service.ValidateESPImageVersion(f, version); err != nil {
				response.Error(c, 400, err.Error())
				return
			}
		}

		// 计算文件 SHA-256（完整性校验，MD5 已下线）
		sha256Hex, fileSize, err := hashFileSHA256(f)
		if err != nil {
			response.Error(c, 500, "计算文件哈希失败")
			return
		}

		// Close before rename so failed validation can also clean up on Windows.
		if err := f.Close(); err != nil {
			response.Error(c, 500, "读取文件失败")
			return
		}
		filename := fmt.Sprintf("%s_%s_%d%s", model, version, time.Now().UnixNano(), filepath.Ext(file.Filename))
		savePath := filepath.Join(firmwareUploadDir(), filename)
		if err := os.Rename(tmpPath, savePath); err != nil {
			response.Error(c, 500, "保存文件失败")
			return
		}
		keepFile := false
		defer func() {
			if !keepFile {
				_ = os.Remove(savePath)
			}
		}()

		fileURL := fmt.Sprintf("/firmware/%s", filename)

		fw := &service.CreateFirmwareReq{
			HardwareVersions: hardwareVersions,
			BoardCodes:       boardCodes,
			Model:            model,
			TargetChip:       targetChip,
			Version:          version,
			FileURL:          fileURL,
			FileSize:         fileSize,
			FileSHA256:       sha256Hex,
			SecurityVersion:  uint32(securityVersion64),
			ReleaseSignature: releaseSignature,
			Changelog:        changelog,
			IsForce:          isForce,
			UploadedBy:       c.GetInt64("user_id"),
		}
		if err := service.ValidateFirmwareRequest(fw); err != nil {
			response.Error(c, 400, err.Error())
			return
		}
		if model == otarelease.UnifiedScope {
			if err := otarelease.CheckUnifiedImage(firmwareUploadDir(), filename, version, fileSize, sha256Hex); err != nil {
				response.Error(c, 400, err.Error())
				return
			}
		}
		created, err := h.otaService.CreateFirmware(c.Request.Context(), fw)
		if err != nil {
			respondFirmwareCreateError(c, model, targetChip, version, err)
			return
		}
		keepFile = true

		h.logOTAAuditTyped(c, "firmware_upload", "firmware",
			fmt.Sprintf("%d", created.ID),
			firmwareUploadAuditDetail(created))

		// 回显服务端识别/计算的元数据（版本号、大小、摘要），
		// 管理端据此提示「自动识别出了什么」，无需再翻列表核对。
		response.SuccessWithMessage(c, "固件上传成功", gin.H{
			"hardware_versions": created.HardwareVersions,
			"board_codes":       created.BoardCodes,
			"id":                created.ID,
			"model":             created.Model,
			"target_chip":       created.TargetChip,
			"version":           created.Version,
			"file_url":          created.FileURL,
			"file_size":         created.FileSize,
			"file_sha256":       created.FileSHA256,
		})
		return
	}

	// 支持 JSON 方式
	var req CreateFirmwareRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}

	if (strings.EqualFold(strings.TrimSpace(req.TargetChip), "dsp") && otarelease.CVTESuffix(strings.TrimSpace(req.Model)) != "") || strings.Contains(strings.ToLower(req.Version), "-cvte") {
		response.Error(c, 400, "CVTE 主控须上传原厂 BIN 文件")
		return
	}
	if strings.TrimSpace(req.Model) == otarelease.UnifiedScope {
		response.Error(c, 400, "视源机型通用固件须上传面板应用 BIN")
		return
	}
	fw := &service.CreateFirmwareReq{
		HardwareVersions: req.HardwareVersions,
		BoardCodes:       req.BoardCodes,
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
		UploadedBy:       c.GetInt64("user_id"),
	}
	if len(fw.HardwareVersions) > 0 {
		if versions, err := model.NormalizeHardwareVersions(fw.HardwareVersions); err != nil {
			response.Error(c, 400, err.Error())
			return
		} else {
			fw.HardwareVersions = versions
		}
	}
	if err := service.ValidateFirmwareRequest(fw); err != nil {
		response.Error(c, 400, err.Error())
		return
	}
	created, err := h.otaService.CreateFirmware(c.Request.Context(), fw)
	if err != nil {
		respondFirmwareCreateError(c, req.Model, req.TargetChip, req.Version, err)
		return
	}

	// 记录审计日志
	h.logOTAAuditTyped(c, "firmware_upload", "firmware",
		fmt.Sprintf("%d", created.ID),
		firmwareUploadAuditDetail(created))

	response.SuccessWithMessage(c, "固件创建成功", gin.H{
		"id":           created.ID,
		"main_version": created.MainVersion,
	})
}

func (h *OTAHandler) ListFirmware(c *gin.Context) {
	modelFilter := c.Query("model")
	list, err := h.otaService.ListFirmware(c.Request.Context(), modelFilter)
	if err != nil {
		response.Error(c, 500, "查询固件列表失败")
		return
	}
	filtered := []model.Firmware{}
	for _, fw := range list {
		if chip := c.Query("target_chip"); chip != "" && fw.TargetChip != chip {
			continue
		}
		filtered = append(filtered, fw)
	}
	response.Success(c, filtered)
}

func (h *OTAHandler) GetFirmware(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	fw, err := h.otaService.GetFirmware(c.Request.Context(), id)
	if err != nil {
		response.Error(c, 404, "固件不存在")
		return
	}
	response.Success(c, fw)
}

// GetFirmwareInfoForApp APP端本地 OTA 元数据查询（所有登录用户可访问）。
// 仅返回本地升级所需字段（下载 URL/SHA-256/签名/安全版本等），
// 供 App 路由仅携带 firmware_id、页面按 ID 拉取元数据，
// 避免在 URL query 中传递签名等复杂参数。
func (h *OTAHandler) GetFirmwareInfoForApp(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	fw, err := h.otaService.GetFirmware(c.Request.Context(), id)
	if err != nil {
		response.Error(c, 404, "固件不存在")
		return
	}
	if fw.ReleaseStatus != model.FirmwareReleasePublished || fw.Status != 1 {
		response.Error(c, 409, "固件未发布")
		return
	}
	response.Success(c, gin.H{
		"firmware_id":        fw.ID,
		"hardware_versions":  fw.HardwareVersions,
		"model":              fw.Model,
		"target_chip":        fw.TargetChip,
		"firmware_version":   fw.Version,
		"main_version":       fw.MainVersion,
		"download_url":       h.otaService.BuildDownloadURL(fw.FileURL),
		"file_name":          fw.Model + "_" + fw.Version + ".bin",
		"file_size":          fw.FileSize,
		"file_sha256":        fw.FileSHA256,
		"security_version":   fw.SecurityVersion,
		"release_signature":  fw.ReleaseSignature,
		"supported_channels": supportedChannelsForTarget(fw.TargetChip),
	})
}

func (h *OTAHandler) DeleteFirmware(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	if err := h.otaService.DeleteFirmware(c.Request.Context(), id); err != nil {
		response.Error(c, 500, "删除固件失败")
		return
	}

	// 记录审计日志
	h.logOTAAudit(c, "firmware_delete", fmt.Sprintf("%d", id), fmt.Sprintf(`{"firmware_id":%d}`, id))

	response.SuccessWithMessage(c, "固件已删除", nil)
}

// PushUpgrade 管理员推送升级
func (h *OTAHandler) PushUpgrade(c *gin.Context) {
	var req struct {
		FirmwareID int64    `json:"firmware_id" binding:"required"`
		DeviceSNs  []string `json:"device_sns" binding:"required"`
		Immediate  bool     `json:"immediate"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}
	if len(req.DeviceSNs) == 0 {
		response.Error(c, 400, "请选择至少一台设备")
		return
	}

	if err := h.otaService.PushUpgrade(c.Request.Context(), &service.PushUpgradeReq{
		FirmwareID: req.FirmwareID,
		DeviceSNs:  req.DeviceSNs,
		Immediate:  req.Immediate,
	}); err != nil {
		log.Printf("[PushUpgrade] error: firmware_id=%d, err=%v", req.FirmwareID, err)
		response.Error(c, 500, "推送升级失败: "+err.Error())
		return
	}
	// 通知设备所属用户（按通知偏好过滤：notify_ota / 勿扰 / 邮件渠道）
	h.notifyDevicesUpgrade(c.Request.Context(), req.DeviceSNs)

	// 记录审计日志
	h.logOTAAuditTyped(c, "upgrade_push", "device_upgrade", fmt.Sprintf("%d", req.FirmwareID),
		fmt.Sprintf(`{"firmware_id":%d,"device_count":%d}`, req.FirmwareID, len(req.DeviceSNs)))

	response.SuccessWithMessage(c, "升级已推送", nil)
}

// GetUpgradeDashboard 升级管理面板（按固件分组聚合）
func (h *OTAHandler) GetUpgradeDashboard(c *gin.Context) {
	page := parseInt(c.DefaultQuery("page", "1"))
	pageSize := getPageSize(c, 20)
	if pageSize > 100 {
		pageSize = 100
	}
	items, total, err := h.otaService.GetUpgradeDashboard(c.Request.Context(), page, pageSize)
	if err != nil {
		response.Error(c, 500, "查询升级面板失败")
		return
	}
	response.Success(c, gin.H{"items": items, "total": total})
}

// GetFirmwareUpgradeDetails 获取指定固件的所有设备升级详情
func (h *OTAHandler) GetFirmwareUpgradeDetails(c *gin.Context) {
	firmwareID := parseInt(c.Param("firmwareId"))
	if firmwareID == 0 {
		response.Error(c, 400, "invalid firmware_id")
		return
	}
	details, err := h.otaService.GetFirmwareUpgradeDetails(c.Request.Context(), int64(firmwareID))
	if err != nil {
		response.Error(c, 500, "查询升级详情失败")
		return
	}
	response.Success(c, details)
}

// RetryUpgrade 重试失败的设备升级
func (h *OTAHandler) RetryUpgrade(c *gin.Context) {
	var req struct {
		FirmwareID int64    `json:"firmware_id" binding:"required"`
		DeviceSNs  []string `json:"device_sns" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if err := h.otaService.RetryUpgrade(c.Request.Context(), req.FirmwareID, req.DeviceSNs); err != nil {
		response.Error(c, 500, "重试失败: "+err.Error())
		return
	}
	response.SuccessWithMessage(c, "已重试", nil)
}

// CancelUpgrade 取消待执行的升级
func (h *OTAHandler) CancelUpgrade(c *gin.Context) {
	var req struct {
		DeviceSN   string `json:"device_sn" binding:"required"`
		FirmwareID int64  `json:"firmware_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}
	if err := h.otaService.CancelUpgrade(c.Request.Context(), req.DeviceSN, req.FirmwareID); err != nil {
		response.Error(c, 500, "取消失败: "+err.Error())
		return
	}
	response.SuccessWithMessage(c, "已取消", nil)
}

// DeleteUpgradesByFirmware 删除指定固件的所有升级记录
func (h *OTAHandler) DeleteUpgradesByFirmware(c *gin.Context) {
	firmwareID := parseInt(c.Param("firmwareId"))
	if firmwareID == 0 {
		response.Error(c, 400, "invalid firmware_id")
		return
	}
	if err := h.otaService.DeleteUpgradesByFirmwareID(c.Request.Context(), int64(firmwareID)); err != nil {
		response.Error(c, 500, "删除失败: "+err.Error())
		return
	}
	response.SuccessWithMessage(c, "已删除", nil)
}

// CheckUpdate 检查设备是否有可用更新
func (h *OTAHandler) CheckUpdate(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}
	if !h.ensureDeviceViewScope(c, sn) {
		return
	}

	// 获取设备信息
	device, err := h.otaService.GetDeviceBySN(c.Request.Context(), sn)
	if err != nil || device == nil {
		response.Error(c, 404, "设备不存在")
		return
	}

	// 优先检查升级包模式的待执行升级
	pkgUpgrades, pkg, _ := h.otaService.CheckPendingPackageUpgrade(c.Request.Context(), sn)
	if pkgUpgrades != nil && pkg != nil && len(pkgUpgrades) > 0 {
		// 构造 chips_to_upgrade 列表
		chipsToUpgrade := []map[string]interface{}{}
		for _, du := range pkgUpgrades {
			fw, _ := h.otaService.GetFirmware(c.Request.Context(), du.FirmwareID)
			if fw == nil {
				continue
			}
			chipsToUpgrade = append(chipsToUpgrade, map[string]interface{}{
				"chip":              du.TargetChip,
				"current":           du.OldVersion,
				"target":            du.FirmwareVersion,
				"firmware_id":       fw.ID,
				"hardware_versions": fw.HardwareVersions,
				"download_url":      h.otaService.BuildDownloadURL(fw.FileURL),
				"file_size":         fw.FileSize,
				"file_md5":          fw.FileMD5,
				"file_sha256":       fw.FileSHA256,
				"security_version":  fw.SecurityVersion,
				"release_signature": fw.ReleaseSignature,
				"upgrade_id":        du.ID,
			})
		}

		// 使用第一个待升级芯片的信息作为主信息
		firstFW := pkgUpgrades[0]
		response.Success(c, gin.H{
			"has_update":           true,
			"upgrade_mode":         "package",
			"device_model":         device.Model,
			"current_main_version": device.MainVersion,
			"main_version":         pkg.MainVersion,
			"firmware_id":          firstFW.FirmwareID,
			"version":              firstFW.FirmwareVersion,
			"target_chip":          firstFW.TargetChip,
			"current_version":      firstFW.OldVersion,
			"chips_to_upgrade":     chipsToUpgrade,
			"changelog":            pkg.Changelog,
			"is_force":             pkg.IsForce,
			"upgrade_id":           firstFW.ID,
			"is_admin_push":        true,
		})
		return
	}

	// 回退到旧的单固件检查逻辑
	du, fw, err := h.otaService.CheckPendingUpgrade(c.Request.Context(), sn)
	if err == nil && du != nil && fw != nil {
		// 获取该芯片的当前版本（而非合并版本）
		currentChipVersion := ""
		switch fw.TargetChip {
		case "arm":
			currentChipVersion = device.FirmwareArm
		case "esp":
			currentChipVersion = device.FirmwareEsp
		case "dsp":
			currentChipVersion = device.FirmwareDSP
		case "bms":
			currentChipVersion = device.FirmwareBMS
		}
		if currentChipVersion == "" {
			currentChipVersion = du.OldVersion
		}
		response.Success(c, gin.H{
			"has_update":           true,
			"upgrade_mode":         "single",
			"device_model":         device.Model,
			"current_main_version": device.MainVersion,
			"firmware_id":          fw.ID,
			"hardware_versions":    fw.HardwareVersions,
			"main_version":         fw.MainVersion,
			"version":              fw.Version,
			"target_chip":          fw.TargetChip,
			"current_version":      currentChipVersion,
			"download_url":         h.otaService.BuildDownloadURL(fw.FileURL),
			"file_name":            fw.Model + "_" + fw.Version + ".bin",
			"file_size":            fw.FileSize,
			"file_md5":             fw.FileMD5,
			"file_sha256":          fw.FileSHA256,
			"security_version":     fw.SecurityVersion,
			"release_signature":    fw.ReleaseSignature,
			"changelog":            fw.Changelog,
			"is_force":             fw.IsForce,
			"upgrade_id":           du.ID,
			"is_admin_push":        true,
		})
		return
	}

	// 没有待执行的升级任务，检查是否有已发布的升级包
	packages, _ := h.otaService.GetAvailablePackagesForDevice(c.Request.Context(), sn, 0)
	if len(packages) > 0 {
		// 有已发布的升级包，使用第一个升级包的信息
		firstPkg := packages[0]
		currentVersion := toUserVersion(device.MainVersion)
		latestVersion := firstPkg.UserVersion

		// 比较版本，如果相同则不需要升级
		hasUpdate := currentVersion != latestVersion

		chipsToUpgrade := []map[string]interface{}{}
		chipVersions := map[string]string{
			"arm": device.FirmwareArm,
			"esp": device.FirmwareEsp,
			"dsp": device.FirmwareDSP,
			"bms": device.FirmwareBMS,
		}
		for _, item := range firstPkg.Items {
			// 获取固件信息以构造下载URL
			fw, _ := h.otaService.GetFirmware(c.Request.Context(), item.FirmwareID)
			downloadURL := ""
			fileSize := int64(0)
			fileSHA256 := ""
			var securityVersion uint32
			releaseSignature := ""
			if fw != nil {
				downloadURL = h.otaService.BuildDownloadURL(fw.FileURL)
				fileSize = fw.FileSize
				fileSHA256 = fw.FileSHA256
				securityVersion = fw.SecurityVersion
				releaseSignature = fw.ReleaseSignature
			}
			chipsToUpgrade = append(chipsToUpgrade, map[string]interface{}{
				"hardware_versions": fw.HardwareVersions,
				"chip":              item.TargetChip,
				"current":           chipVersions[item.TargetChip],
				"target":            item.FirmwareVersion,
				"firmware_id":       item.FirmwareID,
				"firmware_version":  item.FirmwareVersion,
				"download_url":      downloadURL,
				"file_size":         fileSize,
				"file_sha256":       fileSHA256,
				"security_version":  securityVersion,
				"release_signature": releaseSignature,
			})
		}

		// 构建返回消息
		message := "有可用的升级包"
		if !hasUpdate {
			message = "当前已是最新版本"
		}

		response.Success(c, gin.H{
			"has_update":           hasUpdate,
			"upgrade_mode":         "package",
			"device_model":         device.Model,
			"current_main_version": currentVersion,
			"main_version":         latestVersion,
			"changelog":            firstPkg.UserChangelog,
			"is_force":             firstPkg.IsForce,
			"firmware_arm":         device.FirmwareArm,
			"firmware_esp":         device.FirmwareEsp,
			"firmware_dsp":         device.FirmwareDSP,
			"firmware_bms":         device.FirmwareBMS,
			"chips_to_upgrade":     chipsToUpgrade,
			"available_packages":   packages,
			"message":              message,
		})
		return
	}

	response.Success(c, gin.H{
		"has_update":           false,
		"device_model":         device.Model,
		"current_main_version": device.MainVersion,
		"firmware_arm":         device.FirmwareArm,
		"firmware_esp":         device.FirmwareEsp,
		"firmware_dsp":         device.FirmwareDSP,
		"firmware_bms":         device.FirmwareBMS,
		"message":              "暂无可用更新",
	})
}

// TriggerOTA 触发设备OTA升级（App端调用，创建 source='app' 的升级任务）
func (h *OTAHandler) TriggerOTA(c *gin.Context) {
	var req struct {
		SN        string `json:"sn" binding:"required"`
		PackageID int64  `json:"package_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}
	if !h.ensureDeviceControlScope(c, req.SN) {
		return
	}

	userID := c.GetInt64("user_id")
	taskID, err := h.otaService.TriggerUpgradeFromApp(c.Request.Context(), userID, req.SN, req.PackageID)
	if err != nil {
		log.Printf("[TriggerOTA] error: sn=%s, package_id=%d, err=%v", req.SN, req.PackageID, err)
		if errors.Is(err, service.ErrDeviceAlreadyAtTarget) || errors.Is(err, service.ErrUpgradeAlreadyInProgress) {
			response.Error(c, 409, err.Error())
			return
		}
		response.Error(c, 500, "触发升级失败: "+err.Error())
		return
	}
	response.Success(c, gin.H{"task_id": taskID, "message": "升级已触发"})
}

// ResendUpgradeCommand 重新发送待执行升级的MQTT命令
func (h *OTAHandler) ResendUpgradeCommand(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}

	if !h.ensureDeviceControlScope(c, sn) {
		return
	}

	err := h.otaService.ResendPendingUpgradeCommand(c.Request.Context(), sn)
	if err != nil {
		// 旧「无任务则自动创建包任务」回退已退役
		log.Printf("[ResendUpgradeCommand] error: sn=%s, err=%v", sn, err)
		response.Error(c, 500, "重新发送升级命令失败: "+err.Error())
		return
	}
	response.Success(c, gin.H{"message": "升级命令已重新发送"})
}

// GetDeviceOTAStatus 获取设备当前升级状态
func (h *OTAHandler) GetDeviceOTAStatus(c *gin.Context) {
	sn := c.Param("sn")
	userID := middleware.GetUserID(c)
	if !h.ensureDeviceViewScope(c, sn) {
		return
	}

	var (
		upgrade any
		err     error
	)
	if rawTaskID := c.Query("task_id"); rawTaskID != "" {
		taskID, parseErr := strconv.ParseInt(rawTaskID, 10, 64)
		if parseErr != nil || taskID <= 0 {
			response.Error(c, 400, "task_id 参数无效")
			return
		}
		upgrade, err = h.otaService.GetTaskDeviceStatus(c.Request.Context(), sn, taskID)
	} else {
		upgrade, err = h.otaService.GetLatestTaskDevice(c.Request.Context(), sn)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			response.Success(c, gin.H{"status": "idle", "message": "无升级任务"})
			return
		}
		logger.Error("query OTA device status failed",
			zap.String("device_sn", sn), zap.Int64("user_id", userID), zap.Error(err))
		response.Error(c, 500, "查询升级状态失败")
		return
	}
	if upgrade == nil {
		response.Success(c, gin.H{"status": "idle", "message": "无升级任务"})
		return
	}
	response.Success(c, upgrade)
}

// GetDeviceOTAHistory 获取设备OTA历史
func (h *OTAHandler) GetDeviceOTAHistory(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}
	if !h.ensureDeviceViewScope(c, sn) {
		return
	}
	page := parseInt(c.DefaultQuery("page", "1"))
	pageSize := getPageSize(c, 20)

	history, total, err := h.otaService.GetDeviceOTAHistory(c.Request.Context(), sn, page, pageSize)
	if err != nil {
		response.Error(c, 500, "查询历史失败")
		return
	}
	response.Success(c, gin.H{"items": history, "total": total})
}

// GetAllOTAHistory 获取全设备升级历史（系统管理员查看全部，普通用户按数据权限过滤）
func (h *OTAHandler) GetAllOTAHistory(c *gin.Context) {
	page := parseInt(c.DefaultQuery("page", "1"))
	pageSize := getPageSize(c, 20)

	userID := middleware.GetUserID(c)
	isSystemAdmin := middleware.GetIsSystemAdmin(c)

	history, total, err := h.otaService.GetAllOTAHistory(c.Request.Context(), userID, isSystemAdmin, page, pageSize)
	if err != nil {
		response.Error(c, 500, "查询历史失败")
		return
	}
	response.Success(c, gin.H{"items": history, "total": total})
}

// GetAllFirmware 获取所有固件（不分页，供APP选择）
func (h *OTAHandler) GetAllFirmware(c *gin.Context) {
	list, err := h.otaService.ListFirmware(c.Request.Context(), "")
	if err != nil {
		response.Error(c, 500, "查询固件列表失败")
		return
	}
	response.Success(c, list)
}

// ========== App版本管理 ==========

// CheckAppUpdate 检查App是否有新版本
func (h *OTAHandler) CheckAppUpdate(c *gin.Context) {
	platform := c.Query("platform")
	versionCodeStr := c.DefaultQuery("version_code", "0")

	if platform != "android" && platform != "ios" {
		response.Error(c, 400, "platform 必须是 android 或 ios")
		return
	}

	versionCode := parseInt(versionCodeStr)

	latest, hasUpdate, err := h.otaService.CheckAppUpdate(c.Request.Context(), platform, versionCode, c.Query("installation_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		response.Success(c, gin.H{"has_update": false})
		return
	}
	if err != nil {
		logger.Error("App update lookup failed", zap.Error(err))
		response.InternalError(c, "查询更新失败，请稍后重试")
		return
	}

	result := gin.H{
		"has_update":            hasUpdate,
		"latest_version_code":   latest.VersionCode,
		"latest_version_name":   latest.VersionName,
		"download_url":          h.otaService.BuildAppDownloadURL(latest.DownloadURL),
		"file_size":             latest.FileSize,
		"file_md5":              latest.FileMD5,
		"file_sha256":           latest.FileSHA256,
		"package_name":          latest.PackageName,
		"min_sdk":               latest.MinSDK,
		"target_sdk":            latest.TargetSDK,
		"changelog":             latest.Changelog,
		"is_force":              latest.IsForce,
		"min_supported_version": latest.MinSupportedVersion,
		"should_force_update":   hasUpdate && (latest.IsForce || (latest.MinSupportedVersion > 0 && versionCode < latest.MinSupportedVersion)),
	}
	if hasUpdate && platform == "android" && c.Query("delta_format") == "csad1" {
		result["background_eligible"] = latest.RolloutPercentage == 100
		if patch := loadAppDelta(filepath.Join(firmwareUploadDir(), filepath.FromSlash(appPackageSubdir)), latest, versionCode); patch != nil {
			patch.DownloadURL = h.otaService.BuildAppDownloadURL(patch.DownloadURL)
			result["delta"] = patch
		}
	}
	response.Success(c, result)
}

// GetLatestAppRelease 公开下载页只展示全量发布的稳定版本。
func (h *OTAHandler) GetLatestAppRelease(c *gin.Context) {
	platform := strings.ToLower(strings.TrimSpace(c.DefaultQuery("platform", "android")))
	if platform != "android" && platform != "ios" {
		response.Error(c, 400, "platform 必须是 android 或 ios")
		return
	}

	latest, err := h.otaService.GetLatestAppVersion(c.Request.Context(), platform)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		response.InternalError(c, "查询版本失败，请稍后重试")
		return
	}
	if latest == nil {
		response.Success(c, gin.H{"available": false})
		return
	}

	response.Success(c, gin.H{
		"available":    true,
		"platform":     latest.Platform,
		"version_code": latest.VersionCode,
		"version_name": latest.VersionName,
		"download_url": h.otaService.BuildAppDownloadURL(latest.DownloadURL),
		"file_name":    latest.FileName,
		"file_size":    latest.FileSize,
		"file_sha256":  latest.FileSHA256,
		"package_name": latest.PackageName,
		"min_sdk":      latest.MinSDK,
		"target_sdk":   latest.TargetSDK,
		"changelog":    latest.Changelog,
		"is_force":     latest.IsForce,
		"published_at": latest.CreatedAt,
	})
}

// CreateAppVersion 创建App版本（管理员）。
//
// 支持两种提交方式：
//   - multipart/form-data：直接上传 Android 安装包，版本号、包名、体积与
//     SHA-256 全部由服务端从 APK 本体解析，管理员只需填写发布业务参数；
//   - application/json：旧的元数据直填方式，保留以兼容既有脚本与 iOS 渠道。
func (h *OTAHandler) CreateAppVersion(c *gin.Context) {
	if c.ContentType() == "multipart/form-data" {
		h.createAppVersionFromPackage(c)
		return
	}

	var req struct {
		Platform            string `json:"platform" binding:"required"`
		VersionCode         int    `json:"version_code" binding:"required"`
		VersionName         string `json:"version_name" binding:"required"`
		DownloadURL         string `json:"download_url"`
		FileSize            int64  `json:"file_size"`
		FileMD5             string `json:"file_md5"`
		Changelog           string `json:"changelog"`
		IsForce             bool   `json:"is_force"`
		MinSupportedVersion int    `json:"min_supported_version"`
		RolloutPercentage   int    `json:"rollout_percentage"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "参数错误: "+err.Error())
		return
	}

	if req.Platform != "android" && req.Platform != "ios" {
		response.Error(c, 400, "platform 必须是 android 或 ios")
		return
	}

	if req.RolloutPercentage < 0 || req.RolloutPercentage > 100 {
		response.Error(c, 400, "灰度比例需在0-100之间")
		return
	}

	v := &model.AppVersion{
		Platform:            req.Platform,
		VersionCode:         req.VersionCode,
		VersionName:         req.VersionName,
		DownloadURL:         req.DownloadURL,
		FileSize:            req.FileSize,
		FileMD5:             req.FileMD5,
		Changelog:           req.Changelog,
		IsForce:             req.IsForce,
		MinSupportedVersion: req.MinSupportedVersion,
		RolloutPercentage:   req.RolloutPercentage,
		CreatedBy:           middleware.GetUserID(c),
	}

	if err := h.otaService.CreateAppVersion(c.Request.Context(), v); err != nil {
		log.Printf("[CreateAppVersion] error: %v", err)
		response.Error(c, 500, "创建版本失败")
		return
	}

	h.logOTAAuditTyped(c, "app_version_create", "app_version",
		fmt.Sprintf("%d", v.ID),
		fmt.Sprintf(`{"platform":%q,"version_name":%q,"version_code":%d,"rollout_percentage":%d}`,
			req.Platform, req.VersionName, req.VersionCode, req.RolloutPercentage))
	h.notifyAppRelease(c, v)
	h.refreshAppReleaseCache()
	response.Success(c, v)
}

func parseAppRollout(raw string) (int, bool) {
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= 0 && n <= 100
}

// createAppVersionFromPackage 上传 APK 并落库：安装包元数据以文件本体为准。
func (h *OTAHandler) createAppVersionFromPackage(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAppPackageSize)

	percentage, valid := parseAppRollout(c.DefaultPostForm("rollout_percentage", "0"))
	if !valid {
		response.Error(c, 400, "灰度比例需在0-100之间")
		return
	}
	platform := strings.ToLower(strings.TrimSpace(c.PostForm("platform")))
	if platform == "" {
		platform = "android"
	}
	if platform != "android" {
		response.Error(c, 400, "当前仅支持上传 Android 安装包（APK）")
		return
	}

	file, err := c.FormFile("file")
	if err != nil {
		response.Error(c, 400, "请选择安装包文件")
		return
	}
	if file.Size <= 0 || file.Size > maxAppPackageSize {
		response.Error(c, 400, "安装包大小必须在 1 字节到 200 MiB 之间")
		return
	}

	tmpPath, err := stageUploadedFile(c, file)
	if err != nil {
		response.Error(c, 500, "保存文件失败")
		return
	}
	defer func() { _ = os.Remove(tmpPath) }()

	f, err := os.Open(tmpPath)
	if err != nil {
		response.Error(c, 500, "读取文件失败")
		return
	}

	meta, err := apkmeta.FromAPK(f, file.Size)
	if err != nil {
		_ = f.Close()
		response.Error(c, 400, "安装包解析失败: "+err.Error())
		return
	}
	if meta.VersionCode <= 0 || strings.TrimSpace(meta.VersionName) == "" {
		_ = f.Close()
		response.Error(c, 400, "安装包缺少 versionCode 或 versionName，请确认是否为正式签名的 APK")
		return
	}

	sha256Hex, fileSize, err := hashFileSHA256(f)
	_ = f.Close()
	if err != nil {
		response.Error(c, 500, "计算文件摘要失败")
		return
	}

	filename := fmt.Sprintf("%s-%s-%d-%d.apk",
		sanitizeFileNamePart(meta.PackageName),
		sanitizeFileNamePart(meta.VersionName),
		meta.VersionCode,
		time.Now().UnixNano())

	dstDir := filepath.Join(firmwareUploadDir(), filepath.FromSlash(appPackageSubdir))
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		response.Error(c, 500, "创建安装包目录失败")
		return
	}
	dstPath := filepath.Join(dstDir, filename)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		response.Error(c, 500, "保存文件失败")
		return
	}
	keepFile := false
	defer func() {
		if !keepFile {
			_ = os.Remove(dstPath)
		}
	}()

	v := &model.AppVersion{
		Platform:            platform,
		VersionCode:         int(meta.VersionCode),
		VersionName:         meta.VersionName,
		DownloadURL:         fmt.Sprintf("/firmware/%s/%s", appPackageSubdir, filename),
		FileSize:            fileSize,
		FileSHA256:          sha256Hex,
		PackageName:         meta.PackageName,
		FileName:            filename,
		MinSDK:              meta.MinSDK,
		TargetSDK:           meta.TargetSDK,
		Changelog:           c.PostForm("changelog"),
		IsForce:             c.PostForm("is_force") == "true",
		MinSupportedVersion: parseInt(c.PostForm("min_supported_version")),
		RolloutPercentage:   percentage,
		CreatedBy:           middleware.GetUserID(c),
	}

	if err := h.otaService.CreateAppVersion(c.Request.Context(), v); err != nil {
		log.Printf("[CreateAppVersion] error: %v", err)
		response.Error(c, 500, "创建版本失败")
		return
	}
	keepFile = true
	h.buildAppDeltas(c.Request.Context(), v, dstDir)

	h.logOTAAuditTyped(c, "app_version_upload", "app_version",
		fmt.Sprintf("%d", v.ID),
		fmt.Sprintf(`{"platform":%q,"version_name":%q,"version_code":%d,"file_size":%d,"rollout_percentage":%d}`,
			v.Platform, v.VersionName, v.VersionCode, v.FileSize, v.RolloutPercentage))
	h.notifyAppRelease(c, v)
	h.refreshAppReleaseCache()
	response.Success(c, v)
}

// Push recipients are users, not installations. Only broadcast public releases.
// Staged installations learn about their eligible upgrade via /app/check.
func (h *OTAHandler) notifyAppRelease(c *gin.Context, v *model.AppVersion) {
	if h.jpushService == nil || v.RolloutPercentage != 100 || v.IsRolledBack {
		return
	}
	content := "v" + v.VersionName
	if note := []rune(v.Changelog); len(note) > 100 {
		content += ": " + string(note[:100]) + "…"
	} else if len(note) > 0 {
		content += ": " + v.Changelog
	}
	h.jpushService.SendBroadcastAsync(c.Request.Context(), "APP新版本发布", content, map[string]string{"notify_type": "app_update"})
}

// ListAppVersions 列出App版本（管理员）
func (h *OTAHandler) ListAppVersions(c *gin.Context) {
	platform := c.Query("platform")
	list, err := h.otaService.ListAppVersions(c.Request.Context(), platform)
	if err != nil {
		response.Error(c, 500, "查询版本列表失败")
		return
	}
	// download_url 在库内以相对路径保存，对外统一补全下载域名，
	// 使更换下载域名后历史版本无需回填。App 版本记录用 App 下载域。
	for i := range list {
		list[i].DownloadURL = h.otaService.BuildAppDownloadURL(list[i].DownloadURL)
	}
	response.Success(c, list)
}

// DeleteAppVersion 删除App版本（管理员）
func (h *OTAHandler) DeleteAppVersion(c *gin.Context) {
	id := parseInt(c.Param("id"))
	if id == 0 {
		response.Error(c, 400, "无效的ID")
		return
	}
	if err := h.otaService.DeleteAppVersion(c.Request.Context(), int64(id)); err != nil {
		response.Error(c, 500, "删除失败")
		return
	}
	h.logOTAAuditTyped(c, "app_version_delete", "app_version", fmt.Sprintf("%d", id), "delete app version")
	h.refreshAppReleaseCache()
	response.SuccessWithMessage(c, "删除成功", nil)
}

// UpdateAppVersionRollout 更新App版本灰度比例
func (h *OTAHandler) UpdateAppVersionRollout(c *gin.Context) {
	id := parseInt(c.Param("id"))
	if id == 0 {
		response.Error(c, 400, "无效的ID")
		return
	}
	var req struct {
		Percentage int `json:"percentage"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Percentage < 0 || req.Percentage > 100 {
		response.Error(c, 400, "灰度比例需在0-100之间")
		return
	}
	if err := h.otaService.UpdateAppVersionRollout(c.Request.Context(), int64(id), req.Percentage); err != nil {
		response.Error(c, 500, "更新失败")
		return
	}
	h.logOTAAuditTyped(c, "app_version_rollout", "app_version", fmt.Sprintf("%d", id),
		fmt.Sprintf(`{"percentage":%d}`, req.Percentage))
	h.refreshAppReleaseCache()
	response.SuccessWithMessage(c, "灰度比例已更新", nil)
}

// RollbackAppVersion 回滚App版本
func (h *OTAHandler) RollbackAppVersion(c *gin.Context) {
	id := parseInt(c.Param("id"))
	if id == 0 {
		response.Error(c, 400, "无效的ID")
		return
	}
	if err := h.otaService.RollbackAppVersion(c.Request.Context(), int64(id)); err != nil {
		response.Error(c, 500, "回滚失败")
		return
	}
	h.logOTAAuditTyped(c, "app_version_rollback", "app_version", fmt.Sprintf("%d", id), "rollback app version")
	h.refreshAppReleaseCache()
	response.SuccessWithMessage(c, "版本已回滚", nil)
}

// RestoreAppVersion 恢复已回滚的App版本
func (h *OTAHandler) RestoreAppVersion(c *gin.Context) {
	id := parseInt(c.Param("id"))
	if id == 0 {
		response.Error(c, 400, "无效的ID")
		return
	}
	var req struct {
		Percentage int `json:"percentage"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Percentage < 0 || req.Percentage > 100 {
		response.Error(c, 400, "灰度比例需在0-100之间")
		return
	}
	if err := h.otaService.RestoreAppVersion(c.Request.Context(), int64(id), req.Percentage); err != nil {
		response.Error(c, 500, "恢复失败")
		return
	}
	h.logOTAAuditTyped(c, "app_version_restore", "app_version", fmt.Sprintf("%d", id),
		fmt.Sprintf(`{"percentage":%d}`, req.Percentage))
	h.refreshAppReleaseCache()
	response.SuccessWithMessage(c, "版本已恢复", nil)
}

// ========== 升级包管理 ==========

// CreateUpgradePackage 创建升级包
func (h *OTAHandler) CreateUpgradePackage(c *gin.Context) {
	respondLegacyPackageRetired(c)
	return
	/*
		var req struct {
			Model          string  `json:"model" binding:"required"`
			FirmwareIDs    []int64 `json:"firmware_ids" binding:"required"`
			Changelog      string  `json:"changelog"`
			IsForce        bool    `json:"is_force"`
			UserVersion    string  `json:"user_version"`
			UserChangelog  string  `json:"user_changelog"`
			RolloutType    string  `json:"rollout_type"`
			RolloutTargets string  `json:"rollout_targets"`
			IsPublished    bool    `json:"is_published"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.Error(c, 400, "invalid request: "+err.Error())
			return
		}
		if req.RolloutType == "" {
			req.RolloutType = "all"
		}

		userID := c.GetInt64("user_id")
		createdPkg, err := h.otaService.CreateUpgradePackage(c.Request.Context(), &service.CreatePackageReq{
			Model:          req.Model,
			FirmwareIDs:    req.FirmwareIDs,
			Changelog:      req.Changelog,
			IsForce:        req.IsForce,
			UserVersion:    req.UserVersion,
			UserChangelog:  req.UserChangelog,
			RolloutType:    req.RolloutType,
			RolloutTargets: req.RolloutTargets,
			IsPublished:    req.IsPublished,
			CreatedBy:      userID,
		})
		if err != nil {
			log.Printf("[CreateUpgradePackage] error: %v", err)
			// (model, main_version) 唯一键冲突: 通常是并发重复提交，新版本号已被占用
			if strings.Contains(err.Error(), "uq_package_model_version") {
				response.Error(c, 400, "该型号刚刚已创建过相同主版本号的升级包，请刷新升级包列表后使用")
				return
			}
			response.Error(c, 500, "创建升级包失败: "+err.Error())
			return
		}
		response.SuccessWithMessage(c, "升级包创建成功", createdPkg)
	*/
}

// ListUpgradePackages 升级包列表
func (h *OTAHandler) ListUpgradePackages(c *gin.Context) {
	modelFilter := c.Query("model")
	list, err := h.otaService.ListUpgradePackages(c.Request.Context(), modelFilter)
	if err != nil {
		response.Error(c, 500, "查询升级包列表失败")
		return
	}
	response.Success(c, list)
}

// GetUpgradePackage 升级包详情
func (h *OTAHandler) GetUpgradePackage(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	pkg, err := h.otaService.GetUpgradePackage(c.Request.Context(), id)
	if err != nil {
		response.Error(c, 404, "升级包不存在")
		return
	}
	response.Success(c, pkg)
}

// DeleteUpgradePackage 删除升级包
func (h *OTAHandler) DeleteUpgradePackage(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	if err := h.otaService.DeleteUpgradePackage(c.Request.Context(), id); err != nil {
		response.Error(c, 500, "删除升级包失败")
		return
	}
	response.SuccessWithMessage(c, "升级包已删除", nil)
}

// UpdateUpgradePackage 更新升级包（用户可见信息）
func (h *OTAHandler) UpdateUpgradePackage(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	var req struct {
		UserVersion   *string `json:"user_version"`
		UserChangelog *string `json:"user_changelog"`
		Changelog     *string `json:"changelog"`
		IsForce       *bool   `json:"is_force"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "参数错误")
		return
	}
	if err := h.otaService.UpdateUpgradePackage(c.Request.Context(), id, req.UserVersion, req.UserChangelog, req.Changelog, req.IsForce); err != nil {
		response.Error(c, 500, "更新失败")
		return
	}
	response.SuccessWithMessage(c, "更新成功", nil)
}

// PublishPackage 发布升级包
func (h *OTAHandler) PublishPackage(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	var req service.PublishPackageReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "参数错误")
		return
	}
	if err := h.otaService.PublishPackage(c.Request.Context(), id, req); err != nil {
		log.Printf("[PublishPackage] error: package_id=%d, err=%v", id, err)
		response.Error(c, 500, "发布失败: "+err.Error())
		return
	}
	response.Success(c, gin.H{"message": "发布成功"})
}

// PushPackageUpgrade 推送升级包
func (h *OTAHandler) PushPackageUpgrade(c *gin.Context) {
	var req struct {
		PackageID      int64    `json:"package_id" binding:"required"`
		DeviceSNs      []string `json:"device_sns" binding:"required"`
		Immediate      bool     `json:"immediate"`
		RolloutPercent int      `json:"rollout_percent"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}
	if len(req.DeviceSNs) == 0 {
		response.Error(c, 400, "请选择至少一台设备")
		return
	}

	userID := c.GetInt64("user_id")
	if err := h.otaService.PushPackageUpgrade(c.Request.Context(), &service.PushPackageUpgradeReq{
		PackageID:      req.PackageID,
		DeviceSNs:      req.DeviceSNs,
		PushedBy:       userID,
		Immediate:      req.Immediate,
		RolloutPercent: req.RolloutPercent,
	}); err != nil {
		log.Printf("[PushPackageUpgrade] error: package_id=%d, err=%v", req.PackageID, err)
		response.Error(c, 500, "推送升级包失败: "+err.Error())
		return
	}
	// 通知设备所属用户（按通知偏好过滤：notify_ota / 勿扰 / 邮件渠道）
	h.notifyDevicesUpgrade(c.Request.Context(), req.DeviceSNs)
	response.SuccessWithMessage(c, "升级包已推送", nil)
}

// RollbackPackageUpgrade 回滚升级包
func (h *OTAHandler) RollbackPackageUpgrade(c *gin.Context) {
	id := parseInt(c.Param("id"))
	if id == 0 {
		response.Error(c, 400, "invalid package_id")
		return
	}
	var req struct {
		Immediate bool `json:"immediate"`
	}
	_ = c.ShouldBindJSON(&req)

	userID := c.GetInt64("user_id")
	if err := h.otaService.RollbackPackageUpgrade(c.Request.Context(), int64(id), req.Immediate, userID); err != nil {
		response.Error(c, 500, "回滚失败: "+err.Error())
		return
	}
	response.SuccessWithMessage(c, "回滚指令已发送", nil)
}

// GetPackageUpgradeDetails 获取升级包的设备升级详情
func (h *OTAHandler) GetPackageUpgradeDetails(c *gin.Context) {
	packageID := parseInt(c.Param("id"))
	if packageID == 0 {
		response.Error(c, 400, "invalid package_id")
		return
	}
	details, err := h.otaService.GetPackageUpgradesByPackageID(c.Request.Context(), int64(packageID))
	if err != nil {
		response.Error(c, 500, "查询升级详情失败")
		return
	}
	response.Success(c, details)
}

// ========== 升级任务管理 ==========

// Keep the legacy full-cohort default only for an omitted field. Explicit null,
// zero and malformed percentages must never expand a task to all devices.
func taskRolloutPercent(raw json.RawMessage) (int, error) {
	if len(raw) == 0 {
		return 100, nil
	}
	var percent int
	if err := json.Unmarshal(raw, &percent); err != nil || percent < 1 || percent > 100 {
		return 0, service.ErrInvalidTaskRollout
	}
	return percent, nil
}

// CreateUpgradeTask 创建升级任务
func (h *OTAHandler) CreateUpgradeTask(c *gin.Context) {
	var req struct {
		Name           string          `json:"name"`
		TaskType       string          `json:"task_type" binding:"required"`
		FirmwareID     *int64          `json:"firmware_id"`
		PackageID      *int64          `json:"package_id"`
		Model          string          `json:"model"`
		DeviceSNs      []string        `json:"device_sns" binding:"required"`
		ExecuteMode    string          `json:"execute_mode"`
		ScheduledAt    string          `json:"scheduled_at"`
		RolloutPercent json.RawMessage `json:"rollout_percent"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}
	if req.TaskType == model.TaskTypePackage {
		respondLegacyPackageRetired(c)
		return
	}
	if len(req.DeviceSNs) == 0 {
		response.Error(c, 400, "请至少选择一台设备")
		return
	}
	if req.ExecuteMode == "" {
		req.ExecuteMode = "manual"
	}
	rolloutPercent, err := taskRolloutPercent(req.RolloutPercent)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	var scheduledAt *time.Time
	if req.ExecuteMode == "scheduled" {
		if strings.TrimSpace(req.ScheduledAt) == "" {
			response.Error(c, 400, "scheduled_at is required for scheduled execution")
			return
		}
		t, err := time.Parse("2006-01-02T15:04:05Z07:00", req.ScheduledAt)
		if err != nil {
			t, err = time.Parse("2006-01-02 15:04:05", req.ScheduledAt)
		}
		if err != nil {
			response.Error(c, 400, "scheduled_at format must be RFC3339 or YYYY-MM-DD HH:mm:ss")
			return
		}
		if !t.After(time.Now()) {
			response.Error(c, 400, "scheduled_at must be in the future")
			return
		}
		scheduledAt = &t
	}

	userID := c.GetInt64("user_id")
	task, err := h.otaService.CreateUpgradeTask(c.Request.Context(), &service.CreateUpgradeTaskReq{
		Name:           req.Name,
		TaskType:       req.TaskType,
		FirmwareID:     req.FirmwareID,
		PackageID:      req.PackageID,
		Model:          req.Model,
		DeviceSNs:      req.DeviceSNs,
		ExecuteMode:    req.ExecuteMode,
		ScheduledAt:    scheduledAt,
		RolloutPercent: rolloutPercent,
		CreatedBy:      userID,
	})
	if err != nil {
		if errors.Is(err, service.ErrInvalidTaskRollout) || errors.Is(err, service.ErrEmptyTaskRollout) {
			response.BadRequest(c, err.Error())
			return
		}
		log.Printf("[CreateUpgradeTask] error: %v", err)
		response.Error(c, 500, "创建升级任务失败: "+err.Error())
		return
	}
	taskID := ""
	if task != nil {
		taskID = fmt.Sprintf("%d", task.ID)
	}
	h.logOTAAuditTyped(c, "upgrade_task_create", "upgrade_task", taskID,
		fmt.Sprintf(`{"name":%q,"device_count":%d,"execute_mode":%q,"rollout_percent":%d,"firmware_id":%v}`,
			req.Name, len(req.DeviceSNs), req.ExecuteMode, rolloutPercent, req.FirmwareID))
	response.Success(c, task)
}

// ListUpgradeTasks 升级任务列表
func (h *OTAHandler) ListUpgradeTasks(c *gin.Context) {
	page := parseInt(c.DefaultQuery("page", "1"))
	pageSize := getPageSize(c, 20)
	if pageSize > 100 {
		pageSize = 100
	}
	statusFilter := c.Query("status")
	tasks, total, err := h.otaService.ListUpgradeTasks(c.Request.Context(), page, pageSize, statusFilter)
	if err != nil {
		response.Error(c, 500, "查询升级任务列表失败")
		return
	}
	response.Success(c, gin.H{"items": tasks, "total": total})
}

// GetUpgradeTask 获取升级任务详情
func (h *OTAHandler) GetUpgradeTask(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	task, err := h.otaService.GetUpgradeTask(c.Request.Context(), id)
	if err != nil {
		response.Error(c, 404, "任务不存在")
		return
	}
	response.Success(c, task)
}

// GetUpgradeTaskDevices 获取任务下设备升级详情
func (h *OTAHandler) GetUpgradeTaskDevices(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	devices, err := h.otaService.GetUpgradeTaskDevices(c.Request.Context(), id)
	if err != nil {
		response.Error(c, 500, "查询设备升级详情失败")
		return
	}
	response.Success(c, gin.H{"items": devices})
}

// ExecuteUpgradeTask 手动执行任务
func (h *OTAHandler) ExecuteUpgradeTask(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	if err := h.otaService.ExecuteTask(c.Request.Context(), id); err != nil {
		response.Error(c, 500, "执行任务失败: "+err.Error())
		return
	}
	h.logOTAAuditTyped(c, "upgrade_task_execute", "upgrade_task", fmt.Sprintf("%d", id), "execute upgrade task")
	response.SuccessWithMessage(c, "任务已执行", nil)
}

// CancelUpgradeTask 取消任务
func (h *OTAHandler) CancelUpgradeTask(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	if err := h.otaService.CancelTask(c.Request.Context(), id); err != nil {
		response.Error(c, 500, "取消任务失败: "+err.Error())
		return
	}
	h.logOTAAuditTyped(c, "upgrade_task_cancel", "upgrade_task", fmt.Sprintf("%d", id), "cancel upgrade task")
	response.SuccessWithMessage(c, "任务已取消", nil)
}

// RetryUpgradeTask 重试失败设备
func (h *OTAHandler) RetryUpgradeTask(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	if err := h.otaService.RetryTaskFailed(c.Request.Context(), id); err != nil {
		response.Error(c, 500, "重试失败: "+err.Error())
		return
	}
	h.logOTAAuditTyped(c, "upgrade_task_retry", "upgrade_task", fmt.Sprintf("%d", id), "retry failed devices")
	response.SuccessWithMessage(c, "已重试", nil)
}

// DeleteUpgradeTask 删除任务
func (h *OTAHandler) DeleteUpgradeTask(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	if err := h.otaService.DeleteUpgradeTask(c.Request.Context(), id); err != nil {
		response.Error(c, 500, "删除失败: "+err.Error())
		return
	}
	h.logOTAAuditTyped(c, "upgrade_task_delete", "upgrade_task", fmt.Sprintf("%d", id), "delete upgrade task")
	response.SuccessWithMessage(c, "任务已删除", nil)
}

// GetTaskStats 获取任务统计
func (h *OTAHandler) GetTaskStats(c *gin.Context) {
	userID := middleware.GetUserID(c)
	tz := getUserTimezone(c.Request.Context(), h.db, userID)
	pending, running, todayCompleted, failed, err := h.otaService.GetTaskStats(c.Request.Context(), tz)
	if err != nil {
		response.Error(c, 500, "查询统计失败")
		return
	}
	response.Success(c, gin.H{
		"pending":         pending,
		"running":         running,
		"today_completed": todayCompleted,
		"failed":          failed,
	})
}

type localOTAResultRequest struct {
	Status      string `json:"status"`
	FirmwareID  int64  `json:"firmware_id"`
	TargetChip  string `json:"target_chip" binding:"required"`
	NewVersion  string `json:"new_version"`
	MainVersion string `json:"main_version"`
}

func (r localOTAResultRequest) succeeded() bool {
	// Existing App versions report only target/version/id after device readback.
	return (r.Status == "" || r.Status == "success") && strings.TrimSpace(r.NewVersion) != ""
}

// ReportLocalOTAResult 本地OTA完成后，App上报新版本号
func (h *OTAHandler) ReportLocalOTAResult(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}
	if !h.ensureDeviceControlScope(c, sn) {
		return
	}

	var req localOTAResultRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request")
		return
	}

	validChips := map[string]bool{"arm": true, "esp": true, "dsp": true, "bms": true}
	if !validChips[req.TargetChip] {
		response.Error(c, 400, "invalid target_chip")
		return
	}

	ctx := c.Request.Context()

	if req.succeeded() {
		userID := c.GetInt64("user_id")
		taskID, err := h.otaService.ReportLocalOTAResult(ctx, userID, sn, req.TargetChip, req.NewVersion, req.MainVersion, req.FirmwareID)
		if err != nil {
			logger.Warn("local OTA result rejected", zap.String("sn", sn), zap.String("chip", req.TargetChip), zap.Error(err))
			response.Error(c, 409, "本地升级结果未同步: "+err.Error())
			return
		}
		response.Success(c, gin.H{"status": "ok", "task_id": taskID})
		return
	}

	response.Success(c, gin.H{"status": "ok"})
}

// AppListUpgradePackages APP端查询升级包列表（过滤敏感字段）
func (h *OTAHandler) AppListUpgradePackages(c *gin.Context) {
	modelFilter := c.Query("model")
	// model 为空时返回全部已发布包（前端可再过滤），避免 400 死路

	list, err := h.otaService.ListUpgradePackages(c.Request.Context(), modelFilter)
	if err != nil {
		response.Error(c, 500, "查询升级包列表失败")
		return
	}

	// 只返回 App 端需要的信息：items 携带下载元数据（firmware_id/download_url 等），
	// 支撑固件库「按型号浏览 + 下载到本地」；仍仅返回已发布包
	response.Success(c, buildAppUpgradePackagesPayload(list, h.otaService.BuildDownloadURL))
}

// buildAppUpgradePackagesPayload 将升级包列表序列化为 App 端响应体：
// 仅保留已发布包，items 携带下载元数据。抽出纯函数便于单测。
func buildAppUpgradePackagesPayload(list []model.UpgradePackage, buildURL func(string) string) gin.H {
	type safeItem struct {
		TargetChip       string `json:"target_chip"`
		FirmwareVersion  string `json:"firmware_version"`
		FirmwareID       int64  `json:"firmware_id"`
		DownloadURL      string `json:"download_url"`
		FileName         string `json:"file_name"`
		FileSize         int64  `json:"file_size"`
		FileMD5          string `json:"file_md5"`
		FileSHA256       string `json:"file_sha256"`
		SecurityVersion  uint32 `json:"security_version"`
		ReleaseSignature string `json:"release_signature"`
		// App 预下载时持久化，近场升级据此做通道门控；
		// 未知目标省略该字段，App 侧对 ESP/ARM 维持旧兼容语义
		SupportedChannels []string `json:"supported_channels,omitempty"`
		HardwareVersions  []string `json:"hardware_versions"`
	}
	type safePackage struct {
		ID            int64      `json:"id"`
		MainVersion   string     `json:"main_version"`
		UserVersion   string     `json:"user_version"`
		UserChangelog string     `json:"user_changelog"`
		IsForce       bool       `json:"is_force"`
		Model         string     `json:"model"`
		Changelog     string     `json:"changelog"`
		CreatedAt     string     `json:"created_at"`
		Items         []safeItem `json:"items"`
	}

	packages := make([]safePackage, 0, len(list))
	for _, pkg := range list {
		// App 端仅可见已发布包（未发布包仅管理后台可见）
		if !pkg.IsPublished {
			continue
		}
		items := make([]safeItem, 0, len(pkg.Items))
		for _, item := range pkg.Items {
			items = append(items, safeItem{
				TargetChip:        item.TargetChip,
				FirmwareVersion:   item.FirmwareVersion,
				FirmwareID:        item.FirmwareID,
				DownloadURL:       buildURL(item.FileURL),
				FileName:          item.TargetChip + "_" + item.FirmwareVersion + ".bin",
				FileSize:          item.FileSize,
				FileMD5:           item.FileMD5,
				FileSHA256:        item.FileSHA256,
				SecurityVersion:   item.SecurityVersion,
				ReleaseSignature:  item.ReleaseSignature,
				SupportedChannels: supportedChannelsForTarget(item.TargetChip),
				HardwareVersions:  append([]string{}, item.HardwareVersions...),
			})
		}
		packages = append(packages, safePackage{
			ID:            pkg.ID,
			MainVersion:   pkg.MainVersion,
			UserVersion:   pkg.UserVersion,
			UserChangelog: pkg.UserChangelog,
			IsForce:       pkg.IsForce,
			Model:         pkg.Model,
			Changelog:     pkg.Changelog,
			CreatedAt:     pkg.CreatedAt.Format(time.RFC3339),
			Items:         items,
		})
	}

	return gin.H{"packages": packages}
}

// supportedChannelsForTarget 返回模块可用的传输通道；目标不合法时返回 nil
// （JSON 中省略），App 侧据此维持 ESP/ARM 旧记录兼容语义。
func supportedChannelsForTarget(target string) []string {
	t, err := service.NormalizeFirmwareTarget(target)
	if err != nil {
		return nil
	}
	return service.FirmwareSupportedChannels(t)
}

// AppInstallPackage APP端安装指定升级包
func (h *OTAHandler) AppInstallPackage(c *gin.Context) {
	var req struct {
		SN        string `json:"sn" binding:"required"`
		PackageID int64  `json:"package_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}

	if !h.ensureDeviceControlScope(c, req.SN) {
		return
	}
	userID := c.GetInt64("user_id")

	if err := h.otaService.PushPackageUpgrade(c.Request.Context(), &service.PushPackageUpgradeReq{
		PackageID: req.PackageID,
		DeviceSNs: []string{req.SN},
		PushedBy:  userID,
		Immediate: true,
	}); err != nil {
		log.Printf("[AppInstallPackage] error: sn=%s, package_id=%d, err=%v", req.SN, req.PackageID, err)
		response.Error(c, 500, "安装升级包失败: "+err.Error())
		return
	}

	response.SuccessWithMessage(c, "升级包已推送", nil)
}

// GetDevicePackageUpgradeInfo 获取设备在指定升级包下的各芯片升级进度
func (h *OTAHandler) GetDevicePackageUpgradeInfo(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}
	packageID := parseID(c.Param("packageId"))
	if packageID <= 0 {
		response.Error(c, 400, "无效的升级包ID")
		return
	}

	if !h.ensureDeviceViewScope(c, sn) {
		return
	}

	info, err := h.otaService.GetDevicePackageUpgradeInfo(c.Request.Context(), sn, int64(packageID))
	if err != nil {
		response.Error(c, 500, "查询升级进度失败: "+err.Error())
		return
	}
	response.Success(c, info)
}

// ListDeviceUpgradePackages 通过设备SN查询可用的升级包列表
func (h *OTAHandler) ListDeviceUpgradePackages(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}

	if !h.ensureDeviceViewScope(c, sn) {
		return
	}

	// 获取设备信息以确定型号和当前芯片版本
	device, err := h.otaService.GetDeviceBySN(c.Request.Context(), sn)
	if err != nil || device == nil {
		response.Error(c, 404, "设备不存在")
		return
	}

	list, err := h.otaService.GetAvailablePackagesForDevice(c.Request.Context(), sn, middleware.GetUserID(c))
	if err != nil {
		response.Error(c, 500, "查询升级包列表失败")
		return
	}

	// 获取设备当前各芯片版本用于对比
	chipVersions := device.ChipVersions()

	type chipItem struct {
		TargetChip      string `json:"target_chip"`
		FirmwareVersion string `json:"firmware_version"`
		CurrentVersion  string `json:"current_version"`
	}
	type packageInfo struct {
		ID          int64      `json:"id"`
		MainVersion string     `json:"main_version"`
		Model       string     `json:"model"`
		Changelog   string     `json:"changelog"`
		CreatedAt   string     `json:"created_at"`
		Items       []chipItem `json:"items"`
	}

	packages := make([]packageInfo, 0, len(list))
	for _, pkg := range list {
		// App 端仅可见已发布包（未发布包仅管理后台可见）
		if !pkg.IsPublished {
			continue
		}
		items := make([]chipItem, 0, len(pkg.Items))
		for _, item := range pkg.Items {
			items = append(items, chipItem{
				TargetChip:      item.TargetChip,
				FirmwareVersion: item.FirmwareVersion,
				CurrentVersion:  chipVersions[item.TargetChip],
			})
		}
		packages = append(packages, packageInfo{
			ID:          pkg.ID,
			MainVersion: pkg.MainVersion,
			Model:       pkg.Model,
			Changelog:   pkg.Changelog,
			CreatedAt:   pkg.CreatedAt.Format(time.RFC3339),
			Items:       items,
		})
	}

	response.Success(c, gin.H{
		"device_sn":            sn,
		"device_model":         device.Model,
		"current_main_version": device.MainVersion,
		"packages":             packages,
	})
}

// GetDevicesByFirmware 按固件版本查询正在使用该版本的设备（管理端）
func (h *OTAHandler) GetDevicesByFirmware(c *gin.Context) {
	deviceModel := c.Query("model")
	targetChip := c.Query("target_chip")
	version := c.Query("version")
	var firmware *model.Firmware
	if rawID := c.Query("firmware_id"); rawID != "" {
		id, parseErr := strconv.ParseInt(rawID, 10, 64)
		if parseErr != nil || id <= 0 {
			response.Error(c, 400, "固件 ID 无效")
			return
		}
		var loadErr error
		firmware, loadErr = h.otaService.GetFirmware(c.Request.Context(), id)
		if loadErr != nil {
			response.Error(c, 404, "固件不存在")
			return
		}
		deviceModel, targetChip, version = firmware.Model, firmware.TargetChip, firmware.Version
	}
	if deviceModel == "" || targetChip == "" || version == "" {
		response.Error(c, 400, "model, target_chip, version 均为必填参数")
		return
	}

	validChips := map[string]bool{"arm": true, "esp": true, "dsp": true, "bms": true}
	if !validChips[targetChip] {
		response.Error(c, 400, "invalid target_chip")
		return
	}

	devices, err := h.otaService.GetDevicesByFirmwareVersion(c.Request.Context(), deviceModel, targetChip, version)
	if err != nil {
		response.Error(c, 500, "查询设备列表失败")
		return
	}
	response.Success(c, gin.H{"devices": devices, "total": len(devices)})
}

// ListFirmwareTaskCandidates 升级任务可选设备（含不可升级原因，供创建任务步骤二展示）
func (h *OTAHandler) ListFirmwareTaskCandidates(c *gin.Context) {
	id := parseID(c.Param("id"))
	if id <= 0 {
		response.Error(c, 400, "invalid id")
		return
	}
	plan, systemAdmin, allowed := overviewScope(c, h.db, "device")
	if !allowed {
		return
	}
	result, err := h.otaService.ListTaskCandidates(c.Request.Context(), id, plan, systemAdmin)
	if err != nil {
		response.Error(c, 404, "固件不存在")
		return
	}
	response.Success(c, result)
}

// GetUpgradePackageDevices 按升级包查询已安装/正在安装该升级包的设备（管理端）
func (h *OTAHandler) GetUpgradePackageDevices(c *gin.Context) {
	packageIDStr := c.Query("package_id")
	if packageIDStr == "" {
		response.Error(c, 400, "package_id 必填")
		return
	}
	packageID := parseID(packageIDStr)
	if packageID <= 0 {
		response.Error(c, 400, "invalid package_id")
		return
	}

	status := c.Query("status")

	devices, err := h.otaService.GetDevicesByUpgradePackage(c.Request.Context(), packageID, status)
	if err != nil {
		response.Error(c, 500, "查询设备列表失败")
		return
	}
	response.Success(c, gin.H{"devices": devices, "total": len(devices)})
}

// GetAvailablePackages APP端获取设备可用的已发布升级包列表
func (h *OTAHandler) GetAvailablePackages(c *gin.Context) {
	sn := c.Param("sn")
	if sn == "" {
		response.Error(c, 400, "设备SN不能为空")
		return
	}
	if !h.ensureDeviceViewScope(c, sn) {
		return
	}

	userID := c.GetInt64("user_id")
	packages, err := h.otaService.GetAvailablePackagesForDevice(c.Request.Context(), sn, userID)
	if err != nil {
		log.Printf("[GetAvailablePackages] error: sn=%s, err=%v", sn, err)
		response.Error(c, 500, "查询可用升级包失败: "+err.Error())
		return
	}

	// 过滤敏感字段，只返回 App 端需要的信息
	type chipInfo struct {
		TargetChip       string `json:"target_chip"`
		FirmwareVersion  string `json:"firmware_version"`
		FirmwareID       int64  `json:"firmware_id"`
		DownloadURL      string `json:"download_url"`
		FileSize         int64  `json:"file_size"`
		FileMD5          string `json:"file_md5"`
		FileSHA256       string `json:"file_sha256"`
		SecurityVersion  uint32 `json:"security_version"`
		ReleaseSignature string `json:"release_signature"`
	}
	type availablePackage struct {
		ID            int64      `json:"id"`
		UserVersion   string     `json:"user_version"`
		UserChangelog string     `json:"user_changelog"`
		MainVersion   string     `json:"main_version"` // 新增：供 App 端回退
		IsForce       bool       `json:"is_force"`
		Model         string     `json:"model"`
		Chips         []chipInfo `json:"chips"`
	}

	result := make([]availablePackage, 0, len(packages))
	for _, pkg := range packages {
		chips := make([]chipInfo, 0, len(pkg.Items))
		for _, item := range pkg.Items {
			chips = append(chips, chipInfo{
				TargetChip:       item.TargetChip,
				FirmwareVersion:  item.FirmwareVersion,
				FirmwareID:       item.FirmwareID,
				DownloadURL:      h.otaService.BuildDownloadURL(item.FileURL),
				FileSize:         item.FileSize,
				FileMD5:          item.FileMD5,
				FileSHA256:       item.FileSHA256,
				SecurityVersion:  item.SecurityVersion,
				ReleaseSignature: item.ReleaseSignature,
			})
		}
		result = append(result, availablePackage{
			ID:            pkg.ID,
			UserVersion:   pkg.UserVersion,
			UserChangelog: pkg.UserChangelog,
			MainVersion:   pkg.MainVersion, // 新增
			IsForce:       pkg.IsForce,
			Model:         pkg.Model,
			Chips:         chips,
		})
	}

	response.Success(c, gin.H{"packages": result})
}

// RollbackUpgrade 回退设备到指定升级包版本
func (h *OTAHandler) RollbackUpgrade(c *gin.Context) {
	var req struct {
		SN        string `json:"sn" binding:"required"`
		PackageID int64  `json:"package_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}

	taskID, err := h.otaService.RollbackUpgrade(c.Request.Context(), req.SN, req.PackageID)
	if err != nil {
		log.Printf("[RollbackUpgrade] error: sn=%s, package_id=%d, err=%v", req.SN, req.PackageID, err)
		response.Error(c, 500, "回退升级失败: "+err.Error())
		return
	}
	response.Success(c, gin.H{"task_id": taskID, "message": "回退指令已发送"})
}

// RollbackToPublishedVersion 回滚到最新已发布的升级包版本
func (h *OTAHandler) RollbackToPublishedVersion(c *gin.Context) {
	var req struct {
		SN string `json:"sn" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, 400, "invalid request: "+err.Error())
		return
	}

	taskID, err := h.otaService.RollbackToPublishedVersion(c.Request.Context(), req.SN)
	if err != nil {
		log.Printf("[RollbackToPublishedVersion] error: sn=%s, err=%v", req.SN, err)
		response.Error(c, 500, "回滚失败: "+err.Error())
		return
	}
	response.Success(c, gin.H{"task_id": taskID, "message": "已回滚到最新发布版本"})
}

// notifyDevicesUpgrade 固件升级任务下发后，按用户通知偏好（notify_ota / 勿扰 / 邮件渠道）
// 通知设备所属用户；未设置偏好的用户按默认全开处理。
func (h *OTAHandler) notifyDevicesUpgrade(ctx context.Context, deviceSNs []string) {
	if h.jpushService == nil || len(deviceSNs) == 0 {
		return
	}
	userIDs, err := h.deviceOwnerUserIDs(ctx, deviceSNs)
	if err != nil || len(userIDs) == 0 {
		return
	}
	jpushIDs, emailTargets := filterPushUsersByPrefs(ctx, h.db, h.notifyPrefs, userIDs, "device_ota", 0)
	if len(jpushIDs) > 0 {
		h.jpushService.SendNotificationAsync(ctx, jpushIDs, "device_ota", "", "固件升级任务已下发", "您的设备有新固件升级任务，请打开 App 查看详情")
	}
	if h.emailService == nil || len(emailTargets) == 0 {
		return
	}
	for _, target := range emailTargets {
		go func(uid int64, email string) {
			if err := h.emailService.SendNotificationEmail(email, "固件升级任务已下发", "您的设备有新固件升级任务，请打开 App 查看详情", ""); err != nil {
				log.Printf("[OTA] upgrade notification email failed: user=%d, err=%v", uid, err)
			}
		}(target.UserID, target.Email)
	}
}

// deviceOwnerUserIDs 查询这些设备绑定的用户（user_id > 0 且未删除）。
func (h *OTAHandler) deviceOwnerUserIDs(ctx context.Context, deviceSNs []string) ([]int64, error) {
	rows, err := h.db.Query(ctx, `
		SELECT DISTINCT user_id FROM devices
		WHERE sn = ANY($1) AND user_id > 0 AND deleted_at IS NULL`, deviceSNs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var userIDs []int64
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			continue
		}
		userIDs = append(userIDs, uid)
	}
	return userIDs, rows.Err()
}
