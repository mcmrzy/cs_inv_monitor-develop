/** @deprecated The old numeric role enum is retained for backward-compatible test mocks only. New code must use isSystemAdmin + permission codes. */
export enum Role {
  SUPER_ADMIN = 0,
  ADMIN = 1,
  OPERATOR = 2,
  DEALER = 3,
  INSTALLER = 4,
  END_USER = 5,
}

/** A single permission grant returned by the backend. */
export interface Permission {
  code: string
  scope: string
}

export interface User {
  id: string
  phone: string
  email: string
  nickname: string
  avatar: string
  isSystemAdmin: boolean
  /** @deprecated Use isSystemAdmin instead. Retained for backward compat during migration. */
  role?: number
  organizationId?: number
  rootTenantId?: number
  parentId?: string
  regionId?: string
  status: number
  timezone: string
  lastLoginAt: string
  createdAt: string
  country?: string
  region_name?: string
  bio?: string
}

export interface Device {
  id: string
  sn: string
  alias?: string
  name?: string
  model: string
  hardware_version?: string
  hardwareVersion?: string
  verified_model?: string
  identity_state?: string
  identity_revision?: number
  frozen?: boolean
  modules?: { target_chip: string; board_code?: string; state?: string; protection_level?: string }[]
  ratedPower: number
  firmwareVersion: string
  firmware_arm?: string
  firmware_esp?: string
  main_version?: string
  /** 0=离线 1=在线 2=故障（2 仍视为在线）。后端 /devices 下发数字，勿按字符串比较。 */
  status: number
  lastOnlineAt: string
  userId: string
  installerId: string
  stationId: string
}

export interface Firmware {
  id: string
  model: string
  hardware_versions?: string[]
  board_codes?: string[]
  version: string
  /** @deprecated Read-only compatibility with historical API records. */
  main_version?: string
  target_chip: string
  file_url: string
  file_size: number
  file_md5: string
  file_sha256: string
  security_version: number
  release_signature: string
  signature_state?: 'pending' | 'verified' | 'missing' | 'invalid'
  changelog: string
  is_force: boolean
  created_at: string
  /** 发布生命周期：draft/published/disabled */
  release_status?: 'draft' | 'published' | 'disabled' | string
  published_at?: string | null
  /** 发布策略 */
  rollout_percent?: number
  rollout_type?: 'all' | 'device' | string
  rollout_targets?: string
  rollback_to_firmware_id?: number | null
}

/** 固件发布请求（范围/灰度/回退目标） */
export interface FirmwarePublishRequest {
  rollout_percent?: number
  rollout_type?: 'all' | 'device'
  rollout_targets?: string
  rollback_to_firmware_id?: number | null
}

/** 设备单模块固件概览（独立模块 OTA） */
export interface FirmwareModuleOverview {
  target: string
  current_version: string
  latest_firmware_id: number
  latest_version: string
  version_state: 'unreported' | 'current' | 'outdated' | string
  update_available: boolean
  changelog: string
  published_at?: string | null
  supported?: boolean
  connected?: boolean
  eligible?: boolean
  supported_channels?: string[]
  compatibility_reason?: 'hardware_version_unknown' | 'no_compatible_firmware' | string
}

/** 设备固件总览 */
export interface DeviceFirmwareOverview {
  device_sn: string
  device_model: string
  hardware_version?: string
  hardware_state?: 'known' | 'unknown'
  is_online: boolean
  modules: FirmwareModuleOverview[]
}

/** 升级任务可选设备（创建任务步骤二；不可升级设备附带原因） */
export interface OTATaskCandidate {
  sn: string
  model: string
  alias?: string
  verified_model?: string
  identity_state?: string
  board_code?: string
  module_state?: string
  protection_level?: string
  current_version?: string
  eligible: boolean
  reason?: string
}

export interface OTATaskCandidateList {
  target_chip?: string
  firmware_id?: number
  items: OTATaskCandidate[]
  total: number
  eligible_count: number
  excluded_count: number
}

/** 设备侧可安装固件资源（published） */
export interface FirmwareResource {
  id: number | string
  model: string
  hardware_versions?: string[]
  board_codes?: string[]
  version: string
  main_version?: string
  target_chip: string
  changelog?: string
  release_status?: string
  published_at?: string | null
  created_at?: string
  file_size?: number
  file_sha256?: string
}

/** 独立模块升级触发请求 */
export interface TriggerFirmwareRequest {
  device_sn: string
  firmware_ids: number[]
  idempotency_key: string
  force_reason?: string
}

/** 单模块固件回退请求 */
export interface RollbackFirmwareRequest {
  device_sn: string
  firmware_id: number
  idempotency_key: string
  force_reason?: string
}

/** 触发/回退返回的任务引用 */
export interface FirmwareTaskRef {
  task_id: number
  firmware_id: number
  target_chip: string
  version: string
  status: string
}

/** 升级历史筛选（在 API 层序列化，组件不拼 URL） */
export interface UpgradeHistoryQuery {
  device_sn?: string
  target_chip?: string
  status?: string
  start_time?: string
  end_time?: string
  page?: number
  page_size?: number
}

export interface DeviceUpgrade {
  id: string
  device_sn: string
  firmware_id: number
  firmware_version: string
  target_chip: string
  old_version: string
  status: string // pending/downloading/upgrading/success/failed/cancelled/blocked/skipped
  stage: string // 设备上报的原始阶段(accepted/downloading/verifying/installing/rebooting/succeeded/failed)，空=旧数据
  progress: number
  stage_progress?: number | null
  overall_progress?: number | null
  error_message: string
  retry_count: number
  pushed_by: string | null
  source?: string // admin/app/local
  started_at: string | null
  completed_at: string | null
  created_at: string
  updated_at: string
  upgrade_package_id?: number | null
  task_id?: number | null
  // 聚合字段（Dashboard 列表用）
  device_model?: string
  total_devices?: number
  success_count?: number
  failed_count?: number
  pending_count?: number
  // 设备当前芯片版本（详情用）
  current_arm_version?: string
  current_esp_version?: string
  // 升级包相关
  package_main_version?: string
}

export interface UpgradeTask {
  id: string
  name: string
  task_type: 'single' | 'package'
  firmware_id?: number | null
  package_id?: number | null
  model: string
  target_version: string
  status: string // draft/pending/scheduled/running/completed/partial_success/failed/cancelled
  execute_mode: string // immediate/scheduled/manual
  scheduled_at?: string | null
  rollout_percent: number
  total_devices: number
  success_count: number
  failed_count: number
  created_by?: number | null
  created_at: string
  executed_at?: string | null
  completed_at?: string | null
  updated_at: string
  // 关联信息
  firmware_version?: string
  firmware_target_chip?: string
  package_main_version?: string
  package_items?: UpgradePackageItem[]
  // 来源（新增）
  source?: 'admin' | 'app' | 'local'
}

export interface UpgradePackage {
  id: string
  model: string
  main_version: string
  changelog: string
  is_force: boolean
  status: number
  created_by: number
  created_at: string
  updated_at: string
  items?: UpgradePackageItem[]
  // 新增字段
  user_version?: string
  user_changelog?: string
  is_published?: boolean
  rollout_type?: 'all' | 'model' | 'user' | 'device'
  rollout_targets?: any
}

export interface UpgradePackageItem {
  id: string
  package_id: number
  firmware_id: number
  target_chip: string
  firmware_version: string
  file_url?: string
  file_size?: number
  file_md5?: string
  file_sha256?: string
}

export interface Alert {
  id: string
  deviceSn: string
  alarmLevel: string
  faultCode: string
  faultMessage: string
  status: string
  occurredAt: string
}

export interface WorkOrder {
  id: string
  title: string
  description: string
  priority: string
  status: string
  createdAt: string
  sla_deadline?: string
  sla_overdue_count?: number
  template_type?: string
  attachments?: { name: string; url: string; type: string; uploadedAt: string }[]
}

export interface PaginatedResponse<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}

export interface PublishPackageRequest {
  is_published: boolean
  rollout_type: 'all' | 'model' | 'user' | 'device'
  rollout_targets?: string
  auto_push?: boolean
  rollout_percent?: number
}

export interface ApiResponse<T> {
  code: number;      // 后端返回 0=成功，非0=错误
  message: string;
  data?: T;
}

/* ==================== Schema-driven Control Types ==================== */

export interface SchemaArg {
  key: string
  type: 'integer' | 'number' | 'boolean' | 'string'
  label?: string
  description?: string
  unit?: string
  min?: number
  max?: number
  step?: number
  default?: unknown
  enum?: (string | number)[]
  required?: boolean
}

export interface ParameterSchema {
  args: SchemaArg[]
  rules?: string[]
}

export interface CommandCapability {
  command_code: string
  display_name: string
  parameter_schema: ParameterSchema | null
  response_schema?: unknown
  timeout_seconds: number
  risk_level: number
  requires_online: boolean
  is_enabled: boolean
  config_domain?: string
  permission_code?: string
  operation_kind?: string
  requires_stopped?: boolean
  requires_bms_online?: boolean
  confirmation_mode?: string
  ttl_seconds?: number
  cooldown_seconds?: number
  ui_schema?: { group?: string; order?: number; display_name?: string } | null
  min_firmware?: string
}

export interface ControlState {
  device_sn: string
  protocol_version: number
  desired: Record<string, unknown>
  reported: Record<string, unknown>
  desired_version?: number
  reported_revision?: number
  sync_status: string
  desired_at?: string
  reported_at?: string
  last_task_id?: string
  updated_at?: string
}
