package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"inv-api-server/internal/config"
	"inv-api-server/internal/model"
	"inv-api-server/internal/repository"
	"inv-api-server/pkg/apperr"
	"inv-api-server/pkg/jwt"
	"inv-api-server/pkg/logger"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// generateTaskID 生成唯一的任务ID
func generateTaskID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

// jitterSeconds returns a random offset in [0, max) seconds for cache TTL jitter.
// This prevents cache stampede from synchronized expiry across multiple keys.
func jitterSeconds(max int) int {
	if max <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return max / 2 // fallback to midpoint
	}
	return int(n.Int64())
}

type UserService struct {
	repo  *repository.UserRepository
	cache *redis.Client
}

func NewUserService(repo *repository.UserRepository, cache *redis.Client) *UserService {
	return &UserService{repo: repo, cache: cache}
}

func (s *UserService) Cache() *redis.Client {
	return s.cache
}

func (s *UserService) GetByID(ctx context.Context, id int64) (*model.User, error) {
	return s.repo.GetByID(ctx, id)
}

func (s *UserService) GetByPhone(ctx context.Context, phone string) (*model.User, error) {
	return s.repo.GetByPhone(ctx, phone)
}

func (s *UserService) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	return s.repo.GetByEmail(ctx, email)
}

func (s *UserService) GetByNickname(ctx context.Context, nickname string) (*model.User, error) {
	return s.repo.GetByNickname(ctx, nickname)
}

func (s *UserService) Create(ctx context.Context, user *model.User) error {
	return s.repo.Create(ctx, user)
}

// CreateWithOrgIdentity 创建用户并同步建立个人 customer 组织身份（注册主流程）。
// 自助注册用户与邀请挂靠用户由此获得一致的 customer 权限基线。
func (s *UserService) CreateWithOrgIdentity(ctx context.Context, user *model.User) error {
	return s.repo.CreateUserWithOrgIdentity(ctx, user)
}

// EnsureOrgIdentity 为已存在用户补建组织身份（幂等），存量孤儿用户兑底。
func (s *UserService) EnsureOrgIdentity(ctx context.Context, userID int64, nickname string) error {
	return s.repo.EnsureUserOrgIdentity(ctx, userID, nickname)
}

func (s *UserService) UpdatePassword(ctx context.Context, userID int64, passwordHash string) error {
	return s.repo.UpdatePassword(ctx, userID, passwordHash)
}

func (s *UserService) UpdateProfile(ctx context.Context, userID int64, nickname, avatar, timezone, country, regionName, bio string) error {
	return s.repo.UpdateProfile(ctx, userID, nickname, avatar, timezone, country, regionName, bio)
}

func (s *UserService) UpdateLoginInfo(ctx context.Context, userID int64, ip string) error {
	return s.repo.UpdateLoginInfo(ctx, userID, ip)
}

func (s *UserService) UpdatePhone(ctx context.Context, userID int64, phone string) error {
	return s.repo.UpdatePhone(ctx, userID, phone)
}

func (s *UserService) UpdateEmail(ctx context.Context, userID int64, email string) error {
	return s.repo.UpdateEmail(ctx, userID, email)
}

func (s *UserService) LogAudit(ctx context.Context, operatorID int64, operatorName, action, resourceType, resourceID, detail, ip string) {
	s.repo.LogAudit(ctx, operatorID, operatorName, action, resourceType, resourceID, detail, ip)
}

func (s *UserService) Delete(ctx context.Context, userID int64) error {
	return s.repo.Delete(ctx, userID)
}

func (s *UserService) IsUserInScope(ctx context.Context, actorID, targetID int64) (bool, error) {
	return s.repo.IsUserInScope(ctx, actorID, targetID)
}

type JWTService struct {
	jwt   *jwt.JWT
	cache *redis.Client
}

func NewJWTService(jwtInstance *jwt.JWT, cache *redis.Client) *JWTService {
	return &JWTService{jwt: jwtInstance, cache: cache}
}

func (s *JWTService) GenerateToken(userID int64, phone string, isSystemAdmin bool) (string, string, error) {
	return s.jwt.GenerateToken(userID, phone, isSystemAdmin)
}

func (s *JWTService) GenerateTokenWithSessionVersion(userID int64, phone string, isSystemAdmin bool, sessionVersion int64) (string, string, error) {
	return s.jwt.GenerateTokenWithSessionVersion(userID, phone, isSystemAdmin, sessionVersion)
}

func (s *JWTService) ParseToken(token string) (*jwt.Claims, error) {
	return s.jwt.ParseToken(token)
}

func (s *JWTService) ParseAccessToken(token string) (*jwt.AccessClaims, error) {
	return s.jwt.ParseAccessToken(token)
}

func (s *JWTService) ParseRefreshToken(token string) (*jwt.RefreshClaims, error) {
	return s.jwt.ParseRefreshToken(token)
}

func (s *JWTService) GenerateContextAccessToken(userID, rootTenantID, organizationID, membershipID, membershipVersion, authorizationVersion, sessionVersion int64) (string, error) {
	return s.jwt.GenerateContextAccessToken(userID, rootTenantID, organizationID, membershipID, membershipVersion, authorizationVersion, sessionVersion)
}

func (s *JWTService) GenerateContextAccessTokenWithLegacy(userID, rootTenantID, organizationID, membershipID, membershipVersion, authorizationVersion, sessionVersion int64, phone string, isSystemAdmin bool) (string, error) {
	return s.jwt.GenerateContextAccessTokenWithLegacy(userID, rootTenantID, organizationID, membershipID, membershipVersion, authorizationVersion, sessionVersion, phone, isSystemAdmin)
}

func (s *JWTService) GenerateContextAccessTokenForSession(userID, rootTenantID, organizationID, membershipID, membershipVersion, authorizationVersion, sessionVersion int64, sessionID, phone string, isSystemAdmin bool) (string, error) {
	return s.jwt.GenerateContextAccessTokenForSession(userID, rootTenantID, organizationID, membershipID, membershipVersion, authorizationVersion, sessionVersion, sessionID, phone, isSystemAdmin)
}

func (s *JWTService) GenerateRefreshTokenWithVersion(userID, sessionVersion int64) (string, error) {
	return s.jwt.GenerateRefreshTokenWithVersion(userID, sessionVersion)
}

func (s *JWTService) GenerateRefreshTokenForSession(userID, sessionVersion int64, sessionID string) (string, error) {
	return s.jwt.GenerateRefreshTokenForSession(userID, sessionVersion, sessionID)
}

func refreshTokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func refreshSessionKey(userID int64, sessionID string) string {
	return fmt.Sprintf("refresh_session:%d:%s", userID, sessionID)
}

func (s *JWTService) refreshSession(token string, expectedUserID int64) (*jwt.RefreshClaims, string, error) {
	claims, err := s.jwt.ParseRefreshToken(token)
	if err != nil || claims.UserID != expectedUserID {
		return nil, "", fmt.Errorf("invalid refresh session")
	}
	return claims, refreshSessionKey(expectedUserID, claims.SessionID), nil
}

func (s *JWTService) StoreRefreshToken(ctx context.Context, userID int64, refreshToken string, expireTime time.Duration) error {
	_, key, err := s.refreshSession(refreshToken, userID)
	if err != nil {
		return err
	}
	return s.cache.Set(ctx, key, refreshTokenDigest(refreshToken), expireTime).Err()
}

func (s *JWTService) ValidateRefreshToken(ctx context.Context, userID int64, refreshToken string) bool {
	_, key, err := s.refreshSession(refreshToken, userID)
	if err != nil {
		return false
	}
	current, err := s.cache.Get(ctx, key).Result()
	return err == nil && current == refreshTokenDigest(refreshToken)
}

func (s *JWTService) RevokeRefreshToken(ctx context.Context, userID int64, refreshToken string) error {
	_, key, err := s.refreshSession(refreshToken, userID)
	if err != nil {
		return err
	}
	return s.cache.Del(ctx, key).Err()
}

// SwapRefreshToken atomically validates the old refresh token and stores the new one using a Lua script.
// Returns true if the swap succeeded, false if the old token was already used/revoked.
func (s *JWTService) SwapRefreshToken(ctx context.Context, userID int64, oldToken, newToken string, expireTime time.Duration) (bool, error) {
	oldClaims, key, err := s.refreshSession(oldToken, userID)
	if err != nil {
		return false, err
	}
	newClaims, newKey, err := s.refreshSession(newToken, userID)
	if err != nil {
		return false, err
	}
	if oldClaims.SessionID != newClaims.SessionID || key != newKey {
		return false, fmt.Errorf("refresh session family mismatch")
	}

	script := redis.NewScript(`
		local current = redis.call("GET", KEYS[1])
		if current == ARGV[1] then
			redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
			return 1
		elseif current then
			redis.call("DEL", KEYS[1])
			return -1
		else
			return 0
		end
	`)

	result, err := script.Run(ctx, s.cache, []string{key}, refreshTokenDigest(oldToken), refreshTokenDigest(newToken), expireTime.Milliseconds()).Int()
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

func (s *JWTService) RevokeAllUserTokens(ctx context.Context, userID int64) error {
	if err := s.cache.Set(ctx, fmt.Sprintf("user_token_revoked_at:%d", userID), time.Now().UTC().UnixMilli(), 0).Err(); err != nil {
		return err
	}
	pattern := fmt.Sprintf("refresh_session:%d:*", userID)
	var cursor uint64
	for {
		keys, next, err := s.cache.Scan(ctx, cursor, pattern, 256).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := s.cache.Del(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return nil
}

func (s *JWTService) IsUserSessionRevoked(ctx context.Context, userID, sessionIAT int64) (bool, error) {
	if userID <= 0 || sessionIAT <= 0 {
		return true, nil
	}
	cutoff, err := s.cache.Get(ctx, fmt.Sprintf("user_token_revoked_at:%d", userID)).Int64()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sessionIAT <= cutoff, nil
}

func (s *JWTService) ValidateAccessSession(ctx context.Context, userID int64, sessionID string) bool {
	if userID <= 0 || sessionID == "" {
		return false
	}
	exists, err := s.cache.Exists(ctx, refreshSessionKey(userID, sessionID)).Result()
	return err == nil && exists > 0
}

func (s *JWTService) AddToBlacklist(ctx context.Context, jti string, expireTime time.Duration) error {
	if strings.TrimSpace(jti) == "" {
		return fmt.Errorf("token jti is required")
	}
	key := fmt.Sprintf("token_blacklist:%s", jti)
	return s.cache.Set(ctx, key, "1", expireTime).Err()
}

func (s *JWTService) IsBlacklisted(ctx context.Context, jti string) bool {
	if strings.TrimSpace(jti) == "" {
		return true
	}
	key := fmt.Sprintf("token_blacklist:%s", jti)
	exists, err := s.cache.Exists(ctx, key).Result()
	// A Redis error is fail-closed: a revoked token must never be treated as
	// valid merely because the revocation store is unavailable.
	return err != nil || exists > 0
}

func (s *JWTService) GetJTI(claims *jwt.Claims) string {
	return s.jwt.GetJTI(claims)
}

type SMSService struct {
	cache    *redis.Client
	provider SMSProvider
}

func NewSMSService(cache *redis.Client, provider SMSProvider) *SMSService {
	return &SMSService{cache: cache, provider: provider}
}

func (s *SMSService) SendCode(ctx context.Context, phone, codeType string) error {
	cooldownKey := fmt.Sprintf("sms:%s:%s:cooldown", phone, codeType)

	// 防刷：检查发送冷却时间
	exists, err := s.cache.Exists(ctx, cooldownKey).Result()
	if err != nil {
		return err
	}
	if exists > 0 {
		ttl, _ := s.cache.TTL(ctx, cooldownKey).Result()
		return fmt.Errorf("请等待 %d 秒后再发送", int(ttl.Seconds()))
	}

	// 通过阿里云号码认证服务发送（系统自动生成验证码）
	if s.provider != nil {
		if err := s.provider.Send(ctx, phone, ""); err != nil {
			logger.Warn("SMS send failed", zap.String("phone", maskPhone(phone)), zap.Error(err))
			return fmt.Errorf("发送验证码失败: %w", err)
		}
	}

	// 设置冷却时间
	s.cache.Set(ctx, cooldownKey, "1", 60*time.Second)
	return nil
}

func (s *SMSService) VerifyCode(ctx context.Context, phone, code, codeType string) bool {
	failKey := fmt.Sprintf("sms:%s:%s:fail", phone, codeType)

	// 防暴破：检查失败次数
	failCount, _ := s.cache.Get(ctx, failKey).Int()
	if failCount >= 5 {
		return false
	}

	// 通过阿里云号码认证服务校验验证码
	if s.provider != nil {
		ok, err := s.provider.Verify(ctx, phone, code)
		if err != nil {
			logger.Warn("SMS verify API error", zap.String("phone", maskPhone(phone)), zap.Error(err))
			// API 失败时回退到本地 Redis 校验
			return s.localVerifyCode(ctx, phone, code, codeType, failKey)
		}
		if ok {
			s.cache.Del(ctx, failKey)
			return true
		}
		// 记录失败次数
		s.cache.Incr(ctx, failKey)
		s.cache.Expire(ctx, failKey, 5*time.Minute)
		return false
	}

	// 无 provider 时使用本地 Redis 校验（mock 场景）
	return s.localVerifyCode(ctx, phone, code, codeType, failKey)
}

// localVerifyCode 本地 Redis 验证码校验（回退方案）
func (s *SMSService) localVerifyCode(ctx context.Context, phone, code, codeType, failKey string) bool {
	key := fmt.Sprintf("sms:%s:%s", phone, codeType)
	storedCode, err := s.cache.Get(ctx, key).Result()
	if err != nil {
		return false
	}
	if storedCode == code {
		pipe := s.cache.Pipeline()
		pipe.Del(ctx, key)
		pipe.Del(ctx, failKey)
		pipe.Exec(ctx)
		return true
	}
	s.cache.Incr(ctx, failKey)
	s.cache.Expire(ctx, failKey, 5*time.Minute)
	return false
}

func generateCode(length int) string {
	code := make([]byte, length)
	for i := range code {
		n, _ := rand.Int(rand.Reader, big.NewInt(10))
		code[i] = byte('0' + n.Int64())
	}
	return string(code)
}

func maskPhone(phone string) string {
	if len(phone) < 7 {
		return "***"
	}
	return phone[:3] + "****" + phone[len(phone)-4:]
}

type StationService struct {
	repo *repository.StationRepository
}

func NewStationService(repo *repository.StationRepository) *StationService {
	return &StationService{repo: repo}
}

func (s *StationService) Create(ctx context.Context, station *model.Station) error {
	return s.repo.Create(ctx, station)
}

func (s *StationService) Update(ctx context.Context, station *model.Station) error {
	return s.repo.Update(ctx, station)
}

func (s *StationService) Delete(ctx context.Context, id int64) error {
	return s.repo.Delete(ctx, id)
}

func (s *StationService) Assign(ctx context.Context, id int64, userID int64) error {
	return s.repo.Assign(ctx, id, userID)
}

func (s *StationService) GetByID(ctx context.Context, id int64) (*model.Station, error) {
	return s.repo.GetByID(ctx, id)
}

func (s *StationService) HasAccess(ctx context.Context, userID, stationID int64) (bool, error) {
	return s.repo.HasAccess(ctx, userID, stationID)
}

func (s *StationService) GetByUserID(ctx context.Context, userID int64, page, pageSize int) ([]*model.Station, int64, error) {
	return s.repo.GetByUserID(ctx, userID, page, pageSize)
}

func (s *StationService) GetAll(ctx context.Context, page, pageSize int) ([]*model.Station, int64, error) {
	return s.repo.GetAll(ctx, page, pageSize)
}

// ReorderStations 持久化用户电站列表的展示顺序
func (s *StationService) ReorderStations(ctx context.Context, userID int64, ids []int64, isAdmin bool) error {
	return s.repo.ReorderStations(ctx, userID, ids, isAdmin)
}

func (s *StationService) GetDayData(ctx context.Context, stationID int64, date string) (*model.StationDayData, error) {
	return s.repo.GetDayData(ctx, stationID, date)
}

func (s *StationService) GetStatistics(ctx context.Context, stationID int64, startDate, endDate, period, tz string) ([]map[string]interface{}, error) {
	return s.repo.GetStatistics(ctx, stationID, startDate, endDate, period, tz)
}

type DeviceService struct {
	repo                *repository.DeviceRepository
	cache               *redis.Client
	modelRepo           *repository.ModelRepository
	permChecker         *PermChecker
	deviceSrvURL        string
	internalKey         string
	httpClient          *http.Client
	db                  *pgxpool.Pool
	limitChecker        *DynamicLimitChecker
	preconditionChecker *PreconditionChecker
}

func NewDeviceService(repo *repository.DeviceRepository, cache *redis.Client, modelRepo *repository.ModelRepository, permChecker *PermChecker, deviceSrvURL string, internalKey string, db *pgxpool.Pool) *DeviceService {
	s := &DeviceService{
		repo:         repo,
		cache:        cache,
		modelRepo:    modelRepo,
		permChecker:  permChecker,
		deviceSrvURL: deviceSrvURL,
		internalKey:  internalKey,
		db:           db,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        50,
				MaxIdleConnsPerHost: 20,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
	s.limitChecker = NewDynamicLimitChecker(cache, db)
	s.preconditionChecker = NewPreconditionChecker(cache)
	return s
}

func (s *DeviceService) GetBySN(ctx context.Context, sn string) (*model.Device, error) {
	return s.repo.GetBySN(ctx, sn)
}

func (s *DeviceService) GetByUserID(ctx context.Context, userID int64, stationID int64, status int, keyword string, page, pageSize int) ([]*model.Device, int64, error) {
	return s.repo.GetByUserID(ctx, userID, stationID, status, keyword, page, pageSize)
}

func (s *DeviceService) GetAll(ctx context.Context, stationID int64, status int, keyword string, page, pageSize int) ([]*model.Device, int64, error) {
	return s.repo.GetAll(ctx, stationID, status, keyword, page, pageSize)
}

// List 按结构化参数查询设备列表（支持 model 前缀过滤与最后在线时间范围），
// 是 GetByUserID/GetAll 的统一入口，系统管理员与普通用户共用。
func (s *DeviceService) List(ctx context.Context, params repository.DeviceListParams) ([]*model.Device, int64, error) {
	return s.repo.List(ctx, params)
}

func (s *DeviceService) GetByStationID(ctx context.Context, stationID int64) ([]*model.Device, error) {
	return s.repo.GetByStationID(ctx, stationID)
}

// ReorderDevices persists the display order of devices within a station.
func (s *DeviceService) ReorderDevices(ctx context.Context, stationID int64, order []string) error {
	return s.repo.ReorderDevices(ctx, stationID, order)
}

// ReorderDevicesGlobal 持久化全局设备列表（/devices）的展示顺序
func (s *DeviceService) ReorderDevicesGlobal(ctx context.Context, userID int64, order []string) error {
	return s.repo.ReorderDevicesGlobal(ctx, userID, order)
}

// UpdateAliasRemark 更新设备别名与备注；nil 表示保持原值
func (s *DeviceService) UpdateAliasRemark(ctx context.Context, sn string, alias, remark *string) error {
	return s.repo.UpdateAliasRemark(ctx, sn, alias, remark)
}

func (s *DeviceService) GetStationRealtimeSummary(ctx context.Context, stationID int64, tz string) (float64, float64, error) {
	return s.repo.GetStationRealtimeSummary(ctx, stationID, tz)
}

func (s *DeviceService) GetStationEnergySummary(ctx context.Context, stationID int64, tz string) (float64, float64) {
	return s.repo.GetStationEnergySummary(ctx, stationID, tz)
}

func (s *DeviceService) GetStationYearEnergy(ctx context.Context, stationID int64, tz string) float64 {
	return s.repo.GetStationYearEnergy(ctx, stationID, tz)
}

func (s *DeviceService) GetStationTodayEnergy(ctx context.Context, stationID int64, tz string) (float64, error) {
	return s.repo.GetStationTodayEnergy(ctx, stationID, tz)
}

func (s *DeviceService) GetStationPowerBreakdown(ctx context.Context, stationID int64) (float64, float64, float64, float64, float64) {
	return s.repo.GetStationPowerBreakdown(ctx, stationID)
}

func (s *DeviceService) GetRealtimeData(ctx context.Context, sn string) (map[string]interface{}, error) {
	return s.repo.GetRealtimeData(ctx, sn)
}

// BatchGetRealtimeData fetches realtime data for multiple devices in a single
// Redis Pipeline round-trip, eliminating N+1 queries in device list endpoints.
func (s *DeviceService) BatchGetRealtimeData(ctx context.Context, sns []string) (map[string]map[string]interface{}, error) {
	return s.repo.BatchGetRealtimeData(ctx, sns)
}

func (s *DeviceService) EnsureDevice(ctx context.Context, sn string) error {
	return s.repo.EnsureDevice(ctx, sn)
}

// Create creates a new device with the specified fields.
func (s *DeviceService) Create(ctx context.Context, sn, model string, ratedPower *float64, firmwareArm, firmwareEsp string) error {
	return s.repo.Create(ctx, sn, model, ratedPower, firmwareArm, firmwareEsp)
}

// Bind binds a device, registering an optional App-generated device_key
// (design doc §4.1). The raw key is never stored — only its SHA-256 hash.
// deviceKeyRaw is optional: empty means a legacy client, in which case a
// key is generated server-side as a compatibility fallback.
//
// PIN verification is mandatory (strict mode): the nameplate PIN must match
// HMAC-SHA256(PRODUCT_SECRET, SN) mod 1000000, the same algorithm as the
// firmware (ble_ct_pin.c) and factory nameplate tools. Legacy clients
// without pin are rejected with biz code 5010.
func (s *DeviceService) Bind(ctx context.Context, sn string, userID, stationID int64, deviceKeyRaw, pin string) error {
	if err := verifyDevicePIN(sn, pin); err != nil {
		return err
	}
	return s.bind(ctx, sn, userID, stationID, deviceKeyRaw)
}

// BindDirect binds a device without PIN verification — privileged path for
// admin bulk import (ImportExcel) only, never user-facing bind endpoints.
func (s *DeviceService) BindDirect(ctx context.Context, sn string, userID, stationID int64, deviceKeyRaw string) error {
	return s.bind(ctx, sn, userID, stationID, deviceKeyRaw)
}

func (s *DeviceService) bind(ctx context.Context, sn string, userID, stationID int64, deviceKeyRaw string) error {
	var hash string
	if deviceKeyRaw != "" {
		if !validDeviceKey(deviceKeyRaw) {
			return apperr.BadRequest("invalid device_key")
		}
		raw, err := base64.StdEncoding.DecodeString(deviceKeyRaw)
		if err != nil {
			return apperr.BadRequest("invalid device_key")
		}
		sum := sha256.Sum256(raw)
		hash = hex.EncodeToString(sum[:])
	} else {
		// 兼容：老客户端不带 device_key，后端生成并只存摘要
		_, h, err := generateDeviceKey()
		if err != nil {
			return err
		}
		hash = h
	}
	return s.repo.Bind(ctx, sn, userID, stationID, hash)
}

// verifyDevicePIN validates the nameplate PIN against the SN-derived value.
// It fails closed: an empty pin is rejected, and a missing PRODUCT_SECRET
// configuration is a server error (no binds silently succeed without
// ownership proof).
func verifyDevicePIN(sn, pin string) error {
	secret := config.ProductSecret()
	if secret == "" {
		return apperr.Internal("product secret not configured", nil)
	}
	if pin == "" {
		return apperr.BadRequest("invalid pin").WithBizCode(5010)
	}
	if got := computeDevicePIN(secret, sn); got != pin {
		return apperr.BadRequest("invalid pin").WithBizCode(5010)
	}
	return nil
}

// computeDevicePIN derives the 6-digit device PIN (leading zeros preserved):
// HMAC-SHA256(secret, sn), first 3 bytes mod 1000000. Firmware-identical
// algorithm — keep in sync with ble_ct_pin.c and tools/pin_test_vectors.py.
func computeDevicePIN(secret, sn string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(sn))
	d := mac.Sum(nil)
	pin := (int(d[0]) << 16) | (int(d[1]) << 8) | int(d[2])
	return fmt.Sprintf("%06d", pin%1000000)
}

// SaveOfflineLogs authorizes each device independently so one revoked or
// unrelated device cannot prevent permitted events in the same retry batch.
func (s *DeviceService) SaveOfflineLogs(ctx context.Context, actor model.ActorContext, logs []model.OfflineOpLog) (model.OfflineLogBatchResult, error) {
	result := model.OfflineLogBatchResult{}
	authorized := make([]model.OfflineOpLog, 0, len(logs))
	authorizedIndexes := make([]int, 0, len(logs))
	rejected := make(map[int]model.OfflineLogResult)
	for i, log := range logs {
		allowed, err := s.repo.HasOfflineLogDeviceAccess(ctx, actor.UserID, log.DeviceSN)
		if err != nil {
			return result, fmt.Errorf("check offline log device access for %s: %w", log.DeviceSN, err)
		}
		if !allowed {
			result.Rejected++
			rejected[i] = model.OfflineLogResult{
				LogID: log.LogID, Status: model.OfflineLogRejected, Reason: "device_access_denied",
			}
			continue
		}
		authorized = append(authorized, log)
		authorizedIndexes = append(authorizedIndexes, i)
	}

	persisted, err := s.repo.SaveOfflineLogsDetailed(ctx, actor.UserID, authorized)
	if err != nil {
		return result, fmt.Errorf("save authorized offline logs: %w", err)
	}
	results, err := offlineLogResultsInInputOrder(len(logs), authorizedIndexes, rejected, persisted.Results)
	if err != nil {
		return result, err
	}
	result.Accepted += persisted.Accepted
	result.Duplicates += persisted.Duplicates
	result.Results = results
	return result, nil
}

func offlineLogResultsInInputOrder(inputCount int, authorizedIndexes []int, rejected map[int]model.OfflineLogResult, persisted []model.OfflineLogResult) ([]model.OfflineLogResult, error) {
	if len(persisted) != len(authorizedIndexes) {
		return nil, fmt.Errorf("offline log result count mismatch: got %d outcomes for %d authorized logs", len(persisted), len(authorizedIndexes))
	}

	results := make([]model.OfflineLogResult, inputCount)
	for index, outcome := range rejected {
		results[index] = outcome
	}
	for i, outcome := range persisted {
		results[authorizedIndexes[i]] = outcome
	}
	return results, nil
}

// validDeviceKey reports whether raw is a base64-encoded 32-byte key
// (the App-generated BLE device_key format).
func validDeviceKey(raw string) bool {
	if raw == "" {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 32 {
		return false
	}
	return true
}

// generateDeviceKey returns (base64 raw key, sha256 hex hash) for a 32-byte
// random key. The raw key is only ever returned to the binding client.
func generateDeviceKey() (string, string, error) {
	keyBytes := make([]byte, 32)
	if _, err := rand.Read(keyBytes); err != nil {
		return "", "", fmt.Errorf("generate device key: %w", err)
	}
	sum := sha256.Sum256(keyBytes)
	return base64.StdEncoding.EncodeToString(keyBytes), hex.EncodeToString(sum[:]), nil
}

func (s *DeviceService) Unbind(ctx context.Context, sn string) error {
	return s.repo.Unbind(ctx, sn)
}

func (s *DeviceService) AddToStation(ctx context.Context, sn string, stationID int64) error {
	return s.repo.AddToStation(ctx, sn, stationID)
}

func (s *DeviceService) AssignUnassignedToStation(ctx context.Context, sn string, stationID, userID int64) error {
	assigned, err := s.repo.AssignUnassignedToStation(ctx, sn, stationID, userID)
	if err != nil {
		return apperr.Internal("add to station failed", err)
	}
	if !assigned {
		return apperr.Conflict("device or station assignment changed; refresh and try again")
	}
	return nil
}

func (s *DeviceService) HasScopedAccess(ctx context.Context, sn string, plan model.ScopePlan, systemAdmin bool) (bool, error) {
	return s.repo.HasScopedAccess(ctx, sn, plan, systemAdmin)
}

func (s *DeviceService) AssignToStationScoped(ctx context.Context, sn string, stationID int64, devicePlan, stationPlan model.ScopePlan, systemAdmin, onlyUnassigned bool) error {
	assigned, err := s.repo.AssignToStationScoped(ctx, sn, stationID, devicePlan, stationPlan, systemAdmin, onlyUnassigned)
	if errors.Is(err, repository.ErrAssignmentOutOfScope) {
		return apperr.Forbidden("permission denied")
	}
	if err != nil {
		return apperr.Internal("add to station failed", err)
	}
	if !assigned {
		return apperr.Conflict("device or station assignment changed; refresh and try again")
	}
	return nil
}

func (s *DeviceService) RemoveFromStation(ctx context.Context, sn string) error {
	return s.repo.RemoveFromStation(ctx, sn)
}

func (s *DeviceService) HasPermission(ctx context.Context, userID int64, sn string) bool {
	return s.repo.HasDataPermission(ctx, userID, sn)
}

func (s *DeviceService) HasControlPermission(ctx context.Context, userID int64, sn string) bool {
	// 先检查 RBAC devices:control 权限
	if s.permChecker != nil && !s.permChecker.CheckPermission(userID, "devices", "control") {
		return false
	}
	// 再检查数据归属
	return s.repo.HasDataPermission(ctx, userID, sn)
}

func (s *DeviceService) ValidateControlCommand(ctx context.Context, sn string, command string) error {
	found, enabled, err := s.modelRepo.CommandCapability(ctx, sn, command)
	if err != nil {
		return fmt.Errorf("query command capability: %w", err)
	}
	if !found {
		return fmt.Errorf("命令 %s 不在设备型号允许的控制命令中", command)
	}
	if !enabled {
		return fmt.Errorf("命令 %s 已被禁用", command)
	}
	return nil
}

// CheckCommandPermission performs fine-grained permission_code validation for a specific command.
// If the command has no permission_code configured, the check is skipped (backward compatible).
// Canonical permission codes use "resource:action". Legacy command-level codes
// may use "resource_action" (for example "device_control_basic").
func (s *DeviceService) CheckCommandPermission(ctx context.Context, userID int64, sn, commandCode string) error {
	permCode, err := s.modelRepo.GetCommandPermissionCode(ctx, sn, commandCode)
	if err != nil {
		return fmt.Errorf("query command permission code: %w", err)
	}
	if permCode == "" {
		// 命令未配置权限码，跳过细粒度检查（向后兼容）
		return nil
	}
	resource, action, ok := splitCommandPermissionCode(permCode)
	if !ok {
		return fmt.Errorf("invalid permission_code format: %s", permCode)
	}
	if s.permChecker != nil && !s.permChecker.CheckPermission(userID, resource, action) {
		return fmt.Errorf("缺少权限: %s", permCode)
	}
	return nil
}

func splitCommandPermissionCode(code string) (resource, action string, ok bool) {
	idx := strings.LastIndex(code, ":")
	if idx < 0 {
		idx = strings.LastIndex(code, "_")
	}
	if idx <= 0 || idx == len(code)-1 {
		return "", "", false
	}
	return code[:idx], code[idx+1:], true
}

// GetControlCapabilitiesBySN returns all command capabilities for the device model identified by SN.
func (s *DeviceService) GetControlCapabilitiesBySN(ctx context.Context, sn string) ([]repository.CommandCapability, error) {
	modelID, err := s.modelRepo.GetModelIDByDeviceSN(ctx, sn)
	if err != nil || modelID == 0 {
		return []repository.CommandCapability{}, nil
	}
	caps, err := s.modelRepo.GetCommandCapabilitiesByModelID(ctx, modelID)
	if err != nil {
		return nil, err
	}
	assigned, reported, firmware, err := s.modelRepo.ControlIdentity(ctx, sn)
	if err != nil {
		return nil, err
	}
	for i, c := range caps {
		if !c.IsEnabled {
			caps[i].DisabledReason = "disabled"
			continue
		}
		if reason := commandCompatibility(c, assigned, reported, firmware); reason != "" {
			caps[i].IsEnabled = false
			caps[i].DisabledReason = reason
		}
	}
	return s.restrictControllerCapabilities(ctx, sn, caps)
}

func (s *DeviceService) GetControlFieldsBySN(ctx context.Context, sn string) ([]model.DeviceModelField, error) {
	modelID, err := s.modelRepo.GetModelIDByDeviceSN(ctx, sn)
	if err != nil || modelID == 0 {
		return []model.DeviceModelField{}, nil
	}
	return s.modelRepo.GetControlFieldsByModelID(ctx, modelID)
}

func (s *DeviceService) GetModelFieldsBySN(ctx context.Context, sn string) ([]model.DeviceModelField, error) {
	modelID, err := s.modelRepo.GetModelIDByDeviceSN(ctx, sn)
	if err != nil {
		logger.Warn("GetModelIDByDeviceSN failed",
			zap.String("sn", sn), zap.Error(err))
		return []model.DeviceModelField{}, nil
	}
	if modelID == 0 {
		return []model.DeviceModelField{}, nil
	}
	fields, err := s.modelRepo.GetFieldsByModelID(ctx, modelID)
	if err != nil {
		logger.Warn("GetFieldsByModelID failed",
			zap.Int64("model_id", modelID), zap.Error(err))
		return []model.DeviceModelField{}, nil
	}
	return fields, nil
}

func (s *DeviceService) FilterByDataPermission(ctx context.Context, userID int64, sns []string) ([]string, error) {
	allowedSNs, err := s.modelRepo.GetUserAllowedSNs(ctx, userID)
	if err != nil {
		return sns, nil
	}

	if len(allowedSNs) == 0 {
		return sns, nil
	}

	allowedSet := make(map[string]bool)
	for _, sn := range allowedSNs {
		allowedSet[sn] = true
	}

	var filtered []string
	for _, sn := range sns {
		if allowedSet[sn] {
			filtered = append(filtered, sn)
		}
	}
	return filtered, nil
}

func (s *DeviceService) SendCommand(ctx context.Context, sn, cmdType string, params map[string]interface{}) (string, error) {
	if s.deviceSrvURL == "" {
		return "", fmt.Errorf("device server URL not configured")
	}

	if err := s.checkControllerCommand(ctx, sn, cmdType); err != nil {
		return "", err
	}
	if s.preconditionChecker != nil {
		if err := s.preconditionChecker.checkACSample(ctx, sn, cmdType); err != nil {
			return "", err
		}
	}

	// 生成唯一任务ID
	taskID := generateTaskID()
	args, hasV2Spec, err := s.modelRepo.BuildCommandArgs(ctx, sn, cmdType, params)
	if err != nil {
		return "", fmt.Errorf("invalid command %s: %w", cmdType, err)
	}

	// 1. 写入命令日志（status=pending）
	paramsJSON, _ := json.Marshal(params)
	if err := s.repo.InsertCommandLog(ctx, sn, taskID, cmdType, string(paramsJSON)); err != nil {
		logger.Error("Failed to insert command log",
			zap.String("sn", sn), zap.String("task_id", taskID), zap.Error(err))
		return "", fmt.Errorf("persist command audit log: %w", err)
	}

	// 2. 构造命令体
	cmdBody := map[string]interface{}{
		"command":    cmdType,
		"params":     params,
		"task_id":    taskID,
		"expires_at": time.Now().Add(5 * time.Minute).Unix(),
	}
	if hasV2Spec {
		cmdBody["v"] = 1
		cmdBody["t"] = time.Now().Unix()
		cmdBody["cmd"] = cmdType
		cmdBody["args"] = args
	}
	body, err := json.Marshal(cmdBody)
	if err != nil {
		_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "failed", "marshal command failed")
		return "", fmt.Errorf("marshal command: %w", err)
	}

	// 3. 发送到 Device Server
	url := fmt.Sprintf("%s/api/v1/device/%s/command", s.deviceSrvURL, sn)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "failed", "create request failed")
		return "", fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if s.internalKey != "" {
		req.Header.Set("X-Internal-Key", s.internalKey)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		logger.Error("SendCommand HTTP call failed",
			zap.String("sn", sn), zap.String("cmd", cmdType), zap.Error(err))
		return s.unconfirmedDelivery(ctx, taskID, "发送结果未知，请查询原任务，勿重复发送")
	}
	defer resp.Body.Close()

	// 4. 设备离线时，存入 Redis 离线队列
	if resp.StatusCode == http.StatusServiceUnavailable {
		return s.queueOfflineCommand(ctx, sn, taskID, cmdType, body, false)
	}

	if resp.StatusCode >= http.StatusBadRequest {
		respBody, _ := io.ReadAll(resp.Body)
		logger.Error("SendCommand failed",
			zap.String("sn", sn), zap.String("cmd", cmdType),
			zap.Int("status", resp.StatusCode), zap.String("body", string(respBody)))
		_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "failed", fmt.Sprintf("Device Server 返回 %d", resp.StatusCode))
		return "", fmt.Errorf("device server returned status %d", resp.StatusCode)
	}

	_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "sent", "命令已发送")

	// 5. 插入发送通知
	if hasV2Spec && !strings.HasPrefix(cmdType, "query_") {
		_ = s.repo.SetDesiredControlState(ctx, sn, taskID, cmdType, params)
	}
	s.insertCmdNotification(ctx, sn, taskID, cmdType)

	logger.Info("Command sent to device server",
		zap.String("sn", sn), zap.String("cmd", cmdType), zap.String("task_id", taskID))
	return taskID, nil
}

// insertCmdNotification 插入命令发送通知
func (s *DeviceService) insertCmdNotification(ctx context.Context, sn, taskID, cmdType string) {
	if s.repo == nil {
		return
	}
	// 查找设备对应的 user_id 和 station_id
	device, err := s.repo.GetBySN(ctx, sn)
	if err != nil || device == nil {
		return
	}

	cmdLabels := map[string]string{
		"get_params":   "读取参数",
		"set_params":   "设置参数",
		"set_control":  "设置控制",
		"set_alarm":    "告警控制",
		"batch_config": "批量配置",
		"reset":        "重置设备",
		"restart":      "重启设备",
		"ota":          "OTA升级",
	}
	label := cmdLabels[cmdType]
	if label == "" {
		label = cmdType
	}

	title := "控制指令已发送"
	content := fmt.Sprintf("已向设备 %s 发送「%s」指令", sn, label)

	var stationID int64
	if device.StationID != nil {
		stationID = *device.StationID
	}
	_ = s.repo.InsertNotification(ctx, sn, stationID, device.UserID, "cmd_sent", title, content)
}

func (s *DeviceService) GetHistoryData(ctx context.Context, sn, startDate, endDate, period, tz string) ([]map[string]interface{}, error) {
	return s.repo.GetHistoryData(ctx, sn, startDate, endDate, period, tz)
}

func (s *DeviceService) GetStatistics(ctx context.Context, sn, startDate, endDate, period, tz string) (map[string]interface{}, error) {
	return s.repo.GetStatistics(ctx, sn, startDate, endDate, period, tz)
}

func (s *DeviceService) GetControlState(ctx context.Context, sn string) (map[string]interface{}, error) {
	return s.repo.GetControlState(ctx, sn)
}

func (s *DeviceService) ScanLocalNetwork(ctx context.Context, userID int64) ([]*model.Device, error) {
	return []*model.Device{}, nil
}

func (s *DeviceService) GetCommandHistory(ctx context.Context, sn string, page, pageSize int, taskID ...string) ([]map[string]interface{}, int64, error) {
	return s.repo.GetCommandHistory(ctx, sn, page, pageSize, taskID...)
}

func (s *DeviceService) GetTelemetryData(ctx context.Context, sn, startTime, endTime, granularity string) ([]map[string]interface{}, error) {
	return s.repo.GetTelemetryData(ctx, sn, startTime, endTime, granularity)
}

// CountTelemetry 返回区间内的遥测行数（raw）或时间桶数（聚合粒度）。
func (s *DeviceService) CountTelemetry(ctx context.Context, sn, startTime, endTime, granularity, tz string) (int64, error) {
	return s.repo.CountTelemetry(ctx, sn, startTime, endTime, granularity, tz)
}

// GetTelemetryPage 读取一页遥测数据，分页与聚合都在数据库侧完成。
func (s *DeviceService) GetTelemetryPage(ctx context.Context, sn, startTime, endTime, granularity, tz string, desc bool, offset, limit int, fields []string) ([]map[string]interface{}, error) {
	return s.repo.GetTelemetryPage(ctx, sn, startTime, endTime, granularity, tz, desc, offset, limit, fields)
}

func (s *DeviceService) GetLifecycleHistory(ctx context.Context, sn string, page, pageSize int) ([]map[string]interface{}, int64, error) {
	return s.repo.GetLifecycleHistory(ctx, sn, page, pageSize)
}

func (s *DeviceService) Delete(ctx context.Context, sn string) error {
	return s.repo.Delete(ctx, sn)
}

func (s *DeviceService) Update(ctx context.Context, sn string, model string, ratedPower *float64, firmwareArm string, firmwareEsp string) error {
	return s.repo.Update(ctx, sn, model, ratedPower, firmwareArm, firmwareEsp)
}

// UpdateWithModel 按型号同步更新设备：model_id 及型号额定参数（额定功率/电压/频率、电池参数、制造商等）
func (s *DeviceService) UpdateWithModel(ctx context.Context, sn string, m *model.DeviceModel) error {
	return s.repo.UpdateWithModel(ctx, sn, m)
}

func (s *DeviceService) RequestUnbind(ctx context.Context, deviceSN string, requestedBy int64, reason string) (int64, error) {
	return s.repo.RequestUnbind(ctx, deviceSN, requestedBy, reason)
}

func (s *DeviceService) GetUnbindRequests(ctx context.Context, page, pageSize int) ([]map[string]interface{}, int64, error) {
	return s.repo.GetUnbindRequests(ctx, page, pageSize)
}

func (s *DeviceService) ApproveUnbind(ctx context.Context, id, reviewerID int64, comment string) error {
	return s.repo.ApproveUnbind(ctx, id, reviewerID, comment)
}

func (s *DeviceService) RejectUnbind(ctx context.Context, id, reviewerID int64, comment string) error {
	return s.repo.RejectUnbind(ctx, id, reviewerID, comment)
}

// UpdateInstallerID 更新设备的安装商ID
func (s *DeviceService) UpdateInstallerID(ctx context.Context, sn string, installerID int64) error {
	var id *int64
	if installerID > 0 {
		id = &installerID
	}
	return s.repo.UpdateInstallerID(ctx, sn, id)
}

// BatchUpdateInstallerID 批量更新设备的安装商ID
func (s *DeviceService) BatchUpdateInstallerID(ctx context.Context, sns []string, installerID int64) error {
	return s.repo.BatchUpdateInstallerID(ctx, sns, installerID)
}

type AlarmService struct {
	repo *repository.AlarmRepository
}

func NewAlarmService(repo *repository.AlarmRepository) *AlarmService {
	return &AlarmService{repo: repo}
}

func (s *AlarmService) List(ctx context.Context, params repository.AlarmListParams) ([]*model.Alarm, int64, error) {
	return s.repo.List(ctx, params)
}

func (s *AlarmService) GetByDeviceSN(ctx context.Context, sn string, page, pageSize int) ([]*model.Alarm, int64, error) {
	return s.repo.GetByDeviceSN(ctx, sn, page, pageSize)
}

func (s *AlarmService) GetByID(ctx context.Context, id int64) (*model.Alarm, error) {
	return s.repo.GetByID(ctx, id)
}

func (s *AlarmService) MarkHandled(ctx context.Context, id int64, userID int64) error {
	return s.repo.MarkHandled(ctx, id, userID)
}

func (s *AlarmService) MarkRead(ctx context.Context, ids []int64, userID int64) error {
	return s.repo.MarkRead(ctx, ids, userID)
}

func (s *AlarmService) GetStats(ctx context.Context, userID int64, isSystemAdmin bool) (map[string]interface{}, error) {
	return s.repo.GetStats(ctx, userID, isSystemAdmin)
}

func (s *AlarmService) MarkIgnored(ctx context.Context, id int64) error {
	return s.repo.MarkIgnored(ctx, id)
}

func (s *AlarmService) Delete(ctx context.Context, id int64) error {
	return s.repo.Delete(ctx, id)
}

func (s *AlarmService) ClearAll(ctx context.Context) error {
	return s.repo.ClearAll(ctx)
}

type StatisticsService struct {
	deviceRepo  *repository.DeviceRepository
	stationRepo *repository.StationRepository
}

func NewStatisticsService(deviceRepo *repository.DeviceRepository, stationRepo *repository.StationRepository) *StatisticsService {
	return &StatisticsService{
		deviceRepo:  deviceRepo,
		stationRepo: stationRepo,
	}
}

func (s *StatisticsService) GetOverview(ctx context.Context, userID int64, tz string) (map[string]interface{}, error) {
	return s.deviceRepo.GetOverview(ctx, userID, tz)
}

func (s *StatisticsService) GetTrend(ctx context.Context, userID int64, period, tz string) ([]map[string]interface{}, error) {
	return s.deviceRepo.GetTrend(ctx, userID, period, tz)
}
