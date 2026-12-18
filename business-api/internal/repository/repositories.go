package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"inv-api-server/internal/model"
	"inv-api-server/pkg/timezone"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

// DataFreshnessChecker 数据新鲜度检查器
type DataFreshnessChecker struct {
	ReportMaxAge    time.Duration // 遥测数据最大年龄（默认 10 分钟）
	HeartbeatMaxAge time.Duration // 心跳数据最大年龄（默认 2 分钟）
}

// NewDataFreshnessChecker 创建新鲜度检查器
func NewDataFreshnessChecker() *DataFreshnessChecker {
	return &DataFreshnessChecker{
		ReportMaxAge:    10 * time.Minute,
		HeartbeatMaxAge: 2 * time.Minute,
	}
}

// IsDataFresh 综合判断数据是否新鲜
// reportTime: 最后一次遥测数据上报时间
// heartbeatTime: 最后心跳包时间戳
// now: 当前时间
func (c *DataFreshnessChecker) IsDataFresh(reportTime, heartbeatTime, now time.Time) bool {
	reportAge := now.Sub(reportTime)
	heartbeatAge := now.Sub(heartbeatTime)

	// 严格标准：心跳 < 2min 且 遥测 < 10min → 视为最新
	if reportAge > c.ReportMaxAge || heartbeatAge > c.HeartbeatMaxAge {
		return false
	}
	return true
}

// IsHeartbeatFresh 仅检查心跳新鲜度
func (c *DataFreshnessChecker) IsHeartbeatFresh(heartbeatTime, now time.Time) bool {
	return now.Sub(heartbeatTime) <= c.HeartbeatMaxAge
}

// IsReportFresh 仅检查遥测数据新鲜度
func (c *DataFreshnessChecker) IsReportFresh(reportTime, now time.Time) bool {
	return now.Sub(reportTime) <= c.ReportMaxAge
}

type UserRepository struct {
	db    *pgxpool.Pool
	cache *redis.Client
}

// userCreateInsertSQL 是用户注册入库的统一 INSERT 语句，Create 与
// CreateWithTx 共用；country 为注册时选择的国家/地区代码，空串落 NULL。
const userCreateInsertSQL = `
	INSERT INTO users (phone, email, password_hash, nickname, avatar, is_system_admin, status, country, created_at, updated_at)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW(), NOW())
	RETURNING id, created_at, updated_at
`

func NewUserRepository(db *pgxpool.Pool, cache *redis.Client) *UserRepository {
	return &UserRepository{db: db, cache: cache}
}

func (r *UserRepository) IsUserInScope(ctx context.Context, actorID, targetID int64) (bool, error) {
	var allowed bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM v_user_hierarchy
			WHERE ancestor_id = $1 AND descendant_id = $2
		)
	`, actorID, targetID).Scan(&allowed)
	return allowed, err
}

func (r *UserRepository) GetByID(ctx context.Context, id int64) (*model.User, error) {
	query := `
		SELECT id, COALESCE(phone,''), COALESCE(email,''), password_hash, COALESCE(nickname,''), COALESCE(avatar,''), is_system_admin, region_id, status,
			   COALESCE(timezone,'Asia/Shanghai'), COALESCE(country,''), COALESCE(region_name,''), COALESCE(bio,''), last_login_at, COALESCE(last_login_ip,''), created_at, updated_at
		FROM users WHERE id = $1 AND deleted_at IS NULL
	`

	var user model.User
	var regionID sql.NullInt64
	var lastLoginAt sql.NullTime

	err := r.db.QueryRow(ctx, query, id).Scan(
		&user.ID, &user.Phone, &user.Email, &user.PasswordHash, &user.Nickname, &user.Avatar,
		&user.IsSystemAdmin, &regionID, &user.Status, &user.Timezone,
		&user.Country, &user.RegionName, &user.Bio, &lastLoginAt, &user.LastLoginIP,
		&user.CreatedAt, &user.UpdatedAt,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	if regionID.Valid {
		user.RegionID = &regionID.Int64
	}
	if lastLoginAt.Valid {
		user.LastLoginAt = &lastLoginAt.Time
	}

	return &user, nil
}

func (r *UserRepository) GetByPhone(ctx context.Context, phone string) (*model.User, error) {
	query := `
		SELECT id, COALESCE(phone,''), COALESCE(email,''), password_hash, nickname, avatar, is_system_admin, region_id, status,
			   COALESCE(country,''), last_login_at, last_login_ip, created_at, updated_at
		FROM users WHERE phone = $1 AND deleted_at IS NULL
	`

	var user model.User
	var regionID sql.NullInt64
	var lastLoginAt sql.NullTime
	var nickname, avatar, lastLoginIP sql.NullString

	err := r.db.QueryRow(ctx, query, phone).Scan(
		&user.ID, &user.Phone, &user.Email, &user.PasswordHash, &nickname, &avatar,
		&user.IsSystemAdmin, &regionID, &user.Status, &user.Country, &lastLoginAt, &lastLoginIP,
		&user.CreatedAt, &user.UpdatedAt,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	if nickname.Valid {
		user.Nickname = nickname.String
	}
	if avatar.Valid {
		user.Avatar = avatar.String
	}
	if regionID.Valid {
		user.RegionID = &regionID.Int64
	}
	if lastLoginAt.Valid {
		user.LastLoginAt = &lastLoginAt.Time
	}
	if lastLoginIP.Valid {
		user.LastLoginIP = lastLoginIP.String
	}

	return &user, nil
}

func (r *UserRepository) Create(ctx context.Context, user *model.User) error {
	query := userCreateInsertSQL

	// 空串转 NULL：phone/email 均有 UNIQUE 约束，避免多个空串冲突
	var phone interface{}
	if user.Phone != "" {
		phone = user.Phone
	}
	var email interface{}
	if user.Email != "" {
		email = user.Email
	}
	// 空串转 NULL：country 未选择时不落库
	var country interface{}
	if user.Country != "" {
		country = user.Country
	}

	return r.db.QueryRow(ctx, query,
		phone, email, user.PasswordHash, user.Nickname, user.Avatar, user.IsSystemAdmin, user.Status, country,
	).Scan(&user.ID, &user.CreatedAt, &user.UpdatedAt)
}

// CreateWithTx creates a user within a transaction
func (r *UserRepository) CreateWithTx(ctx context.Context, tx pgx.Tx, user *model.User) error {
	query := userCreateInsertSQL

	// 空串转 NULL：phone/email 均有 UNIQUE 约束，避免多个空串冲突
	var phone interface{}
	if user.Phone != "" {
		phone = user.Phone
	}
	var email interface{}
	if user.Email != "" {
		email = user.Email
	}
	// 空串转 NULL：country 未选择时不落库
	var country interface{}
	if user.Country != "" {
		country = user.Country
	}

	return tx.QueryRow(ctx, query,
		phone, email, user.PasswordHash, user.Nickname, user.Avatar, user.IsSystemAdmin, user.Status, country,
	).Scan(&user.ID, &user.CreatedAt, &user.UpdatedAt)
}

// GetByEmail 根据邮箱查询用户
func (r *UserRepository) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	query := `
		SELECT id, COALESCE(phone,''), COALESCE(email,''), password_hash, nickname, avatar, is_system_admin, region_id, status,
			   COALESCE(timezone,'Asia/Shanghai'), COALESCE(country,''), last_login_at, last_login_ip, created_at, updated_at
		FROM users WHERE email = $1 AND deleted_at IS NULL
	`

	var user model.User
	var regionID sql.NullInt64
	var lastLoginAt sql.NullTime
	var nickname, avatar, lastLoginIP sql.NullString

	err := r.db.QueryRow(ctx, query, email).Scan(
		&user.ID, &user.Phone, &user.Email, &user.PasswordHash, &nickname, &avatar,
		&user.IsSystemAdmin, &regionID, &user.Status, &user.Timezone, &user.Country, &lastLoginAt, &lastLoginIP,
		&user.CreatedAt, &user.UpdatedAt,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	if nickname.Valid {
		user.Nickname = nickname.String
	}
	if avatar.Valid {
		user.Avatar = avatar.String
	}
	if regionID.Valid {
		user.RegionID = &regionID.Int64
	}
	if lastLoginAt.Valid {
		user.LastLoginAt = &lastLoginAt.Time
	}
	if lastLoginIP.Valid {
		user.LastLoginIP = lastLoginIP.String
	}

	return &user, nil
}

func (r *UserRepository) GetByNickname(ctx context.Context, nickname string) (*model.User, error) {
	query := `
		SELECT id, COALESCE(phone,''), COALESCE(email,''), password_hash, nickname, avatar, is_system_admin, region_id, status,
			   last_login_at, last_login_ip, created_at, updated_at
		FROM users WHERE nickname = $1 AND deleted_at IS NULL LIMIT 1
	`

	var user model.User
	var regionID sql.NullInt64
	var lastLoginAt sql.NullTime
	var n, avatar, lastLoginIP sql.NullString

	err := r.db.QueryRow(ctx, query, nickname).Scan(
		&user.ID, &user.Phone, &user.Email, &user.PasswordHash, &n, &avatar,
		&user.IsSystemAdmin, &regionID, &user.Status, &lastLoginAt, &lastLoginIP,
		&user.CreatedAt, &user.UpdatedAt,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	if n.Valid {
		user.Nickname = n.String
	}
	if avatar.Valid {
		user.Avatar = avatar.String
	}
	if regionID.Valid {
		user.RegionID = &regionID.Int64
	}
	if lastLoginAt.Valid {
		user.LastLoginAt = &lastLoginAt.Time
	}
	if lastLoginIP.Valid {
		user.LastLoginIP = lastLoginIP.String
	}

	return &user, nil
}

func (r *UserRepository) UpdatePassword(ctx context.Context, userID int64, passwordHash string) error {
	query := `UPDATE users SET password_hash = $1, session_version = session_version + 1, updated_at = NOW() WHERE id = $2`
	_, err := r.db.Exec(ctx, query, passwordHash, userID)
	return err
}

func (r *UserRepository) UpdateProfile(ctx context.Context, userID int64, nickname, avatar, tz, country, regionName, bio string) error {
	// 只更新非空字段，避免覆盖现有数据
	query := `UPDATE users SET updated_at = NOW()`
	args := []interface{}{}
	argIdx := 1

	if nickname != "" {
		query += `, nickname = $` + strconv.Itoa(argIdx)
		args = append(args, nickname)
		argIdx++
	}
	if avatar != "" {
		query += `, avatar = $` + strconv.Itoa(argIdx)
		args = append(args, avatar)
		argIdx++
	}
	if tz != "" {
		query += `, timezone = $` + strconv.Itoa(argIdx)
		args = append(args, tz)
		argIdx++
	}
	if country != "" {
		query += `, country = $` + strconv.Itoa(argIdx)
		args = append(args, country)
		argIdx++
	}
	if regionName != "" {
		query += `, region_name = $` + strconv.Itoa(argIdx)
		args = append(args, regionName)
		argIdx++
	}
	if bio != "" {
		query += `, bio = $` + strconv.Itoa(argIdx)
		args = append(args, bio)
		argIdx++
	}

	query += ` WHERE id = $` + strconv.Itoa(argIdx)
	args = append(args, userID)

	_, err := r.db.Exec(ctx, query, args...)
	return err
}

func (r *UserRepository) UpdateLoginInfo(ctx context.Context, userID int64, ip string) error {
	query := `UPDATE users SET last_login_at = NOW(), last_login_ip = $1 WHERE id = $2`
	_, err := r.db.Exec(ctx, query, ip, userID)
	return err
}

func (r *UserRepository) UpdatePhone(ctx context.Context, userID int64, phone string) error {
	query := `UPDATE users SET phone = $1, updated_at = NOW() WHERE id = $2`
	_, err := r.db.Exec(ctx, query, phone, userID)
	return err
}

func (r *UserRepository) UpdateEmail(ctx context.Context, userID int64, email string) error {
	query := `UPDATE users SET email = $1, updated_at = NOW() WHERE id = $2`
	_, err := r.db.Exec(ctx, query, email, userID)
	return err
}

func (r *UserRepository) Delete(ctx context.Context, userID int64) error {
	query := `UPDATE users SET deleted_at = NOW() WHERE id = $1`
	_, err := r.db.Exec(ctx, query, userID)
	return err
}

func (r *UserRepository) ListAll(ctx context.Context) ([]model.User, error) {
	query := `
		SELECT id, COALESCE(phone,''), COALESCE(email,''), password_hash, COALESCE(nickname,''), COALESCE(avatar,''), is_system_admin, region_id, status,
		       last_login_at, COALESCE(last_login_ip,''), created_at, updated_at
		FROM users WHERE deleted_at IS NULL ORDER BY id DESC
	`
	return r.queryUsers(ctx, query)
}

type ListUsersParams struct {
	Page     int
	PageSize int
	Keyword  string
	Status   int
	// OrgRole 按用户所属组织的类型（organizations.org_type，取值为
	// manufacturer/agent/distributor/installer/customer）过滤用户。
	// 空串表示不过滤；"org_admin" 是 "manufacturer" 在管理端的展示别名，
	// 会归一化后参与过滤。非法值匹配不到任何组织，结果为空。
	OrgRole string
}

type ListUsersResult struct {
	Items []model.User
	Total int64
}

// applyUserListOrgRoleFilter 向用户列表查询与计数查询追加
// "用户存在指定组织类型的 active 成员关系" 过滤条件。
// 使用 EXISTS 保证用户属于多个组织（或同类型组织多次加入）时不产生重复行。
// orgRole 为空时原样返回，查询行为不变。
func applyUserListOrgRoleFilter(baseQuery, countQuery string, args []interface{}, orgRole string) (string, string, []interface{}) {
	if orgRole == "" {
		return baseQuery, countQuery, args
	}
	if orgRole == "org_admin" {
		// 管理端将 manufacturer 组织类型展示为 org_admin（见 AdminHandler.ListUsers）
		orgRole = "manufacturer"
	}
	clause := fmt.Sprintf(` AND EXISTS (
		SELECT 1 FROM organization_memberships om
		JOIN organizations o ON o.id = om.organization_id AND o.deleted_at IS NULL
		WHERE om.user_id = users.id AND om.status = 'active' AND o.org_type = $%d
	)`, len(args)+1)
	return baseQuery + clause, countQuery + clause, append(args, orgRole)
}

func (r *UserRepository) List(ctx context.Context, params ListUsersParams) (*ListUsersResult, error) {
	offset := (params.Page - 1) * params.PageSize

	baseQuery := `
		SELECT id, COALESCE(phone,''), COALESCE(email,''), password_hash, COALESCE(nickname,''), COALESCE(avatar,''), is_system_admin, region_id, status,
		       last_login_at, COALESCE(last_login_ip,''), created_at, updated_at
		FROM users WHERE deleted_at IS NULL
	`
	countQuery := `SELECT COUNT(*) FROM users WHERE deleted_at IS NULL`
	args := []interface{}{}

	if params.Keyword != "" {
		baseQuery += ` AND (phone ILIKE $1 OR email ILIKE $1 OR nickname ILIKE $1)`
		countQuery += ` AND (phone ILIKE $1 OR email ILIKE $1 OR nickname ILIKE $1)`
		args = append(args, "%"+params.Keyword+"%")
	}

	if params.Status >= 0 {
		baseQuery += fmt.Sprintf(" AND status = $%d", len(args)+1)
		countQuery += fmt.Sprintf(" AND status = $%d", len(args)+1)
		args = append(args, params.Status)
	}

	baseQuery, countQuery, args = applyUserListOrgRoleFilter(baseQuery, countQuery, args, params.OrgRole)

	var total int64
	countArgs := make([]interface{}, len(args))
	copy(countArgs, args)
	if err := r.db.QueryRow(ctx, countQuery, countArgs...).Scan(&total); err != nil {
		return nil, err
	}

	baseQuery += ` ORDER BY id DESC LIMIT $` + fmt.Sprintf("%d", len(args)+1) + ` OFFSET $` + fmt.Sprintf("%d", len(args)+2)
	args = append(args, params.PageSize, offset)

	rows, err := r.db.Query(ctx, baseQuery, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []model.User
	for rows.Next() {
		var user model.User
		var regionID sql.NullInt64
		var lastLoginAt sql.NullTime
		err := rows.Scan(&user.ID, &user.Phone, &user.Email, &user.PasswordHash,
			&user.Nickname, &user.Avatar, &user.IsSystemAdmin, &regionID, &user.Status,
			&lastLoginAt, &user.LastLoginIP, &user.CreatedAt, &user.UpdatedAt)
		if err != nil {
			return nil, err
		}
		if regionID.Valid {
			user.RegionID = &regionID.Int64
		}
		if lastLoginAt.Valid {
			user.LastLoginAt = &lastLoginAt.Time
		}
		user.PasswordHash = ""
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if users == nil {
		users = []model.User{}
	}

	return &ListUsersResult{
		Items: users,
		Total: total,
	}, nil
}

// Deprecated: Use organization-based role assignments instead. Will be removed in Phase 8.
// The legacy users.role column was removed by migration 076; the dual model maps
// role == 0 (system admin) onto the is_system_admin flag.
func (r *UserRepository) UpdateStatus(ctx context.Context, userID int64, status int) error {
	_, err := r.db.Exec(ctx, "UPDATE users SET status = $1, session_version = session_version + 1, updated_at = NOW() WHERE id = $2", status, userID)
	if err == nil {
		r.invalidateUserPermissionCache(ctx, userID)
	}
	return err
}

func (r *UserRepository) invalidateUserPermissionCache(ctx context.Context, userID int64) {
	if r.cache == nil {
		return
	}
	r.cache.Del(ctx, fmt.Sprintf("rbac:user:%d", userID))
}

func (r *UserRepository) queryUsers(ctx context.Context, query string) ([]model.User, error) {
	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []model.User
	for rows.Next() {
		var user model.User
		var regionID sql.NullInt64
		var lastLoginAt sql.NullTime
		err := rows.Scan(&user.ID, &user.Phone, &user.Email, &user.PasswordHash,
			&user.Nickname, &user.Avatar, &user.IsSystemAdmin, &regionID, &user.Status,
			&lastLoginAt, &user.LastLoginIP, &user.CreatedAt, &user.UpdatedAt)
		if err != nil {
			continue
		}
		if regionID.Valid {
			user.RegionID = &regionID.Int64
		}
		if lastLoginAt.Valid {
			user.LastLoginAt = &lastLoginAt.Time
		}
		users = append(users, user)
	}
	return users, nil
}

// GetUserPermissionCodes returns the distinct permission codes granted to a
// user through their active organization memberships and role assignments
// (new organization-based permission system).
func (r *UserRepository) GetUserPermissionCodes(ctx context.Context, userID int64) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT pg.permission_code
		FROM organization_memberships m
		JOIN membership_role_assignments ra
		  ON ra.root_tenant_id = m.root_tenant_id
		 AND ra.organization_id = m.organization_id
		 AND ra.membership_id = m.id
		JOIN role_permission_grants pg
		  ON pg.root_tenant_id = ra.root_tenant_id
		 AND pg.organization_id = ra.organization_id
		 AND pg.role_assignment_id = ra.id
		WHERE m.user_id = $1 AND m.status = 'active' AND ra.status = 'active'
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	codes := make([]string, 0)
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return codes, nil
}

type StationRepository struct {
	db *pgxpool.Pool
}

// stationListSelectColumns keeps list reads safe for legacy rows created before
// optional station fields received application defaults. The Station model uses
// non-nullable Go scalars, so every nullable database column must be normalized
// before pgx scans it.
const stationListSelectColumns = `id, user_id, name,
	COALESCE(country, ''), COALESCE(province, ''), COALESCE(city, ''), COALESCE(district, ''),
	COALESCE(address, ''), COALESCE(capacity, 0), COALESCE(panel_count, 0),
	COALESCE(latitude, 0), COALESCE(longitude, 0),
	COALESCE(timezone, 'Asia/Shanghai'), status, card_image_url, created_at, updated_at`

func NewStationRepository(db *pgxpool.Pool) *StationRepository {
	return &StationRepository{db: db}
}

func (r *StationRepository) HasAccess(ctx context.Context, userID, stationID int64) (bool, error) {
	var allowed bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM v_user_station_access
			WHERE user_id = $1 AND station_id = $2
		)
	`, userID, stationID).Scan(&allowed)
	return allowed, err
}

func (r *StationRepository) Create(ctx context.Context, station *model.Station) error {
	query := `
		INSERT INTO stations (user_id, name, country, province, city, district, address, capacity,
							  panel_count, latitude, longitude, timezone, status, card_image_url, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NOW(), NOW())
		RETURNING id, created_at, updated_at
	`

	return r.db.QueryRow(ctx, query,
		station.UserID, station.Name, station.Country, station.Province, station.City, station.District,
		station.Address, station.Capacity, station.PanelCount,
		station.Latitude, station.Longitude, station.Timezone, station.Status, station.CardImageURL,
	).Scan(&station.ID, &station.CreatedAt, &station.UpdatedAt)
}

func (r *StationRepository) Update(ctx context.Context, station *model.Station) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	query := `
		UPDATE stations SET name = $1, country = $2, province = $3, city = $4, district = $5, address = $6,
							 capacity = $7, panel_count = $8,
							 peak_price = $9, valley_price = $10,
							 latitude = $11, longitude = $12, timezone = $13,
							 card_image_url = $14, updated_at = NOW()
		WHERE id = $15
	`

	_, err = tx.Exec(ctx, query,
		station.Name, station.Country, station.Province, station.City, station.District, station.Address,
		station.Capacity, station.PanelCount,
		station.PeakPrice, station.ValleyPrice,
		station.Latitude, station.Longitude, station.Timezone, station.CardImageURL, station.ID,
	)
	if err != nil {
		return err
	}

	// 级联更新该电站下所有设备的 timezone
	_, err = tx.Exec(ctx, `UPDATE devices SET timezone = $1 WHERE station_id = $2 AND deleted_at IS NULL`, station.Timezone, station.ID)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *StationRepository) Delete(ctx context.Context, id int64) error {
	query := `UPDATE stations SET deleted_at = NOW() WHERE id = $1`
	_, err := r.db.Exec(ctx, query, id)
	return err
}

func (r *StationRepository) Assign(ctx context.Context, id int64, userID int64) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `UPDATE stations SET user_id = $1, updated_at = NOW() WHERE id = $2 AND deleted_at IS NULL`, userID, id)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `UPDATE devices SET user_id = $1, updated_at = NOW() WHERE station_id = $2 AND deleted_at IS NULL`, userID, id)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *StationRepository) GetByID(ctx context.Context, id int64) (*model.Station, error) {
	query := `
		SELECT id, user_id, name,
			COALESCE(country, ''), COALESCE(province, ''), COALESCE(city, ''), COALESCE(district, ''),
			COALESCE(address, ''), COALESCE(capacity, 0), COALESCE(panel_count, 0),
			COALESCE(latitude, 0), COALESCE(longitude, 0),
			COALESCE(timezone, 'Asia/Shanghai'), status, card_image_url, created_at, updated_at
		FROM stations WHERE id = $1 AND deleted_at IS NULL
	`

	var station model.Station
	err := r.db.QueryRow(ctx, query, id).Scan(
		&station.ID, &station.UserID, &station.Name, &station.Country, &station.Province, &station.City,
		&station.District, &station.Address, &station.Capacity, &station.PanelCount,
		&station.Latitude, &station.Longitude, &station.Timezone,
		&station.Status, &station.CardImageURL, &station.CreatedAt, &station.UpdatedAt,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	return &station, nil
}

func (r *StationRepository) GetByUserID(ctx context.Context, userID int64, page, pageSize int) ([]*model.Station, int64, error) {
	offset := (page - 1) * pageSize

	countQuery := `SELECT COUNT(*) FROM stations WHERE user_id = $1 AND deleted_at IS NULL`
	var total int64
	if err := r.db.QueryRow(ctx, countQuery, userID).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `SELECT ` + stationListSelectColumns + `
			FROM stations WHERE user_id = $1 AND deleted_at IS NULL
			ORDER BY sort_order, created_at DESC, id
			LIMIT $2 OFFSET $3
		`

	rows, err := r.db.Query(ctx, query, userID, pageSize, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	stations := make([]*model.Station, 0)
	for rows.Next() {
		var station model.Station
		if err := rows.Scan(
			&station.ID, &station.UserID, &station.Name, &station.Country, &station.Province, &station.City,
			&station.District, &station.Address, &station.Capacity, &station.PanelCount,
			&station.Latitude, &station.Longitude, &station.Timezone,
			&station.Status, &station.CardImageURL, &station.CreatedAt, &station.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		stations = append(stations, &station)
	}

	return stations, total, nil
}

func (r *StationRepository) GetAll(ctx context.Context, page, pageSize int) ([]*model.Station, int64, error) {
	offset := (page - 1) * pageSize

	countQuery := `SELECT COUNT(*) FROM stations WHERE deleted_at IS NULL`
	var total int64
	if err := r.db.QueryRow(ctx, countQuery).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `SELECT ` + stationListSelectColumns + `
			FROM stations WHERE deleted_at IS NULL
			ORDER BY sort_order, created_at DESC, id
			LIMIT $1 OFFSET $2
		`

	rows, err := r.db.Query(ctx, query, pageSize, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	stations := make([]*model.Station, 0)
	for rows.Next() {
		var station model.Station
		if err := rows.Scan(
			&station.ID, &station.UserID, &station.Name, &station.Country, &station.Province, &station.City,
			&station.District, &station.Address, &station.Capacity, &station.PanelCount,
			&station.Latitude, &station.Longitude, &station.Timezone,
			&station.Status, &station.CardImageURL, &station.CreatedAt, &station.UpdatedAt,
		); err != nil {
			return nil, 0, err
		}
		stations = append(stations, &station)
	}

	return stations, total, nil
}

func (r *StationRepository) GetDayData(ctx context.Context, stationID int64, date string) (*model.StationDayData, error) {
	query := `
		WITH energy AS (
			SELECT COUNT(*) AS samples, ROUND(COALESCE(SUM(e.pv_energy),0)::numeric,2)::float8 AS produced,
				ROUND(COALESCE(SUM(e.load_energy),0)::numeric,2)::float8 AS consumed, COALESCE(MAX(e.max_ac_power),0) AS max_power
			FROM device_energy_day e JOIN devices d ON d.sn=e.device_sn
			WHERE d.station_id=$1 AND d.deleted_at IS NULL AND e.stat_date=$2::date
		), device_counts AS (
			SELECT COUNT(*) AS total, COUNT(*) FILTER (WHERE status=1) AS online,
				COUNT(*) FILTER (WHERE status=2) AS fault
			FROM devices WHERE station_id=$1 AND deleted_at IS NULL
		)
		SELECT $1::bigint,$2::date,energy.produced,energy.consumed,0::double precision,0::double precision,
			energy.max_power,device_counts.total,device_counts.online,device_counts.fault,0::double precision
		FROM energy CROSS JOIN device_counts WHERE energy.samples > 0
	`

	var data model.StationDayData
	err := r.db.QueryRow(ctx, query, stationID, date).Scan(
		&data.StationID, &data.DataDate, &data.EnergyProduce, &data.EnergyConsume,
		&data.EnergySell, &data.EnergyBuy, &data.MaxPower, &data.DeviceCount,
		&data.OnlineCount, &data.FaultCount, &data.Income,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	return &data, nil
}

type DeviceRepository struct {
	db    *pgxpool.Pool
	cache *redis.Client
}

// deviceListSelectColumns mirrors the Device scan order used by both list
// methods. Nullable database columns are normalized because Device deliberately
// exposes scalar JSON fields rather than sql.Null* implementation details.
const deviceListSelectColumns = `d.id, d.sn, COALESCE(d.model, ''), COALESCE(d.model_id, 0), COALESCE(dm.category, ''), COALESCE(d.manufacturer,''), COALESCE(d.firmware_arm,''), COALESCE(d.firmware_esp,''),
	COALESCE(d.firmware_dsp,''), COALESCE(d.firmware_bms,''), COALESCE(d.main_version,''),
	COALESCE(d.device_type,''), COALESCE(d.rated_power,0), COALESCE(d.rated_voltage,0), COALESCE(d.rated_freq,0),
	COALESCE(d.battery_voltage,0), COALESCE(d.battery_type,''), COALESCE(d.cell_count,0),
	d.station_id, d.user_id, d.status, COALESCE(d.timezone,'Asia/Shanghai'),
	COALESCE(rd.total_active_power, 0), COALESCE(rd.daily_energy, 0),
	d.last_online_at, d.created_at, d.updated_at, COALESCE(s.name, '') as station_name,
	COALESCE(d.alias, ''), COALESCE(d.remark, ''), COALESCE(d.rated_power_w,0), rd.updated_at`

func NewDeviceRepository(db *pgxpool.Pool, cache *redis.Client) *DeviceRepository {
	return &DeviceRepository{db: db, cache: cache}
}

func (r *DeviceRepository) HasDataPermission(ctx context.Context, userID int64, sn string) bool {
	var deviceUserID int64
	err := r.db.QueryRow(ctx, `SELECT COALESCE(user_id, 0) FROM devices WHERE sn = $1 AND deleted_at IS NULL`, sn).Scan(&deviceUserID)
	if err != nil {
		return false
	}

	if deviceUserID == userID {
		return true
	}

	var count int
	err = r.db.QueryRow(ctx, `SELECT COUNT(*) FROM user_device_rel WHERE user_id = $1 AND device_sn = $2`, userID, sn).Scan(&count)
	if err != nil {
		return false
	}

	return count > 0
}

// HasOfflineLogDeviceAccess checks the authenticated uploader's current
// management scope for one device. It intentionally derives identity from the
// JWT user id supplied by the service, not any client-provided log field.
//
// This keeps the pre-v2 audit table compatible with the established device
// hierarchy and explicit sharing semantics. Fine-grained organization grant
// pairing is introduced with the v2 audit migration/API.
func (r *DeviceRepository) HasOfflineLogDeviceAccess(ctx context.Context, userID int64, sn string) (bool, error) {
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
					SELECT 1 FROM users actor
					WHERE actor.id = $1
					  AND actor.is_system_admin = TRUE
					  AND actor.status = 1
					  AND actor.deleted_at IS NULL
				)
				OR EXISTS (
					SELECT 1 FROM v_user_hierarchy hierarchy
					WHERE hierarchy.ancestor_id = $1
					  AND hierarchy.descendant_id = d.user_id
				)
				OR EXISTS (
					SELECT 1 FROM user_device_rel relation
					WHERE relation.user_id = $1
					  AND relation.device_sn = d.sn
				)
			  )
		)
	`, userID, sn).Scan(&allowed)
	return allowed, err
}

func (r *DeviceRepository) GetAllowedDeviceSNs(ctx context.Context, userID int64) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT sn FROM (
			SELECT sn FROM devices WHERE user_id = $1 AND deleted_at IS NULL
			UNION
			SELECT d.sn FROM user_device_rel udr
			JOIN devices d ON d.sn = udr.device_sn AND d.deleted_at IS NULL
			WHERE udr.user_id = $1
		) allowed ORDER BY sn`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sns []string
	for rows.Next() {
		var sn string
		if err := rows.Scan(&sn); err != nil {
			continue
		}
		sns = append(sns, sn)
	}
	return sns, nil
}

func (r *DeviceRepository) GetBySN(ctx context.Context, sn string) (*model.Device, error) {
	query := `
		SELECT d.id, d.sn, d.model, COALESCE(d.model_id, 0), COALESCE(dm.category, ''), COALESCE(d.manufacturer,''), COALESCE(d.firmware_arm,''), COALESCE(d.firmware_esp,''),
			   COALESCE(d.firmware_dsp,''), COALESCE(d.firmware_bms,''), COALESCE(d.main_version,''),
			   COALESCE(d.device_type,''), COALESCE(d.rated_power,0), COALESCE(d.rated_voltage,0), COALESCE(d.rated_freq,0),
			   COALESCE(d.battery_voltage,0), COALESCE(d.battery_type,''), COALESCE(d.cell_count,0),
			   d.station_id, d.user_id, d.status, COALESCE(d.timezone,'Asia/Shanghai'),
			   COALESCE(rd.total_active_power, 0), COALESCE(rd.daily_energy, 0),
			   d.last_online_at, d.created_at, d.updated_at,
			   COALESCE(d.alias, ''), COALESCE(d.remark, ''),
			   COALESCE(d.phase, ''), COALESCE(d.inverter_module, ''), COALESCE(d.hardware_version, ''), COALESCE(d.bootloader_version, ''),
			   COALESCE(d.rated_power_w, 0), d.info_reported_at, COALESCE(d.reported_model,''), rd.updated_at, COALESCE(dm.model_code,'')
		FROM devices d
		LEFT JOIN device_models dm ON d.model_id = dm.id
		LEFT JOIN v_device_latest rd ON rd.device_sn = d.sn
		WHERE d.sn = $1 AND d.deleted_at IS NULL
	`

	var device model.Device
	var stationID sql.NullInt64
	var lastOnlineAt sql.NullTime
	var infoReportedAt sql.NullTime

	err := r.db.QueryRow(ctx, query, sn).Scan(
		&device.ID, &device.SN, &device.Model, &device.ModelID, &device.ModelCategory, &device.Manufacturer,
		&device.FirmwareArm, &device.FirmwareEsp,
		&device.FirmwareDSP, &device.FirmwareBMS, &device.MainVersion,
		&device.DeviceType,
		&device.RatedPower, &device.RatedVoltage, &device.RatedFreq,
		&device.BatteryVoltage, &device.BatteryType, &device.CellCount,
		&stationID, &device.UserID, &device.Status, &device.Timezone,
		&device.CurrentPower, &device.DailyEnergy,
		&lastOnlineAt,
		&device.CreatedAt, &device.UpdatedAt,
		&device.Alias, &device.Remark,
		&device.Phase, &device.InverterModule, &device.HardwareVersion, &device.BootloaderVersion,
		&device.RatedPowerW, &infoReportedAt, &device.ReportedModel, &device.TelemetryUpdatedAt, &device.BoundModel,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	if stationID.Valid {
		device.StationID = &stationID.Int64
	}
	if lastOnlineAt.Valid {
		device.LastOnlineAt = &lastOnlineAt.Time
	}
	if infoReportedAt.Valid {
		device.InfoReportedAt = &infoReportedAt.Time
	}

	return &device, nil
}

// DeviceListParams 设备列表查询参数（DeviceRepository.List / DeviceService.List 共用）。
// Status < 0 表示不过滤状态；LastOnlineStart/LastOnlineEnd 为可选的最后在线时间范围。
type DeviceListParams struct {
	Issue           string
	ScopePlan       *model.ScopePlan
	UserID          int64
	StationID       int64
	Status          int
	Keyword         string
	Model           string
	LastOnlineStart *time.Time
	LastOnlineEnd   *time.Time
	Page            int
	PageSize        int
	IsSystemAdmin   bool
}

// appendDeviceListFilters 向设备列表查询追加共享过滤条件
// （电站/状态/关键字/型号前缀/最后在线时间范围）。
// baseQuery 需已包含 FROM/WHERE 骨架；返回拼接后的查询、更新后的参数
// 与下一个可用占位符序号。分页查询与 COUNT 查询共用本函数，保证两者条件一致。
// 过滤参数为零值时原样返回，查询行为不变。
func appendDeviceListFilters(baseQuery string, args []interface{}, argIdx int, stationID int64, status int, keyword, modelStr string, lastOnlineStart, lastOnlineEnd *time.Time) (string, []interface{}, int) {
	if stationID > 0 {
		baseQuery += fmt.Sprintf(" AND d.station_id = $%d", argIdx)
		args = append(args, stationID)
		argIdx++
	}

	if status >= 0 {
		baseQuery += fmt.Sprintf(" AND d.status = $%d", argIdx)
		args = append(args, status)
		argIdx++
	}

	if keyword != "" {
		baseQuery += fmt.Sprintf(" AND (d.sn ILIKE $%d OR d.model ILIKE $%d OR dm.model_code ILIKE $%d OR dm.model_name ILIKE $%d)", argIdx, argIdx, argIdx, argIdx)
		args = append(args, "%"+keyword+"%")
		argIdx++
	}

	// d.model 为 VARCHAR 型号字符串，按前缀匹配（完整型号即精确匹配）
	if modelStr != "" {
		baseQuery += fmt.Sprintf(" AND d.model ILIKE $%d", argIdx)
		args = append(args, modelStr+"%")
		argIdx++
	}

	if lastOnlineStart != nil {
		baseQuery += fmt.Sprintf(" AND d.last_online_at >= $%d", argIdx)
		args = append(args, *lastOnlineStart)
		argIdx++
	}

	if lastOnlineEnd != nil {
		baseQuery += fmt.Sprintf(" AND d.last_online_at <= $%d", argIdx)
		args = append(args, *lastOnlineEnd)
		argIdx++
	}

	return baseQuery, args, argIdx
}

// deviceListFromClauses 返回设备列表查询的 FROM/WHERE 骨架。
// 分页查询含 v_device_latest 关联以取实时字段，COUNT 查询无需该关联。
func deviceListFromClauses() (listFrom, countFrom string) {
	listFrom = ` FROM devices d LEFT JOIN device_models dm ON d.model_id = dm.id LEFT JOIN v_device_latest rd ON rd.device_sn = d.sn LEFT JOIN stations s ON s.id = d.station_id LEFT JOIN users owner ON owner.id = d.user_id AND owner.deleted_at IS NULL WHERE d.deleted_at IS NULL`
	countFrom = ` FROM devices d LEFT JOIN device_models dm ON d.model_id = dm.id LEFT JOIN stations s ON s.id = d.station_id WHERE d.deleted_at IS NULL`
	return
}

// deviceListScopeClause 返回数据范围条件：系统管理员可见全部设备，
// 普通用户仅可见自有及共享设备（返回子查询片段；子查询使用 $1 绑定 userID）。
func deviceListScopeClause(isSystemAdmin bool) string {
	if isSystemAdmin {
		return ""
	}
	return ` AND d.sn IN (SELECT sn FROM devices WHERE user_id = $1 AND deleted_at IS NULL UNION SELECT device_sn FROM user_device_rel WHERE user_id = $1)`
}

func (r *DeviceRepository) List(ctx context.Context, params DeviceListParams) ([]*model.Device, int64, error) {
	offset := (params.Page - 1) * params.PageSize

	listFrom, countFrom := deviceListFromClauses()
	scope := deviceListScopeClause(params.IsSystemAdmin)
	scopeArgs := []interface{}{}
	if params.ScopePlan != nil {
		filter, args := OverviewScopeFilter(*params.ScopePlan, params.IsSystemAdmin, "d", 1)
		scope, scopeArgs = " AND "+filter, args
	} else if !params.IsSystemAdmin {
		scopeArgs = append(scopeArgs, params.UserID)
	}
	listFrom += scope + DeviceIssueClause(params.Issue)
	countFrom += scope + DeviceIssueClause(params.Issue)

	// Filters start after the selected authorization scope's parameters.
	argStart := len(scopeArgs) + 1

	baseQuery, args, argIdx := appendDeviceListFilters(listFrom, append([]interface{}{}, scopeArgs...), argStart,
		params.StationID, params.Status, params.Keyword, params.Model, params.LastOnlineStart, params.LastOnlineEnd)

	countQuery, countArgs, _ := appendDeviceListFilters(countFrom, append([]interface{}{}, scopeArgs...), argStart,
		params.StationID, params.Status, params.Keyword, params.Model, params.LastOnlineStart, params.LastOnlineEnd)

	var total int64
	if err := r.db.QueryRow(ctx, "SELECT COUNT(*)"+countQuery, countArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}

	orderClause := ` ORDER BY d.created_at DESC`
	if !params.IsSystemAdmin {
		orderClause = ` ORDER BY d.global_sort_order, d.created_at DESC, d.id`
	}
	query := `SELECT ` + deviceListSelectColumns + `, COALESCE(owner.nickname, ''), COALESCE(owner.phone, ''), COALESCE(d.reported_model,''), COALESCE(dm.model_code,'')` + baseQuery + orderClause + ` LIMIT $` + fmt.Sprintf("%d", argIdx) + ` OFFSET $` + fmt.Sprintf("%d", argIdx+1)

	args = append(args, params.PageSize, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	devices := make([]*model.Device, 0)
	for rows.Next() {
		var device model.Device
		var owner model.DeviceOwner
		var stationID sql.NullInt64
		var lastOnlineAt sql.NullTime
		if err := rows.Scan(
			&device.ID, &device.SN, &device.Model, &device.ModelID, &device.ModelCategory, &device.Manufacturer,
			&device.FirmwareArm, &device.FirmwareEsp,
			&device.FirmwareDSP, &device.FirmwareBMS, &device.MainVersion,
			&device.DeviceType,
			&device.RatedPower, &device.RatedVoltage, &device.RatedFreq,
			&device.BatteryVoltage, &device.BatteryType, &device.CellCount,
			&stationID, &device.UserID, &device.Status, &device.Timezone,
			&device.CurrentPower, &device.DailyEnergy,
			&lastOnlineAt,
			&device.CreatedAt, &device.UpdatedAt,
			&device.StationName,
			&device.Alias, &device.Remark,
			&device.RatedPowerW, &device.TelemetryUpdatedAt,
			&owner.Nickname, &owner.Phone, &device.ReportedModel, &device.BoundModel,
		); err != nil {
			return nil, 0, err
		}
		if stationID.Valid {
			device.StationID = &stationID.Int64
		}
		if device.UserID > 0 {
			device.Owner = &owner
		}
		if lastOnlineAt.Valid {
			device.LastOnlineAt = &lastOnlineAt.Time
		}
		devices = append(devices, &device)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	r.attachDeviceListBMS(ctx, devices)
	return devices, total, nil
}

func (r *DeviceRepository) GetByUserID(ctx context.Context, userID int64, stationID int64, status int, keyword string, page, pageSize int) ([]*model.Device, int64, error) {
	return r.List(ctx, DeviceListParams{
		UserID:    userID,
		StationID: stationID,
		Status:    status,
		Keyword:   keyword,
		Page:      page,
		PageSize:  pageSize,
	})
}

func (r *DeviceRepository) GetAll(ctx context.Context, stationID int64, status int, keyword string, page, pageSize int) ([]*model.Device, int64, error) {
	return r.List(ctx, DeviceListParams{
		StationID:     stationID,
		Status:        status,
		Keyword:       keyword,
		Page:          page,
		PageSize:      pageSize,
		IsSystemAdmin: true,
	})
}

func (r *DeviceRepository) GetByStationID(ctx context.Context, stationID int64) ([]*model.Device, error) {
	query := `SELECT ` + deviceListSelectColumns + `
		FROM devices d
		LEFT JOIN device_models dm ON d.model_id = dm.id
		LEFT JOIN v_device_latest rd ON rd.device_sn = d.sn
		LEFT JOIN stations s ON s.id = d.station_id
		WHERE d.station_id = $1 AND d.deleted_at IS NULL
		ORDER BY d.sort_order, d.id
	`

	rows, err := r.db.Query(ctx, query, stationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	devices := make([]*model.Device, 0)
	for rows.Next() {
		var device model.Device
		var stationID sql.NullInt64
		var lastOnlineAt sql.NullTime
		if err := rows.Scan(
			&device.ID, &device.SN, &device.Model, &device.ModelID, &device.ModelCategory, &device.Manufacturer,
			&device.FirmwareArm, &device.FirmwareEsp,
			&device.FirmwareDSP, &device.FirmwareBMS, &device.MainVersion,
			&device.DeviceType,
			&device.RatedPower, &device.RatedVoltage, &device.RatedFreq,
			&device.BatteryVoltage, &device.BatteryType, &device.CellCount,
			&stationID, &device.UserID, &device.Status, &device.Timezone,
			&device.CurrentPower, &device.DailyEnergy,
			&lastOnlineAt,
			&device.CreatedAt, &device.UpdatedAt,
			&device.StationName,
			&device.Alias, &device.Remark,
			&device.RatedPowerW, &device.TelemetryUpdatedAt,
		); err != nil {
			return nil, err
		}
		if stationID.Valid {
			device.StationID = &stationID.Int64
		}
		if lastOnlineAt.Valid {
			device.LastOnlineAt = &lastOnlineAt.Time
		}
		devices = append(devices, &device)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	r.attachDeviceListBMS(ctx, devices)
	return devices, nil
}

// ReorderDevices persists the display order of devices within a station.
// Devices outside the provided order are reset to sort_order 0, and the
// provided SNs are assigned sequential sort_order values (1..N) in a single
// transaction, so a partial client payload cannot corrupt the ordering.
func (r *DeviceRepository) ReorderDevices(ctx context.Context, stationID int64, order []string) error {
	if len(order) == 0 {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `UPDATE devices SET sort_order = 0, updated_at = NOW()
		WHERE station_id = $1 AND deleted_at IS NULL AND NOT (sn = ANY($2))`, stationID, order); err != nil {
		return err
	}
	for i, sn := range order {
		if _, err := tx.Exec(ctx, `UPDATE devices SET sort_order = $1, updated_at = NOW()
			WHERE station_id = $2 AND sn = $3 AND deleted_at IS NULL`, i+1, stationID, sn); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ReorderDevicesGlobal persists the display order of a user's devices in the
// global /devices list. Semantics mirror ReorderDevices but write
// global_sort_order so the per-station order is left untouched.
func (r *DeviceRepository) ReorderDevicesGlobal(ctx context.Context, userID int64, order []string) error {
	if len(order) == 0 {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `UPDATE devices SET global_sort_order = 0, updated_at = NOW()
		WHERE user_id = $1 AND deleted_at IS NULL AND NOT (sn = ANY($2))`, userID, order); err != nil {
		return err
	}
	for i, sn := range order {
		if _, err := tx.Exec(ctx, `UPDATE devices SET global_sort_order = $1, updated_at = NOW()
			WHERE user_id = $2 AND sn = $3 AND deleted_at IS NULL`, i+1, userID, sn); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// UpdateAliasRemark 更新设备别名与备注；nil 表示保持原值（App 设备编辑页可修改字段）。
func (r *DeviceRepository) UpdateAliasRemark(ctx context.Context, sn string, alias, remark *string) error {
	result, err := r.db.Exec(ctx, `
		UPDATE devices SET
			alias = COALESCE($2, alias),
			remark = COALESCE($3, remark),
			updated_at = NOW()
		WHERE sn = $1 AND deleted_at IS NULL`,
		sn, alias, remark)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("device not found: %s", sn)
	}
	r.invalidateDeviceCache(ctx, sn)
	return nil
}

// ReorderStations persists the display order of a user's stations.
// Stations outside the provided order are reset to sort_order 0, and the
// provided IDs are assigned sequential sort_order values (1..N) in a single
// transaction. Non-admin users can only reorder their own stations.
func (r *StationRepository) ReorderStations(ctx context.Context, userID int64, ids []int64, isAdmin bool) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if isAdmin {
		if _, err := tx.Exec(ctx, `UPDATE stations SET sort_order = 0, updated_at = NOW()
			WHERE deleted_at IS NULL AND NOT (id = ANY($1))`, ids); err != nil {
			return err
		}
		for i, id := range ids {
			if _, err := tx.Exec(ctx, `UPDATE stations SET sort_order = $1, updated_at = NOW()
				WHERE id = $2 AND deleted_at IS NULL`, i+1, id); err != nil {
				return err
			}
		}
	} else {
		if _, err := tx.Exec(ctx, `UPDATE stations SET sort_order = 0, updated_at = NOW()
			WHERE user_id = $1 AND deleted_at IS NULL AND NOT (id = ANY($2))`, userID, ids); err != nil {
			return err
		}
		for i, id := range ids {
			if _, err := tx.Exec(ctx, `UPDATE stations SET sort_order = $1, updated_at = NOW()
				WHERE id = $2 AND user_id = $3 AND deleted_at IS NULL`, i+1, id, userID); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func normalizeRealtimeData(data map[string]interface{}) map[string]interface{} {
	if data["updated_at"] == nil {
		if timestamp, ok := data["_timestamp"].(float64); data["_msg_type"] == "heartbeat" && ok && timestamp > 0 && timestamp < 253402300800 {
			data["updated_at"] = time.Unix(int64(timestamp), 0).UTC().Format(time.RFC3339)
		} else if receivedAt, ok := data["_updated_at"].(string); ok && receivedAt != "" {
			data["updated_at"] = receivedAt
		}
	}
	// bat (V2) → 也展平到顶层（与 batt 同逻辑）
	if bat, ok := data["bat"]; ok {
		if batMap, ok := bat.(map[string]interface{}); ok {
			for k, v := range batMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
			}
		}
	}

	// chr (V2 AC charge): 展平到顶层
	if chr, ok := data["chr"]; ok {
		if chrMap, ok := chr.(map[string]interface{}); ok {
			for k, v := range chrMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
			}
		}
	}

	// batt → battery (前端期望 battery)，并展平到顶层
	if batt, ok := data["batt"]; ok {
		if battMap, ok := batt.(map[string]interface{}); ok {
			data["battery"] = battMap
			if tempBat, exists := battMap["temp_battery"]; exists {
				battMap["temp"] = tempBat
			}
			// 展平电池字段 (监控页面期望 rt.battery_soc, rt.battery_voltage 等)
			if v, exists := battMap["soc"]; exists {
				data["battery_soc"] = v
			}
			if v, exists := battMap["voltage"]; exists {
				data["battery_voltage"] = v
			}
			// 充放电功率：power 充电为正、放电为负（与 battery_current / 协议一致）
			if v, exists := battMap["power"]; exists {
				if power, ok := v.(float64); ok {
					if power >= 0 {
						data["charge_power"] = v
						data["discharge_power"] = float64(0)
					} else {
						data["charge_power"] = float64(0)
						data["discharge_power"] = -power
					}
				}
			}
			if v, exists := battMap["charge_state"]; exists {
				data["charge_state"] = v
			}
			// 全量展平：将 batt 中所有字段提升到顶层（避免遗漏非预定义字段）
			// 如果字段名带 batt_ 前缀，同时写入去前缀后的 key（如 batt_soc → soc）
			for k, v := range battMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
				if strings.HasPrefix(k, "batt_") {
					stripped := k[5:] // len("batt_") = 5
					if _, exists := data[stripped]; !exists {
						data[stripped] = v
					}
				}
			}
		}
	}

	// sys → system (前端期望 system)，并展平到顶层
	if sys, ok := data["sys"]; ok {
		if sysMap, ok := sys.(map[string]interface{}); ok {
			data["system"] = sysMap
			if v, exists := sysMap["temp_inv"]; exists {
				data["inverter_temp"] = v
			}
			if v, exists := sysMap["dc_bus_voltage"]; exists {
				data["vbus1"] = v
			}
			if v, exists := sysMap["state"]; exists {
				data["work_state"] = v
			}
			// 全量展平：将 sys 中所有字段提升到顶层（避免遗漏非预定义字段）
			// 如果字段名带 sys_ 前缀，同时写入去前缀后的 key（如 sys_temp_inv → temp_inv）
			for k, v := range sysMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
				if strings.HasPrefix(k, "sys_") {
					stripped := k[4:] // len("sys_") = 4
					if _, exists := data[stripped]; !exists {
						data[stripped] = v
					}
				}
			}
		}
	}

	// pv: 展平所有 PV 字段到顶层 (rt.pv1_voltage, rt.pv2_voltage 等)
	if pv, ok := data["pv"]; ok {
		if pvMap, ok := pv.(map[string]interface{}); ok {
			for k, v := range pvMap {
				data[k] = v
			}
			if v, exists := pvMap["pv_power_total"]; exists {
				data["pv_total_power"] = v
			}
		}
	}

	// ac: 展平到顶层 (rt.ac_voltage, rt.ac_power 等)
	if ac, ok := data["ac"]; ok {
		if acMap, ok := ac.(map[string]interface{}); ok {
			if v, exists := acMap["voltage"]; exists {
				data["ac_voltage"] = v
			}
			if v, exists := acMap["current"]; exists {
				data["ac_current"] = v
			}
			if v, exists := acMap["power"]; exists {
				data["ac_power"] = v
			}
			if v, exists := acMap["frequency"]; exists {
				data["ac_frequency"] = v
			}
			if v, exists := acMap["pf"]; exists {
				data["power_factor"] = v
			}
			// 全量展平：将 ac 中所有字段提升到顶层（避免遗漏非预定义字段）
			// 如果字段名带 ac_ 前缀，同时写入去前缀后的 key（如 ac_thd_v → thd_v）
			for k, v := range acMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
				if strings.HasPrefix(k, "ac_") {
					stripped := k[3:] // len("ac_") = 3
					if _, exists := data[stripped]; !exists {
						data[stripped] = v
					}
				}
			}
		}
	}

	// energy: 展平到顶层，同时提取 runtime_hours、efficiency 等关键累计字段
	if energy, ok := data["energy"]; ok {
		if energyMap, ok := energy.(map[string]interface{}); ok {
			for k, v := range energyMap {
				data[k] = v
			}
			// 提升运行时长到顶层
			if v, exists := energyMap["runtime_hours"]; exists {
				data["runtime_hours"] = v
			}
		}
	}

	// chr (V2 AC charge): 展平到顶层并提取关键字段
	if chr, ok := data["chr"]; ok {
		if chrMap, ok := chr.(map[string]interface{}); ok {
			// 展平所有字段到顶层
			for k, v := range chrMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
			}
			// 提取关键字段：power, current, voltage
			if v, exists := chrMap["power"]; exists {
				data["ac_charge_power"] = v // AC 充电功率
			}
			if v, exists := chrMap["charging_current"]; exists {
				data["ac_charge_current"] = v
			}
			if v, exists := chrMap["input_voltage"]; exists {
				data["ac_charge_voltage"] = v
			}
		}
	}

	// eng (V2 generator): 同 energy，展平到顶层并提取关键字段
	if eng, ok := data["eng"]; ok {
		if engMap, ok := eng.(map[string]interface{}); ok {
			// 展平所有字段到顶层
			for k, v := range engMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
			}
			// 提取发电机相关字段
			if v, exists := engMap["power"]; exists {
				data["gen_power"] = v // 发电机功率
			}
			if v, exists := engMap["rpu"]; exists { // RPM 可能被压缩为 rpu
				data["gen_rpm"] = v
			}
			if v, exists := engMap["voltage"]; exists {
				data["gen_voltage"] = v
			}
			if v, exists := engMap["current"]; exists {
				data["gen_current"] = v
			}
		}
	}

	// fan: 展平到顶层
	if fan, ok := data["fan"]; ok {
		if fanMap, ok := fan.(map[string]interface{}); ok {
			for k, v := range fanMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
			}
		}
	}

	// diag: 展平到顶层
	if diag, ok := data["diag"]; ok {
		if diagMap, ok := diag.(map[string]interface{}); ok {
			for k, v := range diagMap {
				if _, exists := data[k]; !exists {
					data[k] = v
				}
			}
		}
	}

	for target, source := range map[string]string{"daily_load_energy": "output_energy_daily", "total_load_energy": "output_energy_total", "alarm_code": "warning"} {
		if data[target] == nil && data[source] != nil {
			data[target] = data[source]
		}
	}
	if data["runtime_hours"] == nil {
		if seconds, ok := data["work_time_total"].(float64); ok {
			data["runtime_hours"] = seconds / 3600
		}
	}
	return data
}

func (r *DeviceRepository) getRealtimeData(ctx context.Context, sn string) (map[string]interface{}, error) {
	online := false
	var deviceStatus int
	err := r.db.QueryRow(ctx, `SELECT status FROM devices WHERE sn=$1 AND deleted_at IS NULL`, sn).Scan(&deviceStatus)
	if err == nil && (deviceStatus == 1 || deviceStatus == 2) {
		online = true
	}

	// 优先使用 Redis 中的实时在线标记（Device Server 通过 MarkDeviceOnline 写入）
	// 使用独立 Key device:heartbeat:{sn} + TTL，key 存在即在线
	if r.cache != nil {
		if r.cache.Exists(ctx, "device:heartbeat:"+sn).Val() > 0 {
			online = true
		}
	}

	if r.cache != nil {
		result := make(map[string]interface{})
		result["online"] = online

		// 优先获取有效数据缓存（设备上报的有效数据，非全0）
		validKey := "realtime:last_valid:" + sn
		validCached, validErr := r.cache.Get(ctx, validKey).Result()
		if validErr == nil && validCached != "" {
			var validM map[string]interface{}
			if json.Unmarshal([]byte(validCached), &validM) == nil {
				for k, v := range validM {
					// 处理嵌套格式
					if nested, ok := v.(map[string]interface{}); ok {
						if innerData, exists := nested["data"].(map[string]interface{}); exists {
							result[k] = innerData
						} else {
							result[k] = v
						}
					} else {
						result[k] = v
					}
				}
				// 标记数据来源为有效数据缓存
				result["_data_source"] = "last_valid"
			}
		}

		// 如果有效数据缓存不存在或数据不完整，回退到实时数据
		if len(result) <= 3 {
			mainKey := "realtime:latest:" + sn
			cached, err := r.cache.Get(ctx, mainKey).Result()
			if err == nil && cached != "" {
				var m map[string]interface{}
				if json.Unmarshal([]byte(cached), &m) == nil {
					for k, v := range m {
						// 处理嵌套格式 {"data": {...}, "timestamp": ...}
						if nested, ok := v.(map[string]interface{}); ok {
							if innerData, exists := nested["data"].(map[string]interface{}); exists {
								result[k] = innerData
							} else {
								result[k] = v
							}
						} else {
							result[k] = v
						}
					}
				}
			}
		}

		// Field-level cache: HGETALL realtime:fields:{sn} (O(1), replaces SCAN of per-field keys)
		hashKey := "realtime:fields:" + sn
		fields, err := r.cache.HGetAll(ctx, hashKey).Result()
		if err == nil {
			for fieldName, valStr := range fields {
				var fieldData map[string]interface{}
				if json.Unmarshal([]byte(valStr), &fieldData) == nil {
					if v, exists := fieldData["v"]; exists {
						result[fieldName] = v
					}
				}
			}
		}

		result["online"] = online // cached telemetry must not replace current link state
		if len(result) > 3 {
			return normalizeRealtimeData(result), nil
		}

		for _, cacheKey := range []string{"device:latest:" + sn, "telemetry:latest:" + sn} {
			cached, err := r.cache.Get(ctx, cacheKey).Result()
			if err != nil || cached == "" {
				continue
			}
			var m map[string]interface{}
			if json.Unmarshal([]byte(cached), &m) == nil {
				m["online"] = online
				return normalizeRealtimeData(m), nil
			}
		}
	}

	var rawJSON []byte
	err = r.db.QueryRow(ctx, `SELECT to_jsonb(s) FROM device_latest_state s WHERE device_sn=$1`, sn).Scan(&rawJSON)
	if err == nil {
		var m map[string]interface{}
		if json.Unmarshal(rawJSON, &m) == nil {
			m["online"] = online
			return normalizeRealtimeData(m), nil
		}
	}
	if err == pgx.ErrNoRows {
		return map[string]interface{}{"device_sn": sn, "online": online}, nil
	}
	return nil, err
}

// BatchGetRealtimeData fetches realtime data for multiple devices in a single round-trip
// using Redis Pipeline, eliminating the N+1 query pattern where each device triggers
// individual EXISTS/GET/HGETALL calls.
//
// For a list of N devices this performs:
//   - 1 DB query to fetch all device statuses
//   - 1 Redis Pipeline with EXISTS + GET + HGETALL for all devices
//
// instead of N × (1 DB query + 4 Redis calls).
func (r *DeviceRepository) BatchGetRealtimeData(ctx context.Context, sns []string) (map[string]map[string]interface{}, error) {
	if len(sns) == 0 {
		return make(map[string]map[string]interface{}), nil
	}

	result := make(map[string]map[string]interface{}, len(sns))

	// Step 1: Batch-fetch device statuses from DB (single query instead of N)
	statusMap := make(map[string]int, len(sns))
	rows, err := r.db.Query(ctx,
		`SELECT sn, status FROM devices WHERE sn = ANY($1) AND deleted_at IS NULL`, sns)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var sn string
			var status int
			if err := rows.Scan(&sn, &status); err == nil {
				statusMap[sn] = status
			}
		}
	}

	if r.cache == nil {
		// No Redis: return minimal data from DB
		for _, sn := range sns {
			online := false
			if status, ok := statusMap[sn]; ok && (status == 1 || status == 2) {
				online = true
			}
			result[sn] = map[string]interface{}{"device_sn": sn, "online": online}
		}
		return result, nil
	}

	// Step 2: Use Redis Pipeline to batch all per-device lookups
	pipe := r.cache.Pipeline()

	// Prepare pipeline commands for each device
	type pipeCmds struct {
		exists    *redis.IntCmd
		validGet  *redis.StringCmd
		latestGet *redis.StringCmd
		fieldsHGA *redis.MapStringStringCmd
	}
	cmds := make(map[string]*pipeCmds, len(sns))

	for _, sn := range sns {
		c := &pipeCmds{}
		c.exists = pipe.Exists(ctx, "device:heartbeat:"+sn)
		c.validGet = pipe.Get(ctx, "realtime:last_valid:"+sn)
		c.latestGet = pipe.Get(ctx, "realtime:latest:"+sn)
		c.fieldsHGA = pipe.HGetAll(ctx, "realtime:fields:"+sn)
		cmds[sn] = c
	}

	// Execute pipeline (single round-trip)
	_, _ = pipe.Exec(ctx)

	// Step 3: Assemble results from pipeline responses
	for _, sn := range sns {
		c := cmds[sn]
		online := false
		if status, ok := statusMap[sn]; ok && (status == 1 || status == 2) {
			online = true
		}
		if c.exists.Val() > 0 {
			online = true
		}

		data := make(map[string]interface{})
		data["online"] = online
		data["device_sn"] = sn

		// Priority 1: realtime:last_valid (valid data cache)
		if validCached := c.validGet.Val(); validCached != "" {
			var m map[string]interface{}
			if json.Unmarshal([]byte(validCached), &m) == nil {
				for k, v := range m {
					if nested, ok := v.(map[string]interface{}); ok {
						if innerData, exists := nested["data"].(map[string]interface{}); exists {
							data[k] = innerData
						} else {
							data[k] = v
						}
					} else {
						data[k] = v
					}
				}
				data["_data_source"] = "last_valid"
			}
		}

		// Priority 2: realtime:latest (if valid cache was empty)
		if len(data) <= 3 {
			if cached := c.latestGet.Val(); cached != "" {
				var m map[string]interface{}
				if json.Unmarshal([]byte(cached), &m) == nil {
					for k, v := range m {
						if nested, ok := v.(map[string]interface{}); ok {
							if innerData, exists := nested["data"].(map[string]interface{}); exists {
								data[k] = innerData
							} else {
								data[k] = v
							}
						} else {
							data[k] = v
						}
					}
				}
			}
		}

		// Priority 3: field-level hash cache (HGETALL)
		fields := c.fieldsHGA.Val()
		for fieldName, valStr := range fields {
			var fieldData map[string]interface{}
			if json.Unmarshal([]byte(valStr), &fieldData) == nil {
				if v, exists := fieldData["v"]; exists {
					data[fieldName] = v
				}
			}
		}

		data["online"] = online
		if len(data) > 3 {
			result[sn] = normalizeRealtimeData(data)
		} else {
			result[sn] = data
		}
	}

	return result, nil
}

func (r *DeviceRepository) EnsureDevice(ctx context.Context, sn string) error {
	// 软删行是"已移除但仍占用唯一 sn"的记录：重新录入时将其复活，避免
	// 列表不可见却报 device already exists。仍在用（未软删）的设备不动。
	query := `INSERT INTO devices (sn, model, rated_power, user_id, status, created_at, updated_at)
		VALUES ($1, '', 0, 0, 0, NOW(), NOW())
		ON CONFLICT (sn) DO UPDATE SET deleted_at = NULL, updated_at = NOW()
		WHERE devices.deleted_at IS NOT NULL`
	_, err := r.db.Exec(ctx, query, sn)
	return err
}

// Create inserts a new device with the specified fields. The device is created
// as unbound (user_id = 0, status = 0). Returns an error if the SN already exists
// and is still in use (not soft-deleted). 若存在的是软删残留行（列表不可见却占用
// 唯一 sn），会将其复活重置为未绑定新设备，而非报 already exists。
func (r *DeviceRepository) Create(ctx context.Context, sn, model string, ratedPower *float64, firmwareArm, firmwareEsp string) error {
	query := `INSERT INTO devices (sn, model, rated_power, firmware_arm, firmware_esp, user_id, status, created_at, updated_at)
		VALUES ($1, $2, COALESCE($3, 0), $4, $5, 0, 0, NOW(), NOW())
		ON CONFLICT (sn) DO UPDATE SET
			deleted_at = NULL,
			user_id = 0,
			station_id = NULL,
			device_key_hash = NULL,
			timezone = 'Asia/Shanghai',
			model = EXCLUDED.model,
			rated_power = EXCLUDED.rated_power,
			firmware_arm = EXCLUDED.firmware_arm,
			firmware_esp = EXCLUDED.firmware_esp,
			status = 0,
			updated_at = NOW()
		WHERE devices.deleted_at IS NOT NULL`
	tag, err := r.db.Exec(ctx, query, sn, model, ratedPower, firmwareArm, firmwareEsp)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("device already exists: %s", sn)
	}
	r.invalidateDeviceCache(ctx, sn)
	return nil
}

// Bind binds a device to the current user, storing the SHA-256 hash of its
// device_key (the raw key is returned to the client only once).
func (r *DeviceRepository) Bind(ctx context.Context, sn string, userID, stationID int64, deviceKeyHash string) error {
	query := `UPDATE devices
		SET user_id = $1,
			station_id = NULLIF($2::bigint, 0),
			timezone = COALESCE((SELECT timezone FROM stations WHERE id = NULLIF($2::bigint, 0)), 'Asia/Shanghai'),
			device_key_hash = $3,
			updated_at = NOW()
		WHERE sn = $4 AND user_id = 0`
	tag, err := r.db.Exec(ctx, query, userID, stationID, deviceKeyHash, sn)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("device already bound")
	}
	r.invalidateDeviceCache(ctx, sn)
	return nil
}

func (r *DeviceRepository) Unbind(ctx context.Context, sn string) error {
	// 先获取设备原来的 station_id
	var stationID int64
	_ = r.db.QueryRow(ctx, `SELECT COALESCE(station_id, 0) FROM devices WHERE sn = $1`, sn).Scan(&stationID)

	query := `UPDATE devices SET user_id = 0, station_id = NULL, timezone = 'Asia/Shanghai', device_key_hash = NULL, updated_at = NOW() WHERE sn = $1`
	_, err := r.db.Exec(ctx, query, sn)
	if err == nil {
		r.invalidateDeviceCache(ctx, sn)
		// 更新原电站的容量
		if stationID > 0 {
			r.updateStationCapacity(ctx, stationID)
		}
	}
	return err
}

// SaveOfflineLogsDetailed batch-inserts already-authorized offline logs.
// Idempotency is the existing (user_id, log_id) constraint. Every input log
// receives exactly one accepted or duplicate outcome in input order.
func (r *DeviceRepository) SaveOfflineLogsDetailed(ctx context.Context, userID int64, logs []model.OfflineOpLog) (model.OfflineLogBatchResult, error) {
	result := model.OfflineLogBatchResult{Results: make([]model.OfflineLogResult, 0, len(logs))}
	for _, log := range logs {
		params, err := json.Marshal(log.Params)
		if err != nil {
			return result, fmt.Errorf("marshal params: %w", err)
		}
		tag, err := r.db.Exec(ctx, `
			INSERT INTO device_offline_op_logs (log_id, user_id, device_sn, action, params, result, channel, op_time)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (user_id, log_id) DO NOTHING`,
			log.LogID, userID, log.DeviceSN, log.Action, params, log.Result, log.Channel, log.OpTime)
		if err != nil {
			return result, err
		}
		if tag.RowsAffected() == 1 {
			result.Accepted++
			result.Results = append(result.Results, model.OfflineLogResult{LogID: log.LogID, Status: model.OfflineLogAccepted})
			continue
		}
		result.Duplicates++
		result.Results = append(result.Results, model.OfflineLogResult{LogID: log.LogID, Status: model.OfflineLogDuplicate})
	}
	return result, nil
}

// SaveOfflineLogs is retained for existing callers that only understand the
// legacy count response. New request paths use SaveOfflineLogsDetailed.
func (r *DeviceRepository) SaveOfflineLogs(ctx context.Context, userID int64, logs []model.OfflineOpLog) (int, int, error) {
	result, err := r.SaveOfflineLogsDetailed(ctx, userID, logs)
	return result.Accepted, result.Duplicates, err
}

func (r *DeviceRepository) AddToStation(ctx context.Context, sn string, stationID int64) error {
	query := `UPDATE devices SET station_id = $1, timezone = COALESCE((SELECT timezone FROM stations WHERE id = $1), 'Asia/Shanghai'), updated_at = NOW() WHERE sn = $2`
	_, err := r.db.Exec(ctx, query, stationID, sn)
	if err == nil {
		r.invalidateDeviceCache(ctx, sn)
		r.updateStationCapacity(ctx, stationID)
		// 绑定在线设备时电站应立即联动为正常，而非等待下一次设备状态事件
		r.SyncStationStatus(ctx)
	}
	return err
}

func (r *DeviceRepository) RemoveFromStation(ctx context.Context, sn string) error {
	// 先获取原来的 station_id
	var oldStationID int64
	_ = r.db.QueryRow(ctx, `SELECT COALESCE(station_id, 0) FROM devices WHERE sn = $1`, sn).Scan(&oldStationID)

	query := `UPDATE devices SET station_id = NULL, timezone = 'Asia/Shanghai', updated_at = NOW() WHERE sn = $1`
	_, err := r.db.Exec(ctx, query, sn)
	if err == nil {
		r.invalidateDeviceCache(ctx, sn)
		if oldStationID > 0 {
			r.updateStationCapacity(ctx, oldStationID)
			// 移走的可能是站内最后一台在线设备，电站应联动为离线
			r.SyncStationStatus(ctx)
		}
	}
	return err
}

// updateStationCapacity 根据关联设备的逆变器额定功率自动更新电站容量
func (r *DeviceRepository) updateStationCapacity(ctx context.Context, stationID int64) {
	// 计算该电站下所有设备的额定功率之和（结果单位：kW）
	// 优先使用 device_models.rated_power_kw(kW)，回退到设备自身的 rated_power(W) 并转换为 kW
	var totalCapacity float64
	err := r.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(COALESCE(dm.rated_power_kw, d.rated_power / 1000.0)), 0)
		FROM devices d
		LEFT JOIN device_models dm ON d.model_id = dm.id
		WHERE d.station_id = $1 AND d.deleted_at IS NULL
	`, stationID).Scan(&totalCapacity)
	if err != nil {
		return
	}

	// 更新电站容量
	_, _ = r.db.Exec(ctx, `
		UPDATE stations SET capacity = $1, updated_at = NOW() WHERE id = $2
	`, totalCapacity, stationID)
}

func (r *DeviceRepository) invalidateDeviceCache(ctx context.Context, sn string) {
	if r.cache == nil {
		return
	}
	keys := []string{
		"realtime:latest:" + sn,
		"realtime:fields:" + sn,
		"telemetry:latest:" + sn,
	}
	r.cache.Del(ctx, keys...)
}

func (r *DeviceRepository) MarkStaleDevicesOffline(ctx context.Context, timeoutSeconds int) ([]string, error) {
	rows, err := r.db.Query(ctx, `SELECT sn FROM devices WHERE status IN (1, 2) AND last_online_at < NOW() - MAKE_INTERVAL(secs => $1)`, timeoutSeconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sns []string
	for rows.Next() {
		var sn string
		if err := rows.Scan(&sn); err != nil {
			continue
		}
		sns = append(sns, sn)
	}

	// 双重校验：检查 Redis device:heartbeat:{sn} key 是否存在，如果存在则不标记离线
	if len(sns) > 0 && r.cache != nil {
		var stale []string
		for _, sn := range sns {
			if r.cache.Exists(ctx, "device:heartbeat:"+sn).Val() > 0 {
				continue // Redis 心跳 key 仍存在，跳过
			}
			stale = append(stale, sn)
		}
		sns = stale
	}

	if len(sns) > 0 {
		r.db.Exec(ctx, `UPDATE devices SET status=0, updated_at=NOW() WHERE sn = ANY($1)`, sns)
	}

	return sns, nil
}

func (r *DeviceRepository) SyncStationStatus(ctx context.Context) error {
	// 电站 status 与站内设备在线状态联动：有在线/故障设备则置 1，全部离线则置 0。
	// 原实现无条件置 1，导致电站卡片离线但详情页恒显示“在线正常”的状态不一致。
	// 若未来需要“人工启停”语义（管理员停用不随设备状态改写），应另设字段区分。
	_, err := r.db.Exec(ctx, `
		UPDATE stations SET status = CASE
			WHEN EXISTS (
				SELECT 1 FROM devices d
				WHERE d.station_id = stations.id AND d.deleted_at IS NULL AND d.status IN (1, 2)
			) THEN 1 ELSE 0 END,
			updated_at = NOW()
		WHERE deleted_at IS NULL
		  AND status <> CASE
			WHEN EXISTS (
				SELECT 1 FROM devices d
				WHERE d.station_id = stations.id AND d.deleted_at IS NULL AND d.status IN (1, 2)
			) THEN 1 ELSE 0 END
	`)
	return err
}

// MarkDeviceOfflineBySN 将指定设备标记为离线（事件驱动离线检测调用）
// 返回 true 表示设备状态确实发生了变化（从在线/故障变为离线）
func (r *DeviceRepository) MarkDeviceOfflineBySN(ctx context.Context, sn string) (bool, error) {
	// 先检查设备当前状态，只处理在线(1)或故障(2)的设备
	var currentStatus int
	err := r.db.QueryRow(ctx, `SELECT status FROM devices WHERE sn = $1 AND deleted_at IS NULL`, sn).Scan(&currentStatus)
	if err != nil {
		return false, err
	}
	if currentStatus == 0 {
		return false, nil // 已经是离线状态，无需更新
	}

	// 再次确认 Redis 心跳 key 确实不存在（防止竞态：设备刚好上线）
	if r.cache != nil {
		if r.cache.Exists(ctx, "device:heartbeat:"+sn).Val() > 0 {
			return false, nil // key 又出现了，不标记离线
		}
	}

	result, err := r.db.Exec(ctx, `UPDATE devices SET status=0, updated_at=NOW() WHERE sn = $1 AND status IN (1, 2)`, sn)
	if err != nil {
		return false, err
	}
	return result.RowsAffected() > 0, nil
}

// OfflineResult 离线处理结果
// 包含状态是否变化、设备绑定的用户ID和电站ID（用于发送通知）
type OfflineResult struct {
	Changed   bool  // 状态是否发生了变化
	UserID    int64 // 设备绑定的用户ID
	StationID int64 // 设备所属电站ID
}

// MarkDeviceOffline 统一的设备离线处理函数
// 所有离线检测路径（Redis Keyspace Notification、定时扫描、设备服务调用）都应调用此函数
// 包含：状态检查、竞态防护、数据库更新、电站状态同步
func (r *DeviceRepository) MarkDeviceOffline(ctx context.Context, sn string) (*OfflineResult, error) {
	// 查询设备当前状态和关联信息
	var currentStatus int
	var userID int64
	var stationID *int64
	err := r.db.QueryRow(ctx, `
		SELECT status, COALESCE(user_id, 0), station_id 
		FROM devices WHERE sn = $1 AND deleted_at IS NULL
	`, sn).Scan(&currentStatus, &userID, &stationID)
	if err != nil {
		return &OfflineResult{}, err
	}

	// 已经是离线状态，无需更新
	if currentStatus == 0 {
		return &OfflineResult{Changed: false, UserID: userID, StationID: ptrToInt64(stationID)}, nil
	}

	// 竞态防护：检查 Redis 心跳 key 是否存在（设备可能刚好重连）
	if r.cache != nil {
		if r.cache.Exists(ctx, "device:heartbeat:"+sn).Val() > 0 {
			return &OfflineResult{Changed: false, UserID: userID, StationID: ptrToInt64(stationID)}, nil
		}
	}

	// 更新设备状态为离线
	result, err := r.db.Exec(ctx, `
		UPDATE devices SET status=0, updated_at=NOW() 
		WHERE sn = $1 AND status IN (1, 2)
	`, sn)
	if err != nil {
		return &OfflineResult{}, err
	}

	changed := result.RowsAffected() > 0
	// 无论 changed 与否都同步电站状态：60 秒兜底扫描（MarkStaleDevicesOffline）
	// 可能已先行把设备批量置 0，此时 changed=false，但电站状态仍需联动，
	// 否则全离线电站会永远卡在建站默认的"正常"
	r.SyncStationStatus(ctx)

	return &OfflineResult{
		Changed:   changed,
		UserID:    userID,
		StationID: ptrToInt64(stationID),
	}, nil
}

// ptrToInt64 辅助函数：*int64 转 int64
func ptrToInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// DEPRECATED: Device sharing feature removed.
// func (r *DeviceRepository) GetShare(ctx context.Context, sn string, userID int64) (*model.DeviceShare, error) {
// 	// Device sharing feature has been removed.
// 	return nil, nil
// }

// DEPRECATED: Device params table removed. Use MQTT direct configuration.
// func (r *DeviceRepository) GetParams(ctx context.Context, sn string) (map[string]interface{}, error) {
// 	// Device params table has been removed.
// 	return make(map[string]interface{}), nil
// }

// DEPRECATED: Device params table removed. Use MQTT direct configuration.
// func (r *DeviceRepository) UpdateParams(ctx context.Context, sn string, params map[string]interface{}) error {
// 	// Device params table has been removed.
// 	return nil
// }

func (r *DeviceRepository) Update(ctx context.Context, sn string, model string, ratedPower *float64, firmwareArm string, firmwareEsp string) error {
	result, err := r.db.Exec(ctx, `
		UPDATE devices SET
			model = COALESCE(NULLIF($2, ''), model),
			rated_power = COALESCE($3, rated_power),
			firmware_arm = COALESCE(NULLIF($4, ''), firmware_arm),
			firmware_esp = COALESCE(NULLIF($5, ''), firmware_esp),
			updated_at = NOW()
		WHERE sn = $1 AND deleted_at IS NULL`,
		sn, model, ratedPower, firmwareArm, firmwareEsp)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("device not found: %s", sn)
	}
	r.invalidateDeviceCache(ctx, sn)
	return nil
}

// UpdateWithModel 按型号同步更新设备的全部型号关联参数（model_id、额定参数、电池参数、制造商等）。
func (r *DeviceRepository) UpdateWithModel(ctx context.Context, sn string, m *model.DeviceModel) error {
	// rated_power 以 kW 存储：优先使用 rated_power_kw，其次由 rated_power_w 换算
	ratedPowerKW := m.RatedPowerKw
	if ratedPowerKW <= 0 && m.RatedPowerW > 0 {
		ratedPowerKW = float64(m.RatedPowerW) / 1000
	}
	result, err := r.db.Exec(ctx, `
		UPDATE devices SET
			model_id = $2,
			model = $3,
			manufacturer = $4,
			device_type = $5,
			rated_power = $6,
			rated_voltage = $7,
			rated_freq = $8,
			battery_voltage = $9,
			battery_type = $10,
			cell_count = $11,
			temp_sensor_count = $12,
			updated_at = NOW()
		WHERE sn = $1 AND deleted_at IS NULL`,
		sn, m.ID, m.ModelCode, m.Manufacturer, m.Category,
		ratedPowerKW, m.RatedVoltageV, m.RatedFrequencyHz,
		m.BatteryVoltageV, m.BatteryType, m.CellCount, m.TempSensorCount)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("device not found: %s", sn)
	}
	r.invalidateDeviceCache(ctx, sn)
	return nil
}

// Deprecated: SendCommand via Redis Pub/Sub is no longer used.
// DeviceService.SendCommand now calls Device Server via HTTP directly.
func (r *DeviceRepository) SendCommand(ctx context.Context, sn, cmdType string, params map[string]interface{}) error {
	cmdData, _ := json.Marshal(map[string]interface{}{
		"cmd_type": cmdType,
		"params":   params,
		"req_id":   fmt.Sprintf("%d", time.Now().UnixNano()),
	})

	return r.cache.Publish(ctx, "device:cmd:"+sn, cmdData).Err()
}

// InsertCommandLog 插入命令日志（发送时调用，status=pending）
func (r *DeviceRepository) InsertCommandLog(ctx context.Context, sn, taskID, cmdType, paramsJSON string) error {
	if r.db == nil {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `
		INSERT INTO device_cmd_logs (device_sn, task_id, cmd, params, status, sent_at)
		VALUES ($1, $2, $3, $4::jsonb, 'pending', NOW())
	`, sn, taskID, cmdType, paramsJSON); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO device_commands(task_id,device_sn,command_code,requested_args,status,timeout_at)
		VALUES($1::uuid,$2,$3,$4::jsonb,'pending',NOW()+INTERVAL '30 seconds')
		ON CONFLICT(task_id) DO NOTHING`, taskID, sn, cmdType, paramsJSON); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateCommandLogStatus 更新命令状态（failed/queued）
func (r *DeviceRepository) UpdateCommandLogStatus(ctx context.Context, taskID, status, message string) error {
	if r.db == nil {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `
		UPDATE device_cmd_logs SET status = $2, result = $3
		WHERE task_id = $1 AND status IN ('pending','queued','sent')
	`, taskID, status, message); err != nil {
		return err
	}
	// 注意：status 参数不可在 CASE WHEN 中复用（SET 列推断 varchar 与字面量比较推断
	// text 冲突，服务器报 SQLSTATE 42P08），时间戳列改用独立布尔参数控制。
	if _, err = tx.Exec(ctx, `UPDATE device_commands SET status=$2,result_message=$3,
		queued_at=CASE WHEN $4 THEN NOW() ELSE queued_at END,
		sent_at=CASE WHEN $5 THEN NOW() ELSE sent_at END,
		completed_at=CASE WHEN $6 THEN NOW() ELSE completed_at END
		WHERE task_id=$1::uuid AND status IN ('pending','queued','sent')`, taskID, status, message,
		status == "queued", status == "sent",
		status == "failed" || status == "timeout" || status == "cancelled"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateCommandLogResult 设备回复后更新命令结果
func (r *DeviceRepository) UpdateCommandLogResult(ctx context.Context, taskID, result, message string, data []byte) error {
	if r.db == nil {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `
		UPDATE device_cmd_logs
		SET status = $2, result = $3, message = $4, data = $5::jsonb
		WHERE task_id = $1
	`, taskID, result, result, message, data); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE device_commands SET status=$2,result_code=$3,result_message=$4,
		response_data=COALESCE($5::jsonb,'[]'::jsonb),completed_at=NOW() WHERE task_id=$1::uuid`, taskID, result, result, message, data); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// InsertNotification 插入通知记录
func (r *DeviceRepository) InsertNotification(ctx context.Context, sn string, stationID, userID int64, notifyType, title, content string) error {
	if r.db == nil {
		return nil
	}
	// 冷却期：60秒内同设备同类型通知不重复
	var exists bool
	_ = r.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM notifications WHERE device_sn=$1 AND notify_type=$2 AND created_at > NOW() - INTERVAL '60 seconds')`,
		sn, notifyType,
	).Scan(&exists)
	if exists {
		return nil
	}

	_, err := r.db.Exec(ctx, `
		INSERT INTO notifications (device_sn, station_id, user_id, notify_type, title, content, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
	`, sn, stationID, userID, notifyType, title, content)
	return err
}

func getJSONFloat(data map[string]interface{}, keys ...string) float64 {
	for _, key := range keys {
		if v, ok := data[key]; ok {
			switch val := v.(type) {
			case float64:
				return val
			case json.Number:
				f, _ := val.Float64()
				return f
			}
		}
	}
	return 0
}

func getJSONString(data map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if v, ok := data[key]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func getJSONInt(data map[string]interface{}, keys ...string) int64 {
	for _, key := range keys {
		if v, ok := data[key]; ok {
			switch val := v.(type) {
			case float64:
				return int64(val)
			case json.Number:
				i, _ := val.Int64()
				return i
			case int64:
				return val
			case int:
				return int64(val)
			}
		}
	}
	return 0
}

func getJSONBool(data map[string]interface{}, keys ...string) (bool, bool) {
	for _, key := range keys {
		if v, ok := data[key]; ok {
			switch val := v.(type) {
			case bool:
				return val, true
			case float64:
				return val != 0, true
			}
		}
	}
	return false, false
}

// skipRawFields 非遥测字段集合，这些字段不应出现在遥测数据表格中
var skipRawFields = map[string]bool{
	// 设备信息（通过 info topic 注册到 devices 表，不在遥测流中）
	"sn": true, "model": true, "manufacturer": true,
	"firmware_arm": true, "firmware_esp": true, "firmware_dsp": true, "firmware_bms": true,
	"type": true, "rated_power": true, "rated_voltage": true, "rated_freq": true,
	"battery_voltage": true, "battery_type": true, "cell_count": true,
	// 通用非数据字段
	"timestamp": true, "topic": true, "device_sn": true,
	"created_at": true, "updated_at": true, "time": true,
	// 数组类型字段（不适合表格列展示）
	"voltages": true, "temps": true, "machines": true,
	// OTA 相关
	"progress": true, "status_message": true, "ack": true,
	"file_md5": true, "file_sha256": true, "file_size": true,
	"target": true, "task_id": true, "url": true, "version": true,
	// 命令/消息相关
	"error_message": true, "message": true, "cmd": true,
	"current_version": true, "device_id": true,
}

func (r *DeviceRepository) GetTelemetryData(ctx context.Context, sn, startTime, endTime, granularity string) ([]map[string]interface{}, error) {
	if data, err := r.getTelemetryV2(ctx, sn, startTime, endTime); err != nil {
		return nil, err
	} else if len(data) > 0 {
		return data, nil
	}

	query := `
		SELECT time, topic, data
		FROM v_device_telemetry_compat
		WHERE device_sn = $1 AND time >= $2 AND time <= $3
		ORDER BY time ASC
	`

	rows, err := r.db.Query(ctx, query, sn, startTime, endTime)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// 按时间窗口聚合，将不同 topic 的数据合并到同一时间槽
	type timeSlot struct {
		time              time.Time
		data              map[string]interface{}
		maxDailyPV        float64
		maxDailyDischarge float64
	}

	slots := make(map[string]*timeSlot)
	var orderedKeys []string

	for rows.Next() {
		var dataTime time.Time
		var topic string
		var dataJSON []byte

		if err := rows.Scan(&dataTime, &topic, &dataJSON); err != nil {
			return nil, err
		}

		var rawData map[string]interface{}
		if len(dataJSON) > 0 {
			json.Unmarshal(dataJSON, &rawData)
		}
		if rawData == nil {
			continue
		}

		// 数据可能是嵌套格式 {"data": {...}, "timestamp": ...}，需要提取内层 data
		if nestedData, ok := rawData["data"].(map[string]interface{}); ok {
			rawData = nestedData
		}

		// 根据 granularity 选择聚合粒度
		var key string
		var rounded time.Time
		// roundTo3Minute 将时间向下取整到3分钟窗口，确保同一轮上报的不同topic数据能合并
		roundTo3Minute := func(t time.Time) time.Time {
			minute := t.Minute()
			roundedMinute := minute - (minute % 3)
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), roundedMinute, 0, 0, t.Location())
		}
		switch granularity {
		case "hour":
			rounded = roundTo3Minute(dataTime)
			key = rounded.Format(time.RFC3339)
		case "week", "month":
			rounded = time.Date(dataTime.Year(), dataTime.Month(), dataTime.Day(), 0, 0, 0, 0, dataTime.Location())
			key = rounded.Format("2006-01-02")
		default: // "day" or empty
			// 判断时间跨度，超过2天按天聚合
			startT, _ := time.Parse(time.RFC3339, startTime)
			endT, _ := time.Parse(time.RFC3339, endTime)
			if !startT.IsZero() && !endT.IsZero() && endT.Sub(startT) > 48*time.Hour {
				rounded = time.Date(dataTime.Year(), dataTime.Month(), dataTime.Day(), 0, 0, 0, 0, dataTime.Location())
				key = rounded.Format("2006-01-02")
			} else {
				rounded = roundTo3Minute(dataTime)
				key = rounded.Format(time.RFC3339)
			}
		}

		if _, exists := slots[key]; !exists {
			slots[key] = &timeSlot{time: rounded, data: make(map[string]interface{})}
			orderedKeys = append(orderedKeys, key)
		}
		slot := slots[key]

		// mappedKeys 记录已被标准化映射的原始字段名，避免 pass-through 产生重复列
		mappedKeys := make(map[string]bool)

		// setFloat 设置浮点字段（零值也写入，保留夜间 0W 等有效读数）
		setFloat := func(stdKey string, val float64, rawKeys ...string) {
			slot.data[stdKey] = val
			for _, rk := range rawKeys {
				mappedKeys[rk] = true
			}
		}

		// setString 设置字符串字段
		setString := func(stdKey string, val string, rawKeys ...string) {
			if val != "" {
				slot.data[stdKey] = val
			}
			for _, rk := range rawKeys {
				mappedKeys[rk] = true
			}
		}

		// setInt 设置整数字段
		setInt := func(stdKey string, val int64, rawKeys ...string) {
			if val != 0 {
				slot.data[stdKey] = val
			}
			for _, rk := range rawKeys {
				mappedKeys[rk] = true
			}
		}

		// 根据 topic 提取对应字段，映射为前端标准化的字段名
		switch topic {
		case "data/ac":
			setFloat("ac_voltage", getJSONFloat(rawData, "ac_voltage", "voltage"), "ac_voltage", "voltage")
			setFloat("ac_current", getJSONFloat(rawData, "ac_current", "current"), "ac_current", "current")
			setFloat("ac_power", getJSONFloat(rawData, "ac_power", "power"), "ac_power", "power")
			setFloat("ac_frequency", getJSONFloat(rawData, "ac_frequency", "frequency"), "ac_frequency", "frequency")
			setFloat("apparent_power", getJSONFloat(rawData, "apparent_power", "apparent"), "apparent_power", "apparent")
			setFloat("power_factor", getJSONFloat(rawData, "power_factor", "pf"), "power_factor", "pf")
			setFloat("load_rate", getJSONFloat(rawData, "load_rate", "load_percent"), "load_rate", "load_percent")
			setFloat("voltage_thd", getJSONFloat(rawData, "voltage_thd", "thd_v"), "voltage_thd", "thd_v")

			// Field aliases for device_model_field compatibility
			if v, ok := slot.data["apparent_power"]; ok {
				slot.data["ac_apparent"] = v
			}
			if v, ok := slot.data["power_factor"]; ok {
				slot.data["ac_pf"] = v
			}
			if v, ok := slot.data["load_rate"]; ok {
				slot.data["ac_load_percent"] = v
			}
			if v, ok := slot.data["voltage_thd"]; ok {
				slot.data["ac_thd_v"] = v
			}
			if v, ok := slot.data["ac_voltage"]; ok {
				slot.data["voltage"] = v
			}
			if v, ok := slot.data["ac_current"]; ok {
				slot.data["current"] = v
			}
			if v, ok := slot.data["ac_power"]; ok {
				slot.data["power"] = v
			}

		case "data/battery":
			setFloat("battery_soc", getJSONFloat(rawData, "batt_soc", "soc", "battery_soc"), "batt_soc", "soc", "battery_soc")
			setFloat("battery_voltage", getJSONFloat(rawData, "batt_voltage", "voltage", "battery_voltage"), "batt_voltage", "voltage", "battery_voltage")
			setFloat("battery_current", getJSONFloat(rawData, "batt_current", "current", "battery_current"), "batt_current", "current", "battery_current")
			setFloat("battery_capacity", getJSONFloat(rawData, "batt_capacity", "capacity_remain", "remaining_capacity", "battery_capacity"), "batt_capacity", "capacity_remain", "remaining_capacity", "battery_capacity")
			setFloat("battery_health", getJSONFloat(rawData, "batt_soh", "soh", "battery_health"), "batt_soh", "soh", "battery_health")
			setFloat("rated_capacity", getJSONFloat(rawData, "capacity_total", "rated_capacity"), "capacity_total", "rated_capacity")
			setFloat("charge_discharge_power", getJSONFloat(rawData, "batt_power", "power", "charge_discharge_power"), "batt_power", "power", "charge_discharge_power")
			setInt("cycle_count", getJSONInt(rawData, "cycle_count"), "cycle_count")
			setFloat("cell_max_temp", getJSONFloat(rawData, "temp_max", "cell_max_temp"), "temp_max", "cell_max_temp")
			setFloat("cell_min_temp", getJSONFloat(rawData, "temp_min", "cell_min_temp"), "temp_min", "cell_min_temp")
			setFloat("cell_max_voltage", getJSONFloat(rawData, "cell_volt_max"), "cell_volt_max")
			setFloat("cell_min_voltage", getJSONFloat(rawData, "cell_volt_min"), "cell_volt_min")
			setFloat("cell_voltage_diff", getJSONFloat(rawData, "cell_volt_diff"), "cell_volt_diff")
			setString("charge_status", getJSONString(rawData, "charge_state", "charge_status"), "charge_state", "charge_status")
			setFloat("battery_avg_temp", getJSONFloat(rawData, "temp_battery", "battery_avg_temp"), "temp_battery", "battery_avg_temp")
			setInt("bms_fault_code", getJSONInt(rawData, "bms_fault_code"), "bms_fault_code")
			setFloat("protect_status", getJSONFloat(rawData, "protect_status"), "protect_status")
			// remaining_capacity 已映射到 battery_capacity
			setFloat("max_chg_current", getJSONFloat(rawData, "max_chg_current"), "max_chg_current")
			setFloat("max_dischg_current", getJSONFloat(rawData, "max_dischg_current"), "max_dischg_current")
			setFloat("charge_volt_ref", getJSONFloat(rawData, "charge_volt_ref"), "charge_volt_ref")
			setFloat("dischg_cut_volt", getJSONFloat(rawData, "dischg_cut_volt"), "dischg_cut_volt")

			// Field aliases for device_model_field compatibility
			if v, ok := slot.data["battery_soc"]; ok {
				slot.data["batt_soc"] = v
			}
			if v, ok := slot.data["battery_voltage"]; ok {
				slot.data["batt_voltage"] = v
			}
			if v, ok := slot.data["battery_current"]; ok {
				slot.data["batt_current"] = v
			}
			if v, ok := slot.data["charge_discharge_power"]; ok {
				slot.data["batt_power"] = v
			}
			if v, ok := slot.data["cycle_count"]; ok {
				slot.data["batt_cycle_count"] = v
			}
			if v, ok := slot.data["cell_max_temp"]; ok {
				slot.data["batt_temp_max"] = v
			}
			if v, ok := slot.data["cell_min_temp"]; ok {
				slot.data["batt_temp_min"] = v
			}
			if v, ok := slot.data["cell_max_voltage"]; ok {
				slot.data["batt_cell_volt_max"] = v
			}
			if v, ok := slot.data["cell_min_voltage"]; ok {
				slot.data["batt_cell_volt_min"] = v
			}
			if v, ok := slot.data["charge_status"]; ok {
				slot.data["batt_charge_state"] = v
			}
			if v, ok := slot.data["battery_health"]; ok {
				slot.data["batt_soh"] = v
			}
			if v, ok := slot.data["battery_avg_temp"]; ok {
				slot.data["batt_temp_battery"] = v
			}
			if v, ok := slot.data["rated_capacity"]; ok {
				slot.data["batt_capacity_total"] = v
			}
			if v, ok := slot.data["battery_capacity"]; ok {
				slot.data["batt_capacity_remain"] = v
			}

		case "data/pv":
			setFloat("pv1_voltage", getJSONFloat(rawData, "pv1_voltage", "pv_voltage"), "pv1_voltage", "pv_voltage")
			setFloat("pv1_current", getJSONFloat(rawData, "pv1_current", "pv_current"), "pv1_current", "pv_current")
			setFloat("pv1_power", getJSONFloat(rawData, "pv1_power", "pv_power"), "pv1_power", "pv_power")
			setFloat("pv2_voltage", getJSONFloat(rawData, "pv2_voltage"), "pv2_voltage")
			setFloat("pv2_current", getJSONFloat(rawData, "pv2_current"), "pv2_current")
			setFloat("pv2_power", getJSONFloat(rawData, "pv2_power"), "pv2_power")
			setFloat("pv_total_power", getJSONFloat(rawData, "pv_power_total", "pv_total_power"), "pv_power_total", "pv_total_power")
			setString("mppt_status", getJSONString(rawData, "mppt_state", "mppt_status"), "mppt_state", "mppt_status")
			setFloat("pv1_voltage_max", getJSONFloat(rawData, "pv1_voltage_max"), "pv1_voltage_max")
			setFloat("pv1_power_max", getJSONFloat(rawData, "pv1_power_max"), "pv1_power_max")
			setFloat("pv2_voltage_max", getJSONFloat(rawData, "pv2_voltage_max"), "pv2_voltage_max")
			setFloat("pv2_power_max", getJSONFloat(rawData, "pv2_power_max"), "pv2_power_max")

			// Field aliases for device_model_field compatibility
			if v, ok := slot.data["pv1_voltage"]; ok {
				slot.data["pv_pv1_voltage"] = v
			}
			if v, ok := slot.data["pv1_current"]; ok {
				slot.data["pv_pv1_current"] = v
			}
			if v, ok := slot.data["pv1_power"]; ok {
				slot.data["pv_pv1_power"] = v
			}
			if v, ok := slot.data["pv2_voltage"]; ok {
				slot.data["pv_pv2_voltage"] = v
			}
			if v, ok := slot.data["pv2_current"]; ok {
				slot.data["pv_pv2_current"] = v
			}
			if v, ok := slot.data["pv2_power"]; ok {
				slot.data["pv_pv2_power"] = v
			}

		case "data/status":
			setString("run_status", getJSONString(rawData, "state", "run_status"), "state", "run_status")
			setInt("fault_code", getJSONInt(rawData, "fault_code"), "fault_code")
			setInt("alarm_code", getJSONInt(rawData, "alarm_code"), "alarm_code")
			setFloat("inverter_temp", getJSONFloat(rawData, "temp_inv", "sys_temp_inv", "inverter_temp"), "temp_inv", "sys_temp_inv", "inverter_temp")
			setFloat("heatsink_temp", getJSONFloat(rawData, "temp_mos", "heatsink_temp"), "temp_mos", "heatsink_temp")
			setFloat("ambient_temp", getJSONFloat(rawData, "temp_ambient", "ambient_temp"), "temp_ambient", "ambient_temp")
			setFloat("dc_bus_voltage", getJSONFloat(rawData, "dc_bus_voltage"), "dc_bus_voltage")
			setFloat("vbus1", getJSONFloat(rawData, "vbus1"), "vbus1")
			setFloat("vbus2", getJSONFloat(rawData, "vbus2"), "vbus2")
			setFloat("efficiency", getJSONFloat(rawData, "efficiency", "sys_efficiency"), "efficiency", "sys_efficiency")
			setFloat("run_time", getJSONFloat(rawData, "runtime_hours", "run_time"), "runtime_hours", "run_time")
			setFloat("fan_speed", getJSONFloat(rawData, "fan_speed"), "fan_speed")

			// Field aliases for device_model_field compatibility
			if v, ok := slot.data["inverter_temp"]; ok {
				slot.data["temp_inv"] = v
			}
			if v, ok := slot.data["heatsink_temp"]; ok {
				slot.data["temp_mos"] = v
			}
			if v, ok := slot.data["ambient_temp"]; ok {
				slot.data["temp_env"] = v
			}
			if v, ok := slot.data["run_status"]; ok {
				slot.data["work_state"] = v
			}

		case "data/energy":
			dailyPV := getJSONFloat(rawData, "daily_pv", "energy_daily_pv")
			if dailyPV > slot.maxDailyPV {
				slot.maxDailyPV = dailyPV
			}
			mappedKeys["daily_pv"] = true
			mappedKeys["energy_daily_pv"] = true
			dailyDischarge := getJSONFloat(rawData, "daily_discharge", "energy_daily_discharge")
			if dailyDischarge > slot.maxDailyDischarge {
				slot.maxDailyDischarge = dailyDischarge
			}
			mappedKeys["daily_discharge"] = true
			mappedKeys["energy_daily_discharge"] = true
			setFloat("total_energy", getJSONFloat(rawData, "total_pv", "energy_total_pv"), "total_pv", "energy_total_pv")
			setFloat("daily_charge", getJSONFloat(rawData, "daily_charge", "energy_daily_charge"), "daily_charge", "energy_daily_charge")
			setFloat("total_charge", getJSONFloat(rawData, "total_charge", "energy_total_charge"), "total_charge", "energy_total_charge")
			setFloat("total_discharge", getJSONFloat(rawData, "total_discharge", "energy_total_discharge"), "total_discharge", "energy_total_discharge")
			setFloat("daily_consumption", getJSONFloat(rawData, "daily_load", "energy_daily_load"), "daily_load", "energy_daily_load")
			setFloat("total_consumption", getJSONFloat(rawData, "total_load", "energy_total_load"), "total_load", "energy_total_load")
			setFloat("total_run_time", getJSONFloat(rawData, "runtime_hours", "total_run_time"), "runtime_hours", "total_run_time")

		case "data/control":
			setFloat("power_limit", getJSONFloat(rawData, "power_limit"), "power_limit")
			if v, ok := getJSONBool(rawData, "charge_enable"); ok {
				slot.data["charge_enable"] = v
			}
			mappedKeys["charge_enable"] = true
			if v, ok := getJSONBool(rawData, "discharge_enable"); ok {
				slot.data["discharge_enable"] = v
			}
			mappedKeys["discharge_enable"] = true
			if v, ok := getJSONBool(rawData, "grid_charge_enable"); ok {
				slot.data["grid_charge_enable"] = v
			}
			mappedKeys["grid_charge_enable"] = true
			setFloat("max_charge_current", getJSONFloat(rawData, "max_charge_current"), "max_charge_current")
			setFloat("max_discharge_current", getJSONFloat(rawData, "max_discharge_current"), "max_discharge_current")
		}

		// 透传原始数据中未被映射且非元数据的字段（如 data/cells 的 cell_count 等）
		for rawKey, rawVal := range rawData {
			if mappedKeys[rawKey] || skipRawFields[rawKey] {
				continue
			}
			if _, exists := slot.data[rawKey]; !exists {
				switch v := rawVal.(type) {
				case float64:
					if v != 0 {
						slot.data[rawKey] = v
					}
				case string:
					if v != "" {
						slot.data[rawKey] = v
					}
				case bool:
					slot.data[rawKey] = v
				case nil:
					// skip nil
				default:
					// 跳过数组、嵌套对象等复杂类型
				}
			}
		}
	}

	// 跨时间槽向前继承：对于每个时间槽，如果某个标准字段不存在但前一个时间槽有该字段，则从前一个时间槽复制过来
	carryFields := []string{
		// ac
		"ac_voltage", "ac_current", "ac_power", "ac_frequency", "apparent_power", "power_factor", "load_rate", "voltage_thd",
		"voltage", "current", "power",
		"ac_apparent", "ac_pf", "ac_load_percent", "ac_thd_v",
		// battery
		"battery_soc", "battery_voltage", "battery_current", "battery_capacity", "battery_health",
		"rated_capacity", "charge_discharge_power", "cell_max_temp", "cell_min_temp",
		"cell_max_voltage", "cell_min_voltage", "cell_voltage_diff", "charge_status",
		"battery_avg_temp", "bms_fault_code", "protect_status", "max_chg_current",
		"max_dischg_current", "charge_volt_ref", "dischg_cut_volt",
		"batt_soc", "batt_voltage", "batt_current", "batt_power", "batt_cycle_count", "batt_temp_max",
		// pv
		"pv1_voltage", "pv1_current", "pv1_power", "pv2_voltage", "pv2_current", "pv2_power",
		"pv_total_power", "pv_power_total", "mppt_status",
		"pv1_voltage_max", "pv1_power_max", "pv2_voltage_max", "pv2_power_max",
		"pv_pv1_voltage", "pv_pv1_current", "pv_pv1_power", "pv_pv2_voltage", "pv_pv2_current", "pv_pv2_power",
		// status
		"run_status", "fault_code", "alarm_code", "inverter_temp", "heatsink_temp", "ambient_temp",
		"dc_bus_voltage", "efficiency", "run_time", "fan_speed",
		"temp_inv", "temp_mos", "temp_env", "work_state",
		// energy
		"total_energy", "daily_charge", "total_charge", "total_discharge",
		"daily_consumption", "total_consumption", "total_run_time",
		"total_pv", "total_load",
	}
	for i := 1; i < len(orderedKeys); i++ {
		prevSlot := slots[orderedKeys[i-1]]
		currSlot := slots[orderedKeys[i]]
		for _, field := range carryFields {
			if _, exists := currSlot.data[field]; !exists {
				if prevVal, exists := prevSlot.data[field]; exists {
					currSlot.data[field] = prevVal
				}
			}
		}
	}

	// 构建结果数组
	results := make([]map[string]interface{}, 0, len(orderedKeys))
	for _, key := range orderedKeys {
		slot := slots[key]
		// 对于按天/周/月聚合的场景，填充能量字段
		if slot.maxDailyPV > 0 {
			slot.data["energy"] = slot.maxDailyPV
		}
		if slot.maxDailyDischarge > 0 {
			slot.data["discharge"] = slot.maxDailyDischarge
		}
		slot.data["time"] = slot.time
		slot.data["timestamp"] = slot.time
		results = append(results, slot.data)
	}

	return results, nil
}

func (r *DeviceRepository) GetLifecycleHistory(ctx context.Context, sn string, page, pageSize int) ([]map[string]interface{}, int64, error) {
	var total int64
	countQuery := `SELECT COUNT(*) FROM device_lifecycle WHERE device_sn = $1`
	if err := r.db.QueryRow(ctx, countQuery, sn).Scan(&total); err != nil {
		return []map[string]interface{}{}, 0, err
	}

	offset := (page - 1) * pageSize
	query := `
		SELECT id, device_sn, event_type, description, triggered_by, metadata, created_at
		FROM device_lifecycle
		WHERE device_sn = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`

	rows, err := r.db.Query(ctx, query, sn, pageSize, offset)
	if err != nil {
		return []map[string]interface{}{}, 0, err
	}
	defer rows.Close()

	results := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id int64
		var deviceSN, eventType string
		var description *string
		var triggeredBy *int64
		var metadata []byte
		var createdAt time.Time

		if err := rows.Scan(&id, &deviceSN, &eventType, &description, &triggeredBy, &metadata, &createdAt); err != nil {
			return []map[string]interface{}{}, 0, err
		}

		item := map[string]interface{}{
			"id":         id,
			"device_sn":  deviceSN,
			"event_type": eventType,
			"created_at": createdAt,
		}

		if description != nil {
			item["description"] = *description
		}

		if triggeredBy != nil {
			item["triggered_by"] = *triggeredBy
		}

		if len(metadata) > 0 {
			var meta map[string]interface{}
			json.Unmarshal(metadata, &meta)
			item["metadata"] = meta
		}

		results = append(results, item)
	}

	return results, total, nil
}

func (r *DeviceRepository) GetOverview(ctx context.Context, userID int64, tz string) (map[string]interface{}, error) {
	todayStr := timezone.TodayInTimezone(tz)

	query := `
		SELECT COUNT(DISTINCT d.id) as device_count,
			   COUNT(DISTINCT CASE WHEN d.status IN (1, 2) THEN d.id END) as online_count,
			   COUNT(DISTINCT CASE WHEN d.status = 2 THEN d.id END) as fault_count
		FROM devices d
		WHERE d.deleted_at IS NULL
		AND d.sn IN (SELECT sn FROM devices WHERE user_id = $1 AND deleted_at IS NULL UNION SELECT device_sn FROM user_device_rel WHERE user_id = $1)
	`

	result := make(map[string]interface{})
	var deviceCount, onlineCount, faultCount int

	err := r.db.QueryRow(ctx, query, userID).Scan(&deviceCount, &onlineCount, &faultCount)
	if err != nil {
		return nil, err
	}

	var todayEnergy float64
	energyQuery := `
		SELECT ROUND(COALESCE(SUM(e.pv_energy), 0)::numeric, 2)::float8
		FROM device_energy_day e
		JOIN devices d ON d.sn = e.device_sn AND d.deleted_at IS NULL
		WHERE e.stat_date = $2::date
		AND d.sn IN (SELECT sn FROM devices WHERE user_id = $1 AND deleted_at IS NULL UNION SELECT device_sn FROM user_device_rel WHERE user_id = $1)
	`
	r.db.QueryRow(ctx, energyQuery, userID, todayStr).Scan(&todayEnergy)

	result["device_count"] = deviceCount
	result["online_count"] = onlineCount
	result["fault_count"] = faultCount
	result["today_energy"] = todayEnergy
	result["today_income"] = 0.0

	return result, nil
}

func (r *DeviceRepository) GetCommandHistory(ctx context.Context, sn string, page, pageSize int, taskIDs ...string) ([]map[string]interface{}, int64, error) {
	offset := (page - 1) * pageSize

	var total int64
	filter := "device_sn = $1"
	args := []any{sn}
	if len(taskIDs) > 0 && taskIDs[0] != "" {
		filter += " AND task_id = $2"
		args = append(args, taskIDs[0])
	}
	// Receipt polling always requests the first page of one task. Count matching
	// rows in the same snapshot, without assuming task_id is unique. Later pages
	// still need a separate count when OFFSET leaves an empty page.
	countColumn := ""
	if len(args) == 2 && offset == 0 {
		countColumn = ", COUNT(*) OVER ()"
	} else {
		if err := r.db.QueryRow(ctx, "SELECT COUNT(*) FROM device_cmd_logs WHERE "+filter, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}

	rows, err := r.db.Query(ctx, `
		SELECT id, device_sn, cmd, COALESCE(task_id,''), params, COALESCE(status,''), result, message, data, sent_at`+countColumn+`
		FROM device_cmd_logs WHERE `+filter+fmt.Sprintf(" ORDER BY sent_at DESC, id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2), append(args, pageSize, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	// 初始化为空切片：JSON 序列化为 [] 而非 null，避免前端分页契约校验失败
	commands := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id int64
		var deviceSn, cmdName, taskID, status string
		var paramsJSON, dataJSON []byte
		var result, msg *string
		var sentAt *time.Time

		dest := []any{&id, &deviceSn, &cmdName, &taskID, &paramsJSON, &status, &result, &msg, &dataJSON, &sentAt}
		if countColumn != "" {
			dest = append(dest, &total)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, 0, fmt.Errorf("scan command history: %w", err)
		}

		item := map[string]interface{}{
			"id":            id,
			"device_sn":     deviceSn,
			"command_name":  cmdName,
			"command_code":  cmdName,
			"command_label": cmdName,
			"task_id":       taskID,
			"req_id":        taskID,
			"status":        status,
			"created_at":    sentAt,
		}

		if len(paramsJSON) > 0 {
			var p map[string]interface{}
			json.Unmarshal(paramsJSON, &p)
			item["params"] = p
		}
		if msg != nil && *msg != "" {
			item["result_message"] = *msg
		} else if result != nil && (status == "pending" || status == "queued" || status == "sent") {
			// UpdateCommandLogStatus stores the transport detail in result.
			item["result_message"] = *result
		}
		if result != nil {
			item["result"] = *result
		}
		if len(dataJSON) > 0 {
			var d map[string]interface{}
			json.Unmarshal(dataJSON, &d)
			item["data"] = d
		}

		commands = append(commands, item)
	}

	return commands, total, rows.Err()
}

func (r *DeviceRepository) Delete(ctx context.Context, sn string) error {
	_, err := r.db.Exec(ctx, `UPDATE devices SET deleted_at = NOW() WHERE sn = $1`, sn)
	if err == nil {
		r.invalidateDeviceCache(ctx, sn)
	}
	return err
}

type AlarmRepository struct {
	db *pgxpool.Pool
}

func NewAlarmRepository(db *pgxpool.Pool) *AlarmRepository {
	return &AlarmRepository{db: db}
}

type AlarmListParams struct {
	UserID     int64
	StationID  int64
	Status     int
	AlarmLevel int
	Keyword    string
	// StartTime/EndTime 为 YYYY-MM-DD 日期字符串（可选），按 created_at 日期范围
	// 过滤且含边界日期（endTime 截止到当日 23:59:59），语义与 notifications
	// 列表接口的同名参数一致。为空时不追加条件。
	StartTime     string
	EndTime       string
	Page          int
	PageSize      int
	IsSystemAdmin bool
}

// appendAlarmDateRangeFilter 追加 created_at 日期范围过滤（YYYY-MM-DD，含边界日期）。
// 参数为空时原样返回，查询行为不变。
func appendAlarmDateRangeFilter(baseQuery string, args []interface{}, argIdx int, startTime, endTime string) (string, []interface{}, int) {
	if startTime != "" {
		baseQuery += fmt.Sprintf(" AND created_at >= $%d", argIdx)
		args = append(args, startTime)
		argIdx++
	}
	if endTime != "" {
		baseQuery += fmt.Sprintf(" AND created_at <= $%d", argIdx)
		args = append(args, endTime+" 23:59:59")
		argIdx++
	}
	return baseQuery, args, argIdx
}

func (r *AlarmRepository) List(ctx context.Context, params AlarmListParams) ([]*model.Alarm, int64, error) {
	offset := (params.Page - 1) * params.PageSize

	// 系统管理员可查看所有告警，普通用户只能查看自己的
	isAdmin := params.IsSystemAdmin

	var baseQuery string
	var args []interface{}
	argIdx := 1

	if isAdmin {
		baseQuery = `FROM alarms WHERE 1=1`
	} else {
		baseQuery = `FROM alarms WHERE user_id = $1`
		args = append(args, params.UserID)
		argIdx = 2
	}

	if params.StationID > 0 {
		baseQuery += fmt.Sprintf(" AND station_id = $%d", argIdx)
		args = append(args, params.StationID)
		argIdx++
	}

	if params.Status >= 0 {
		baseQuery += fmt.Sprintf(" AND status = $%d", argIdx)
		args = append(args, params.Status)
		argIdx++
	}

	if params.AlarmLevel > 0 {
		baseQuery += fmt.Sprintf(" AND alarm_level = $%d", argIdx)
		args = append(args, params.AlarmLevel)
		argIdx++
	}

	if params.Keyword != "" {
		baseQuery += fmt.Sprintf(" AND (device_sn ILIKE $%d OR fault_message ILIKE $%d OR fault_code ILIKE $%d)", argIdx, argIdx, argIdx)
		args = append(args, "%"+params.Keyword+"%")
		argIdx++
	}

	baseQuery, args, argIdx = appendAlarmDateRangeFilter(baseQuery, args, argIdx, params.StartTime, params.EndTime)

	countQuery := `SELECT COUNT(*) ` + baseQuery
	var total int64
	if err := r.db.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `
		SELECT id, device_sn, station_id, user_id, alarm_level, fault_code, fault_message,
			   fault_detail, status, occurred_at, recovered_at, handled_at, handled_by, created_at
	` + baseQuery + ` ORDER BY occurred_at DESC LIMIT $` + fmt.Sprintf("%d", argIdx) + ` OFFSET $` + fmt.Sprintf("%d", argIdx+1)

	args = append(args, params.PageSize, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	alarms := make([]*model.Alarm, 0)
	for rows.Next() {
		var alarm model.Alarm
		var stationID, handledBy sql.NullInt64
		var recoveredAt, handledAt sql.NullTime
		var faultDetail sql.NullString

		if err := rows.Scan(
			&alarm.ID, &alarm.DeviceSN, &stationID, &alarm.UserID, &alarm.AlarmLevel,
			&alarm.FaultCode, &alarm.FaultMessage, &faultDetail, &alarm.Status,
			&alarm.OccurredAt, &recoveredAt, &handledAt, &handledBy, &alarm.CreatedAt,
		); err != nil {
			return nil, 0, err
		}

		if stationID.Valid {
			alarm.StationID = &stationID.Int64
		}
		if handledBy.Valid {
			alarm.HandledBy = &handledBy.Int64
		}
		if recoveredAt.Valid {
			alarm.RecoveredAt = &recoveredAt.Time
		}
		if handledAt.Valid {
			alarm.HandledAt = &handledAt.Time
		}
		if faultDetail.Valid {
			alarm.FaultDetail = faultDetail.String
		}

		alarms = append(alarms, &alarm)
	}

	return alarms, total, nil
}

func (r *AlarmRepository) GetByDeviceSN(ctx context.Context, sn string, page, pageSize int) ([]*model.Alarm, int64, error) {
	offset := (page - 1) * pageSize

	countQuery := `SELECT COUNT(*) FROM alarms WHERE device_sn = $1`
	var total int64
	if err := r.db.QueryRow(ctx, countQuery, sn).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `
		SELECT id, device_sn, station_id, user_id, alarm_level, fault_code, fault_message,
			   fault_detail, status, occurred_at, recovered_at, handled_at, handled_by, created_at
		FROM alarms WHERE device_sn = $1 ORDER BY occurred_at DESC LIMIT $2 OFFSET $3
	`

	rows, err := r.db.Query(ctx, query, sn, pageSize, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	alarms := make([]*model.Alarm, 0)
	for rows.Next() {
		var alarm model.Alarm
		var stationID, handledBy sql.NullInt64
		var recoveredAt, handledAt sql.NullTime
		var faultDetail sql.NullString

		if err := rows.Scan(
			&alarm.ID, &alarm.DeviceSN, &stationID, &alarm.UserID, &alarm.AlarmLevel,
			&alarm.FaultCode, &alarm.FaultMessage, &faultDetail, &alarm.Status,
			&alarm.OccurredAt, &recoveredAt, &handledAt, &handledBy, &alarm.CreatedAt,
		); err != nil {
			return nil, 0, err
		}

		if stationID.Valid {
			alarm.StationID = &stationID.Int64
		}
		if handledBy.Valid {
			alarm.HandledBy = &handledBy.Int64
		}
		if recoveredAt.Valid {
			alarm.RecoveredAt = &recoveredAt.Time
		}
		if handledAt.Valid {
			alarm.HandledAt = &handledAt.Time
		}
		if faultDetail.Valid {
			alarm.FaultDetail = faultDetail.String
		}

		alarms = append(alarms, &alarm)
	}

	return alarms, total, nil
}

func (r *AlarmRepository) GetByID(ctx context.Context, id int64) (*model.Alarm, error) {
	query := `
		SELECT id, device_sn, station_id, user_id, alarm_level, fault_code, fault_message,
			   fault_detail, status, occurred_at, recovered_at, handled_at, handled_by, created_at
		FROM alarms WHERE id = $1
	`

	var alarm model.Alarm
	var stationID, handledBy sql.NullInt64
	var recoveredAt, handledAt sql.NullTime
	var faultDetail sql.NullString

	err := r.db.QueryRow(ctx, query, id).Scan(
		&alarm.ID, &alarm.DeviceSN, &stationID, &alarm.UserID, &alarm.AlarmLevel,
		&alarm.FaultCode, &alarm.FaultMessage, &faultDetail, &alarm.Status,
		&alarm.OccurredAt, &recoveredAt, &handledAt, &handledBy, &alarm.CreatedAt,
	)

	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}

	if stationID.Valid {
		alarm.StationID = &stationID.Int64
	}
	if handledBy.Valid {
		alarm.HandledBy = &handledBy.Int64
	}
	if recoveredAt.Valid {
		alarm.RecoveredAt = &recoveredAt.Time
	}
	if handledAt.Valid {
		alarm.HandledAt = &handledAt.Time
	}
	if faultDetail.Valid {
		alarm.FaultDetail = faultDetail.String
	}

	return &alarm, nil
}

func (r *AlarmRepository) MarkHandled(ctx context.Context, id int64, userID int64) error {
	query := `UPDATE alarms SET status = 1, handled_at = NOW(), handled_by = $1 WHERE id = $2`
	_, err := r.db.Exec(ctx, query, userID, id)
	return err
}

func (r *AlarmRepository) MarkRead(ctx context.Context, ids []int64, userID int64) error {
	query := `UPDATE alarms SET status = 1 WHERE id = ANY($1) AND status = 0`
	_, err := r.db.Exec(ctx, query, ids)
	return err
}

func (r *AlarmRepository) MarkIgnored(ctx context.Context, id int64) error {
	query := `UPDATE alarms SET status = 2 WHERE id = $1`
	_, err := r.db.Exec(ctx, query, id)
	return err
}

func (r *AlarmRepository) Delete(ctx context.Context, id int64) error {
	query := `DELETE FROM alarms WHERE id = $1`
	_, err := r.db.Exec(ctx, query, id)
	return err
}

func (r *AlarmRepository) ClearAll(ctx context.Context) error {
	query := `DELETE FROM alarms`
	_, err := r.db.Exec(ctx, query)
	return err
}

func (r *AlarmRepository) GetStats(ctx context.Context, userID int64, isSystemAdmin bool) (map[string]interface{}, error) {
	isAdmin := isSystemAdmin

	var query string
	if isAdmin {
		query = `
			SELECT COUNT(*) as total,
				   COUNT(CASE WHEN status = 0 THEN 1 END) as unhandled,
				   COUNT(CASE WHEN status = 1 THEN 1 END) as handled,
				   COUNT(CASE WHEN alarm_level = 3 THEN 1 END) as critical
			FROM alarms
		`
	} else {
		query = `
			SELECT COUNT(*) as total,
				   COUNT(CASE WHEN status = 0 THEN 1 END) as unhandled,
				   COUNT(CASE WHEN status = 1 THEN 1 END) as handled,
				   COUNT(CASE WHEN alarm_level = 3 THEN 1 END) as critical
			FROM alarms
			WHERE user_id = $1
		`
	}

	var total, unhandled, handled, critical int
	if isAdmin {
		if err := r.db.QueryRow(ctx, query).Scan(&total, &unhandled, &handled, &critical); err != nil {
			return nil, err
		}
	} else {
		if err := r.db.QueryRow(ctx, query, userID).Scan(&total, &unhandled, &handled, &critical); err != nil {
			return nil, err
		}
	}
	return map[string]interface{}{
		"total":     total,
		"unhandled": unhandled,
		"handled":   handled,
		"critical":  critical,
	}, nil
}

func (r *DeviceRepository) RequestUnbind(ctx context.Context, deviceSN string, requestedBy int64, reason string) (int64, error) {
	// Check for existing pending request to prevent duplicates (code-level guard).
	var existing int64
	checkQuery := `SELECT COUNT(*) FROM device_unbind_requests WHERE device_sn = $1 AND status = 'pending'`
	if err := r.db.QueryRow(ctx, checkQuery, deviceSN).Scan(&existing); err != nil {
		return 0, err
	}
	if existing > 0 {
		return 0, fmt.Errorf("该设备已有待审核的解绑请求")
	}

	var id int64
	query := `INSERT INTO device_unbind_requests (device_sn, requested_by, reason, status, created_at)
		VALUES ($1, $2, $3, 'pending', NOW()) RETURNING id`
	if err := r.db.QueryRow(ctx, query, deviceSN, requestedBy, reason).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func (r *DeviceRepository) GetUnbindRequests(ctx context.Context, page, pageSize int) ([]map[string]interface{}, int64, error) {
	var total int64
	if err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM device_unbind_requests`).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * pageSize
	query := `
		SELECT id, device_sn, requested_by, reason, status, reviewed_by, review_comment, reviewed_at, created_at
		FROM device_unbind_requests
		ORDER BY created_at DESC
		LIMIT $1 OFFSET $2
	`
	rows, err := r.db.Query(ctx, query, pageSize, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	results := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id int64
		var deviceSN string
		var requestedBy int64
		var reason, status *string
		var reviewedBy *int64
		var reviewComment *string
		var reviewedAt, createdAt *time.Time

		if err := rows.Scan(&id, &deviceSN, &requestedBy, &reason, &status, &reviewedBy, &reviewComment, &reviewedAt, &createdAt); err != nil {
			return nil, 0, err
		}

		item := map[string]interface{}{
			"id":           id,
			"device_sn":    deviceSN,
			"requested_by": requestedBy,
		}
		if reason != nil {
			item["reason"] = *reason
		}
		if status != nil {
			item["status"] = *status
		}
		if reviewedBy != nil {
			item["reviewed_by"] = *reviewedBy
		}
		if reviewComment != nil {
			item["review_comment"] = *reviewComment
		}
		if reviewedAt != nil {
			item["reviewed_at"] = *reviewedAt
		}
		if createdAt != nil {
			item["created_at"] = *createdAt
		}
		results = append(results, item)
	}
	return results, total, nil
}

func (r *DeviceRepository) ApproveUnbind(ctx context.Context, id int64, reviewerID int64, comment string) error {
	query := `UPDATE device_unbind_requests SET status = 'approved', reviewed_by = $1, review_comment = $2, reviewed_at = NOW() WHERE id = $3 AND status = 'pending'`
	tag, err := r.db.Exec(ctx, query, reviewerID, comment, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("request not found or already processed")
	}

	var deviceSN string
	if err := r.db.QueryRow(ctx, `SELECT device_sn FROM device_unbind_requests WHERE id = $1`, id).Scan(&deviceSN); err == nil {
		r.db.Exec(ctx, `UPDATE devices SET user_id = 0, station_id = NULL WHERE sn = $1`, deviceSN)
	}
	return nil
}

func (r *DeviceRepository) RejectUnbind(ctx context.Context, id int64, reviewerID int64, comment string) error {
	query := `UPDATE device_unbind_requests SET status = 'rejected', reviewed_by = $1, review_comment = $2, reviewed_at = NOW() WHERE id = $3 AND status = 'pending'`
	tag, err := r.db.Exec(ctx, query, reviewerID, comment, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("request not found or already processed")
	}
	return nil
}

// UpdateInstallerID 更新设备的安装商ID
func (r *DeviceRepository) UpdateInstallerID(ctx context.Context, sn string, installerID *int64) error {
	_, err := r.db.Exec(ctx, `UPDATE devices SET installer_id = $1, updated_at = NOW() WHERE sn = $2`, installerID, sn)
	return err
}

// BatchUpdateInstallerID 批量更新设备的安装商ID
func (r *DeviceRepository) BatchUpdateInstallerID(ctx context.Context, sns []string, installerID int64) error {
	_, err := r.db.Exec(ctx, `UPDATE devices SET installer_id = $1, updated_at = NOW() WHERE sn = ANY($2)`, installerID, sns)
	return err
}

func (r *UserRepository) LogAudit(ctx context.Context, operatorID int64, operatorName, action, resourceType, resourceID, detail, ip string) {
	// resource_id 为 bigint 类型，空字符串会导致类型转换错误
	var resID *int64
	if resourceID != "" {
		if v, err := strconv.ParseInt(resourceID, 10, 64); err == nil {
			resID = &v
		}
	}
	query := `INSERT INTO audit_logs (operator_id, operator_name, action, resource_type, resource_id, detail, ip, created_at)
			  VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())`
	_, err := r.db.Exec(ctx, query, operatorID, operatorName, action, resourceType, resID, detail, ip)
	if err != nil {
		// 审计日志写入失败不影响主业务，仅记录警告
		fmt.Printf("Failed to write audit log: %v\n", err)
	}
}

// ============================================================================
// Invitation Repository
// ============================================================================

// InvitationQuerier interface for invitation queries
type InvitationQuerier interface {
	Query(ctx context.Context, sql string, args ...interface{}) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...interface{}) pgx.Row
}
