import 'dart:async';
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_screenutil/flutter_screenutil.dart';
import 'package:go_router/go_router.dart';
import 'package:inv_app/core/theme/app_theme.dart';
import 'package:inv_app/core/theme/csergy_assets.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/core/utils/realtime_payload.dart';
import 'package:inv_app/features/device/presentation/widgets/device_connection_card.dart';
import 'package:inv_app/core/utils/api_response.dart';
import 'package:inv_app/core/utils/energy_schedule.dart';
import 'package:inv_app/core/utils/device_command_state.dart';
import 'package:inv_app/features/device/domain/services/device_command_receipt.dart';
import 'package:inv_app/core/utils/timezone_utils.dart';
import 'package:inv_app/core/widgets/app_toast.dart';
import 'package:inv_app/core/widgets/skeleton_widgets.dart';
import 'package:inv_app/core/widgets/styled_refresh_indicator.dart';
import 'package:inv_app/core/widgets/xiaoshuo_state_panel.dart';

import 'package:inv_app/l10n/app_localizations.dart';
import 'package:inv_app/features/device/presentation/widgets/device_power_buttons.dart';
import 'package:uuid/uuid.dart';

part 'device_control_sections.dart';
part 'device_energy_plan.dart';

double? _watts(Object? value) {
  final watts = value is num ? value.toDouble() : double.tryParse('$value');
  return watts != null && watts.isFinite ? watts : null;
}

class DeviceControlPage extends StatefulWidget {
  final String deviceSN;

  const DeviceControlPage({
    super.key,
    required this.deviceSN,
    this.showEnergyPlan = false,
  });

  final bool showEnergyPlan;

  @override
  State<DeviceControlPage> createState() => _DeviceControlPageState();
}

class _DeviceControlPageState extends State<DeviceControlPage>
    with SingleTickerProviderStateMixin, WidgetsBindingObserver {
  late TabController _tabController;

  // Shared state
  bool _loading = true;
  int _failedSectionCount = 0;
  bool _allFailed = false;
  bool _foreground = true;
  bool _refreshing = false;
  bool _pendingRefresh = false;
  int _activeTab = 0;
  DateTime? _capabilitiesFetched;
  String? _capabilitiesVersion;
  DateTime? _sampleTime;
  String? _diagnosticState;
  bool _reportedSoc = false;

  bool get _visible =>
      mounted && _foreground && (ModalRoute.of(context)?.isCurrent ?? true);
  bool get _fresh {
    final sampled = _sampleTime;
    final age = sampled == null ? null : DateTime.now().difference(sampled);
    return _isOnline &&
        _powerSampleAvailable &&
        age != null &&
        age >= const Duration(minutes: -1) &&
        age <= const Duration(minutes: 5) &&
        !const {'offline', 'stale', 'inverter_fault'}
            .contains(_diagnosticState);
  }

  bool _isOnline = false;
  bool _powerSampleAvailable = false;
  bool _commandBusy = false;
  bool _muteEnabled = false;
  Timer? _pollTimer;
  Timer? _refreshTimer;
  int _pollGeneration = 0;
  Set<String> _allowedCommands = {};
  Map<String, String> _disabledReasons = {};

  String? _commandHint(String command) {
    final l10n = AppLocalizations.of(context)!;
    return switch (_disabledReasons[command]) {
      'permission_denied' => l10n.str('err_permission_denied'),
      'offline' => l10n.deviceOfflineWarning,
      'stale_telemetry' => l10n.str('control_result_stale'),
      'protocol_unsupported' => l10n.str('control_protocol_unsupported'),
      'firmware_too_old' => l10n.str('control_firmware_too_old'),
      'model_mismatch' => l10n.str('control_model_mismatch'),
      'disabled' => l10n.str('control_action_disabled'),
      _ => null,
    };
  }

  Map<String, int> _riskLevels = {};
  Map<String, dynamic> _realtimeData = {};
  Map<String, dynamic> _deviceInfo = {};
  Map<String, dynamic> _controlState = {};
  List<dynamic> _commandHistory = [];
  double _reserveSoc = 20;
  double _chargeTargetSoc = 100;
  int? _chargeSpeedPreset;
  Map<String, dynamic> _bmsLimits = {};
  List<Map<String, dynamic>> _energySchedule = [];
  int _energyScheduleRevision = 0;
  String _energyScheduleTimezone = 'Asia/Shanghai';
  bool _energyScheduleEnabled = true;
  Map<String, dynamic>? _nextScheduleAction;
  bool _pauseStatusKnown = false;
  bool _scheduleEditable = false;
  bool _savingSchedule = false;
  Map<String, dynamic> _scheduleSettings = {};
  Map<String, Map<String, dynamic>> _scheduleCapabilities = {};
  Map<String, dynamic>? _energyAdvice;
  bool _loadingEnergyAdvice = false;
  bool _failedEnergyAdvice = false;
  List<Map<String, dynamic>>? _energyScheduleRuns;
  List<dynamic> _controlOverrides = [];
  bool _isListOrPage(dynamic value) =>
      value is List || (value is Map && value['items'] is List);

  bool _canSend(String command) =>
      _fresh &&
      !_commandBusy &&
      _allowedCommands.contains(command) &&
      _capabilitiesFetched != null &&
      DateTime.now().difference(_capabilitiesFetched!) <
          const Duration(minutes: 5);

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _activeTab = widget.showEnergyPlan ? 2 : 0;
    _tabController =
        TabController(length: 4, initialIndex: _activeTab, vsync: this)
          ..addListener(_onTabChanged);
    _fetchAllData();
    _refreshTimer = Timer.periodic(const Duration(seconds: 30), (_) {
      if (_visible && !_commandBusy && !_refreshing && !_savingSchedule) {
        _fetchAllData(showLoading: false, periodic: true);
      }
    });
  }

  void _onTabChanged() {
    if (_tabController.index == _activeTab) return;
    _activeTab = _tabController.index;
    _fetchAllData(showLoading: false);
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    _foreground = state == AppLifecycleState.resumed;
    if (_foreground && _visible && !_commandBusy) {
      _fetchAllData(showLoading: false);
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _pollTimer?.cancel();
    _refreshTimer?.cancel();
    _tabController.dispose();
    super.dispose();
  }

  Future<void> _fetchAllData({
    bool showLoading = true,
    bool periodic = false,
  }) async {
    if (!mounted) return;
    if (_refreshing) {
      _pendingRefresh = true;
      return;
    }
    _refreshing = true;
    if (showLoading) setState(() => _loading = true);
    final tab = _activeTab;
    final results = await Future.wait([
      if (tab != 2) _fetchControlFields(force: !periodic),
      if (tab == 0 || tab == 1) _fetchRealtimeData(),
      if (tab == 1 || tab == 3 || (tab == 0 && !periodic)) _fetchControlState(),
      if (tab == 2) _fetchEnergySchedule(),
      if (tab == 2) _fetchEnergyScheduleRuns(),
      if (tab == 3) _fetchCommandHistory(),
    ]);
    _refreshing = false;
    if (!mounted) return;
    if (_pendingRefresh || tab != _activeTab) {
      _pendingRefresh = false;
      await _fetchAllData(showLoading: false);
      return;
    }
    setState(() {
      _failedSectionCount = results.where((ok) => !ok).length;
      _allFailed = _failedSectionCount == results.length && !periodic;
      _loading = false;
    });
  }

  Future<bool> _fetchControlFields({required bool force}) async {
    final dio = getIt<Dio>();
    try {
      final res = await dio.get('/devices/by-sn/${widget.deviceSN}');
      final data = unwrapApiResponse<Map<String, dynamic>>(
        res.data,
        validate: (v) => v is Map<String, dynamic>,
        expected: 'device detail',
      );
      if (!mounted) return false;
      final wasOnline = _isOnline;
      _deviceInfo = data;
      _isOnline = deviceCloudOnline(data);
      final detail = data['device'] is Map ? data['device'] as Map : data;
      final version = [
        for (final key in [
          'model_id',
          'model',
          'reported_model',
          'firmware_esp',
          'firmware_arm',
          'firmware_dsp',
          'hardware_version',
          'capability_revision',
          'info_reported_at',
        ])
          detail[key],
      ].join('|');
      if (_activeTab == 3) return true;
      final needsRecheck = _isOnline &&
          (!wasOnline ||
              _disabledReasons.values.any(
                (reason) => reason == 'offline' || reason == 'stale_telemetry',
              ));
      if (!force &&
          !needsRecheck &&
          version == _capabilitiesVersion &&
          _capabilitiesFetched != null &&
          DateTime.now().difference(_capabilitiesFetched!) <
              const Duration(minutes: 5)) {
        return true;
      }
      setState(() {
        _allowedCommands = {};
        _disabledReasons = {};
      });
      final caps = await dio
          .get('/devices/by-sn/${widget.deviceSN}/control-capabilities');
      final items = unwrapApiResponse<List<dynamic>>(
        caps.data,
        validate: (v) => v is List,
        expected: 'control capabilities',
      );
      _allowedCommands = enabledDeviceCommands(items);
      _disabledReasons = {
        for (final item in items.whereType<Map>())
          if (item['command_code'] is String &&
              item['disabled_reason'] is String)
            item['command_code'] as String: item['disabled_reason'] as String,
      };
      _riskLevels = {
        for (final item in items.whereType<Map>())
          if (item['command_code'] is String && item['risk_level'] is num)
            item['command_code'] as String: (item['risk_level'] as num).toInt(),
      };
      _capabilitiesVersion = version;
      _capabilitiesFetched = DateTime.now();
      return true;
    } catch (_) {
      _allowedCommands = {};
      _disabledReasons = {};
      _capabilitiesFetched = null;
      return false;
    }
  }

  Future<bool> _fetchRealtimeData() async {
    try {
      final res =
          await getIt<Dio>().get('/devices/by-sn/${widget.deviceSN}/realtime');
      final body = unwrapApiResponse<Map<String, dynamic>>(
        res.data,
        validate: (v) => v is Map<String, dynamic>,
        expected: 'realtime',
      );
      final inner = body['realtime'];
      final rt = normalizeRealtimePayload(
        inner is Map ? Map<String, dynamic>.from(inner) : body,
      );
      final stamp = telemetryTime(
        body['data_time'] ?? rt['updated_at'] ?? rt['timestamp'],
      );
      if (!mounted) return false;
      setState(() {
        _diagnosticState = body['diagnostics']?['state'] as String?;
        _powerSampleAvailable =
            body['online'] != false && canReplaceTelemetry(_sampleTime, stamp);
        if (canReplaceTelemetry(_sampleTime, stamp)) {
          _realtimeData = rt;
          _sampleTime = stamp;
        }
      });
      return true;
    } catch (_) {
      if (mounted) setState(() => _powerSampleAvailable = false);
      return false;
    }
  }

  bool get _modbusPowerDevice {
    final device = _deviceInfo['device'];
    final detail = device is Map ? device : _deviceInfo;
    final firmware = detail['firmware_esp'];
    const models = {'PWR2KH12H1', '2KU', '3KU', '6KU', '12KU', 'CS-MB-PANEL'};
    return [detail['reported_model'], detail['model']]
            .whereType<String>()
            .any((model) => models.contains(model.trim().toUpperCase())) ||
        (firmware is String &&
            firmware.trim().toLowerCase().endsWith('-modbus-full'));
  }

  bool? get _acOutputOn {
    if (!_fresh) return null;
    return deviceAcOutputState(_realtimeData, modbus: _modbusPowerDevice);
  }

  Future<bool> _fetchEnergySchedule() async {
    final dio = getIt<Dio>();
    final startRevision = _energyScheduleRevision;
    var success = true;
    try {
      final res = await dio.get(_energySchedulePath);
      final data = unwrapApiResponse<Map<String, dynamic>>(
        res.data,
        validate: isEnergySchedulePayload,
        expected: 'a schedule object containing periods',
      );
      if (mounted &&
          !_savingSchedule &&
          _energyScheduleRevision == startRevision) {
        setState(() => _acceptEnergySchedule(data));
      }
    } catch (_) {
      if (mounted) {
        setState(() {
          _scheduleEditable = false;
          _nextScheduleAction = null;
        });
      }
      success = false;
    }

    try {
      final res = await dio.get(
        '/devices/by-sn/${Uri.encodeComponent(widget.deviceSN)}/control-overrides',
      );
      final data = unwrapApiResponse<dynamic>(
        res.data,
        validate: _isListOrPage,
        expected: 'a list or page object',
      );
      if (mounted) {
        setState(() {
          _pauseStatusKnown = true;
          _controlOverrides = data is List
              ? data
              : (data is Map ? (data['items'] as List? ?? []) : []);
        });
      }
    } catch (_) {
      if (mounted) {
        setState(() {
          _pauseStatusKnown = false;
          _controlOverrides = [];
        });
      }
      success = false;
    }
    return success;
  }

  void _acceptEnergySchedule(Map<String, dynamic> data) {
    final revision = (data['revision'] as num?)?.toInt() ?? 0;
    _energySchedule = normalizeSchedulePeriods(data['periods']);
    _energyScheduleRevision = revision;
    _energyScheduleTimezone = data['timezone'] as String? ?? 'Asia/Shanghai';
    _energyScheduleEnabled = data['enabled'] as bool? ?? true;
    final next = data['next_action'];
    _nextScheduleAction =
        _energyScheduleEnabled && next is Map<String, dynamic> ? next : null;
    _scheduleEditable = data['can_edit'] as bool? ?? false;
    final settings = data['settings'];
    _scheduleSettings = settings is Map<String, dynamic> ? settings : {};
    final capabilities = data['capabilities'];
    if (capabilities is List) {
      _scheduleCapabilities = {
        for (final cap in capabilities.whereType<Map<String, dynamic>>())
          if (cap['action'] is String) cap['action'] as String: cap,
      };
    }
  }

  Future<bool> _fetchEnergyScheduleRuns() async {
    try {
      final response = await getIt<Dio>().get('$_energySchedulePath/runs');
      final data = unwrapApiResponse<List<dynamic>>(
        response.data,
        validate: (value) => value is List,
        expected: 'a list of schedule runs',
      );
      if (mounted) {
        setState(
          () => _energyScheduleRuns = data.whereType<Map<String, dynamic>>().toList(),
        );
      }
    } catch (_) {
      if (mounted) setState(() => _energyScheduleRuns = null);
      return false;
    }
    return true;
  }

  String get _energySchedulePath =>
      '/devices/by-sn/${Uri.encodeComponent(widget.deviceSN)}/energy-schedule';

  Future<bool> _fetchControlState() async {
    final dio = getIt<Dio>();
    try {
      final res =
          await dio.get('/devices/by-sn/${widget.deviceSN}/control-state');
      final data = unwrapApiResponse<Map<String, dynamic>>(
        res.data,
        validate: (value) => value is Map<String, dynamic>,
        expected: 'an object',
      );
      if (mounted) {
        setState(() {
          _controlState = data;
          // Parse BMS limits if present
          _bmsLimits = (data['bms_limits'] as Map<String, dynamic>?) ??
              (data['reported']?['bms_limits'] as Map<String, dynamic>?) ??
              {};
          final reported = data['reported'];
          final low = reported is Map ? reported['soc_low'] : null;
          final high = reported is Map ? reported['soc_high'] : null;
          _reportedSoc = low is num &&
              high is num &&
              low >= 0 &&
              high <= 100 &&
              low < high;
          if (low is num && high is num && _reportedSoc) {
            _reserveSoc = low.toDouble();
            _chargeTargetSoc = high.toDouble();
          }
          final limit = reported is Map ? reported['max_current_pct'] : null;
          _chargeSpeedPreset =
              switch (limit) { 30 => 0, 60 => 1, 100 => 2, _ => null };
          final muted = reported is Map ? reported['mute'] : null;
          if (muted is bool) _muteEnabled = muted;
        });
      }
      return true;
    } catch (_) {
      if (mounted) setState(() => _reportedSoc = false);
      return false;
    }
  }

  Future<bool> _fetchCommandHistory() async {
    final dio = getIt<Dio>();
    try {
      final res = await dio.get(
        '/devices/by-sn/${widget.deviceSN}/commands',
        queryParameters: {'page_size': 20},
      );
      final data = unwrapApiResponse<dynamic>(
        res.data,
        validate: _isListOrPage,
        expected: 'a list or page object',
      );
      List? items;
      if (data is Map) {
        items = data['items'] as List?;
      } else if (data is List) {
        items = data;
      }
      if (mounted) {
        setState(() => _commandHistory = items ?? []);
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  // ─────────────────────────────────────────────────────────────────────
  //  Command sending (preserved from original)
  // ─────────────────────────────────────────────────────────────────────

  Future<void> _sendCommand(
    String commandCode, {
    Map<String, dynamic>? params,
  }) async {
    if (!mounted) return;
    final l10n = AppLocalizations.of(context)!;
    final power = const {'ac_on', 'ac_off'}.contains(commandCode);
    if (!_canSend(commandCode) ||
        (power && _availableAcCommand != commandCode)) {
      return;
    }
    setState(() => _commandBusy = true);
    var polling = false;
    try {
      final dio = getIt<Dio>();
      final dispatch = await dispatchDeviceCommand(
        dio, widget.deviceSN, commandCode, params ?? {},
      );

      if (!mounted) return;
      if (dispatch.status == 'submitted') {
        _showCommandStatusSnack('submitted');
        await _fetchRealtimeData();
        return;
      }
      AppToast.show(
        context,
        dispatch.uncertain
            ? l10n.str('control_tracking_unknown', {'id': dispatch.taskId})
            : l10n.str('control_waiting_execution'),
      );
      polling = true;
      _pollCommandStatus(dispatch.taskId, uncertain: dispatch.uncertain);
    } catch (e) {
      // 异常细节仅记录日志，用户侧给可行动的固定话术
      debugPrint('command send failed [$commandCode]: $e');
      if (mounted) {
        AppToast.show(
          context,
          e is ApiBusinessException ? e.message : l10n.str('control_result_unknown'),
          type: ToastType.error,
        );
      }
    } finally {
      if (!polling && mounted) {
        if (_visible) await _fetchControlState();
        if (mounted) setState(() => _commandBusy = false);
      }
    }
  }

  /// Poll command status every 3 seconds, timeout after 60 seconds.
  void _pollCommandStatus(String taskID, {required bool uncertain}) {
    final l10n = AppLocalizations.of(context)!;
    _pollTimer?.cancel();
    final generation = ++_pollGeneration;
    const pollInterval = Duration(seconds: 3);
    const timeout = Duration(seconds: 60);
    final startTime = DateTime.now();
    String? lastDisplayedStatus = uncertain ? 'pending' : null;

    void poll() async {
      if (!mounted || generation != _pollGeneration) return;

      if (!_visible) {
        _pollTimer = Timer(pollInterval, poll);
        return;
      }
      if (DateTime.now().difference(startTime) >= timeout) {
        if (mounted && generation == _pollGeneration) {
          setState(() => _commandBusy = false);
          unawaited(_fetchAllData(showLoading: false));
          ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(
              content: Text(l10n.str('control_result_unknown')),
              backgroundColor: AppColors.warning,
              duration: const Duration(seconds: 3),
            ),
          );
        }
        return;
      }

      try {
        final dio = getIt<Dio>();
        final record = await fetchCommandReceipt(dio, widget.deviceSN, taskID);

        if (!mounted || generation != _pollGeneration) return;
        if (!_visible) {
          _pollTimer = Timer(pollInterval, poll);
          return;
        }

        final status = record == null ? null : deviceCommandStatus(record);

        if (status != null && status != lastDisplayedStatus) {
          lastDisplayedStatus = status;
          _showCommandStatusSnack(status);
        }

        if (status != null && isTerminalDeviceCommand(status)) {
          await _fetchAllData(showLoading: false);
          if (mounted) setState(() => _commandBusy = false);
          return;
        }
      } catch (_) {}

      if (mounted && generation == _pollGeneration) {
        _pollTimer = Timer(pollInterval, poll);
      }
    }

    poll();
  }

  void _showCommandStatusSnack(String status) {
    if (!mounted) return;
    final l10n = AppLocalizations.of(context)!;

    final message = l10n.str(deviceCommandStatusLabel(status));
    final type = isSuccessfulDeviceCommand(status)
        ? ToastType.success
        : const {'failed', 'rejected', 'cancelled'}.contains(status)
            ? ToastType.error
            : ToastType.info;
    AppToast.show(context, message, type: type);
  }

  // ─────────────────────────────────────────────────────────────────────
  //  Build
  // ─────────────────────────────────────────────────────────────────────

  @override
  Widget build(BuildContext context) {
    final l10n = AppLocalizations.of(context)!;
    return Scaffold(
      backgroundColor: AppColor.surfaceHover(context),
      appBar: PreferredSize(
        preferredSize: Size.fromHeight(100.h),
        child: AppBar(
          title: Text(
            l10n.deviceControl,
            style: TextStyle(
              fontWeight: FontWeight.w600,
              fontSize: 17.sp,
            ),
          ),
          centerTitle: true,
          elevation: 0,
          scrolledUnderElevation: 0.5,
          backgroundColor: AppColor.surfaceContainer(context),
          foregroundColor: AppColor.textPrimary(context),
          bottom: TabBar(
            controller: _tabController,
            labelColor: AppColors.primary,
            unselectedLabelColor: AppColor.textSecondary(context),
            indicatorColor: AppColors.primary,
            labelStyle: TextStyle(fontSize: 13.sp, fontWeight: FontWeight.w600),
            unselectedLabelStyle: TextStyle(fontSize: 13.sp),
            tabAlignment: TabAlignment.fill,
            tabs: [
              Tab(text: l10n.str('control_tab_running')),
              Tab(text: l10n.str('control_tab_battery')),
              Tab(text: l10n.str('control_tab_energy_plan')),
              Tab(text: l10n.deviceInfo),
            ],
          ),
        ),
      ),
      body: _loading
          ? const SkeletonDeviceControl()
          : _allFailed
              // 小烁警示动作插画：控制页全部数据加载失败（美术路由 C5/failure）
              ? XiaoshuoStatePanel(
                  asset: CsergyAssets.xiaoshuoWarning,
                  title: l10n.str('control_load_failed'),
                  message: l10n.loadFailed,
                  size: 184,
                  action: OutlinedButton(
                    onPressed: _fetchAllData,
                    child: Text(l10n.retry),
                  ),
                )
              : Column(
                  children: [
                    if (_failedSectionCount > 0)
                      Material(
                        color: _allFailed
                            ? AppColors.error.withValues(alpha: 0.1)
                            : AppColors.warning.withValues(alpha: 0.12),
                        child: Padding(
                          padding: EdgeInsets.symmetric(
                            horizontal: 16.w,
                            vertical: 8.h,
                          ),
                          child: Row(
                            children: [
                              Icon(
                                _allFailed
                                    ? Icons.error_outline
                                    : Icons.warning_amber_rounded,
                                color: _allFailed
                                    ? AppColors.error
                                    : AppColors.warning,
                              ),
                              SizedBox(width: 8.w),
                              Expanded(
                                child: Text(
                                  _allFailed
                                      ? l10n.str('control_load_failed')
                                      : l10n.str('control_partial_failed', {
                                          'count': '$_failedSectionCount',
                                        }),
                                  style: TextStyle(fontSize: 13.sp),
                                ),
                              ),
                              TextButton(
                                onPressed: _fetchAllData,
                                child: Text(l10n.retry),
                              ),
                            ],
                          ),
                        ),
                      ),
                    Expanded(
                      child: TabBarView(
                        controller: _tabController,
                        children: [
                          _buildRunningTab(),
                          _buildBatteryProtectionTab(),
                          _buildEnergyScheduleTab(),
                          _buildDeviceInfoTab(),
                        ],
                      ),
                    ),
                  ],
                ),
    );
  }

  // ─────────────────────────────────────────────────────────────────────
  //  Offline warning banner
  // ─────────────────────────────────────────────────────────────────────

  Widget _buildOfflineWarning() {
    final l10n = AppLocalizations.of(context)!;
    if (_isOnline || _deviceInfo.isEmpty) return const SizedBox.shrink();
    return Container(
      margin: EdgeInsets.only(bottom: 12.h),
      padding: EdgeInsets.all(12.w),
      decoration: BoxDecoration(
        color: AppColors.warning.withValues(alpha: 0.1),
        borderRadius: BorderRadius.circular(10.r),
        border: Border.all(color: AppColors.warning.withValues(alpha: 0.3)),
      ),
      child: Row(
        children: [
          Icon(Icons.wifi_off_rounded, size: 18.w, color: AppColors.warning),
          SizedBox(width: 10.w),
          Expanded(
            child: Text(
              l10n.deviceOfflineWarning,
              style: TextStyle(fontSize: 12.sp, color: AppColors.warning),
            ),
          ),
        ],
      ),
    );
  }

  // ─────────────────────────────────────────────────────────────────────
  //  Tab 1 — 运行
  // ─────────────────────────────────────────────────────────────────────

  Widget _buildRunningTab() {
    return StyledRefreshIndicator(
      onRefresh: () => _fetchAllData(showLoading: false),
      child: ListView(
        padding: EdgeInsets.all(16.w),
        children: [
          _buildOfflineWarning(),

          if (!_fresh && _realtimeData.isNotEmpty)
            DeviceConnectionCard(
              icon: Icons.history,
              connection: AppLocalizations.of(context)!.str('control_cached'),
              connected: false,
              dataStatus:
                  AppLocalizations.of(context)!.str('control_result_stale'),
              sampleTime: _sampleTime,
            ),
          // AC 输出开关
          _buildAcOutputCard(),

          SizedBox(height: 12.h),

          // 当前运行模式
          _buildRunModeCard(),

          SizedBox(height: 12.h),

          // 能源流简化展示
          _buildEnergyFlowCard(),

          SizedBox(height: 12.h),

          // 临时静音按钮
          _buildMuteCard(),
        ],
      ),
    );
  }

  Widget _buildAcOutputCard() {
    final l10n = AppLocalizations.of(context)!;
    final outputOn = _acOutputOn;
    final action = outputOn == true ? 'ac_off' : 'ac_on';
    final riskLevel = _riskLevels[action] ?? 2;
    final sameReason = _disabledReasons['ac_on'] == _disabledReasons['ac_off'];
    final hint = outputOn == null && !sameReason
        ? null
        : _modbusPowerDevice && _disabledReasons[action] == 'protocol_unsupported'
            ? l10n.str('control_panel_power_unconfirmed')
            : _commandHint(action);
    final statusColor = switch (outputOn) {
      true => AppColors.success,
      false => AppColors.error,
      null => AppColor.textSecondary(context),
    };
    return Container(
      decoration: AppColor.card(context),
      padding: EdgeInsets.symmetric(horizontal: 16.w, vertical: 16.h),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Container(
                width: 40.w,
                height: 40.w,
                decoration: BoxDecoration(
                  color: statusColor.withValues(alpha: 0.1),
                  borderRadius: BorderRadius.circular(10.r),
                ),
                child: Icon(
                  outputOn == false
                      ? Icons.power_off
                      : Icons.power_settings_new,
                  size: 20.sp,
                  color: statusColor,
                ),
              ),
              SizedBox(width: 12.w),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      l10n.str('control_ac_output'),
                      style: TextStyle(
                        fontSize: 14.sp,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                    SizedBox(height: 2.h),
                    Text(
                      switch (outputOn) {
                        true => l10n.str('control_enabled'),
                        false => l10n.str('control_disabled'),
                        null => l10n.str('no_data'),
                      },
                      style: TextStyle(
                        fontSize: 12.sp,
                        color: AppColor.textSecondary(context),
                      ),
                    ),
                  ],
                ),
              ),
              if (riskLevel >= 2)
                Container(
                  padding: EdgeInsets.symmetric(
                    horizontal: 6.w,
                    vertical: 2.h,
                  ),
                  decoration: BoxDecoration(
                    color: AppColors.warning.withValues(alpha: 0.1),
                    borderRadius: BorderRadius.circular(4.r),
                  ),
                  child: Text(
                    riskLevel >= 3
                        ? l10n.str('risk_level_high')
                        : l10n.str('risk_level_medium'),
                    style: TextStyle(
                      fontSize: 10.sp,
                      color: AppColors.warning,
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                ),
            ],
          ),
          SizedBox(height: 12.h),
          DevicePowerButton(
            startLabel: l10n.str('open'),
            stopLabel: l10n.str('close'),
            turnOn: outputOn == null ? null : !outputOn,
            busy: _commandBusy,
            onPressed: _availableAcCommand == null
                ? null
                : () => _toggleAcOutput(outputOn == false),
          ),
          if (_isOnline && hint != null)
            Text(hint)
          else if (_isOnline &&
              _modbusPowerDevice &&
              !_allowedCommands.contains('ac_on') &&
              !_allowedCommands.contains('ac_off'))
            Text(l10n.str('control_power_capability_missing'))
          else if (_isOnline && outputOn == null)
            Text(l10n.str('control_power_voltage_unconfirmed')),
        ],
      ),
    );
  }

  String? get _availableAcCommand {
    final outputOn = _acOutputOn;
    if (!_isOnline || outputOn == null) return null;
    final command = outputOn ? 'ac_off' : 'ac_on';
    return _canSend(command) ? command : null;
  }

  void _toggleAcOutput(bool turnOn) {
    final l10n = AppLocalizations.of(context)!;
    final command = turnOn ? 'ac_on' : 'ac_off';
    if (_commandBusy || _availableAcCommand != command) return;
    final riskLevel = _riskLevels[command] ?? 2;
    // 不做乐观更新：UI 状态由命令终态成功后的 _fetchAllData() 回填，
    // 避免命令失败时开关状态与设备实际状态不一致
    if (riskLevel >= 2) {
      _showConfirmDialog(
        turnOn
            ? l10n.str('control_enable_ac_title')
            : l10n.str('control_disable_ac_title'),
        turnOn
            ? l10n.str('control_enable_ac_confirm')
            : l10n.str('control_disable_ac_confirm'),
        () {
          _sendCommand(command);
        },
      );
    } else {
      _sendCommand(command);
    }
  }

  Widget _buildRunModeCard() {
    final l10n = AppLocalizations.of(context)!;
    final runMode = _realtimeData['work_state'] ??
        _realtimeData['run_mode'] ??
        _realtimeData['running_mode'] ??
        _realtimeData['mode'];
    final modeStr = _mapRunMode(runMode, l10n);
    return Container(
      decoration: AppColor.card(context),
      padding: EdgeInsets.symmetric(horizontal: 16.w, vertical: 16.h),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Icon(
                Icons.settings_suggest_outlined,
                size: 20.sp,
                color: AppColors.primary,
              ),
              SizedBox(width: 8.w),
              Text(
                l10n.str('control_current_mode'),
                style: TextStyle(
                  fontSize: 14.sp,
                  fontWeight: FontWeight.w600,
                ),
              ),
            ],
          ),
          SizedBox(height: 8.h),
          Container(
            width: double.infinity,
            padding: EdgeInsets.symmetric(
              horizontal: 12.w,
              vertical: 10.h,
            ),
            decoration: BoxDecoration(
              color: AppColors.primary.withValues(alpha: 0.05),
              borderRadius: BorderRadius.circular(8.r),
            ),
            child: Text(
              modeStr,
              style: TextStyle(
                fontSize: 16.sp,
                fontWeight: FontWeight.w600,
                color: AppColors.primary,
              ),
            ),
          ),
        ],
      ),
    );
  }

  /// 运行模式枚举 → 语义文案（与 Web 端 workState 映射对齐：
  /// 0=待机 1=逆变 2=旁路 4=故障；未知值原样展示）
  String _mapRunMode(dynamic runMode, AppLocalizations l10n) {
    if (runMode == null) return '—';
    switch (runMode.toString()) {
      case '0':
      case 'standby':
        return l10n.str('run_mode_standby');
      case '1':
      case 'inverting':
        return l10n.str('run_mode_inverting');
      case '2':
      case 'bypass':
        return l10n.str('run_mode_bypass');
      case '4':
      case 'fault':
        return l10n.str('run_mode_fault');
      case 'charging':
        return l10n.str('run_mode_charging');
      case 'discharging':
        return l10n.str('run_mode_discharging');
      default:
        return runMode.toString();
    }
  }

  Widget _buildEnergyFlowCard() {
    final l10n = AppLocalizations.of(context)!;
    final rt = _realtimeData;
    final pvPower = _watts(rt['pv_total_power'] ?? rt['pv_power']);
    final chgW = _watts(rt['battery_charge_power'] ?? rt['charge_power']);
    final disW = _watts(rt['battery_discharge_power'] ?? rt['discharge_power']);
    final battPower = (chgW != null || disW != null)
        ? (chgW ?? 0) - (disW ?? 0)
        : _watts(rt['battery_power']);
    final loadPower = _watts(rt['output_power'] ?? rt['load_power']);

    return Container(
      decoration: AppColor.card(context),
      padding: EdgeInsets.symmetric(horizontal: 16.w, vertical: 16.h),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Icon(
                Icons.bolt_rounded,
                size: 20.sp,
                color: AppColors.orange,
              ),
              SizedBox(width: 8.w),
              Text(
                l10n.str('control_energy_flow'),
                style: TextStyle(
                  fontSize: 14.sp,
                  fontWeight: FontWeight.w600,
                ),
              ),
            ],
          ),
          SizedBox(height: 12.h),
          Row(
            children: [
              Expanded(
                child: _buildEnergyFlowItem(
                  icon: Icons.wb_sunny_outlined,
                  label: l10n.pv,
                  value: pvPower,
                  unit: 'W',
                  color: AppColors.orange,
                ),
              ),
              Container(
                width: 1,
                height: 40.h,
                color: AppColor.divider(context),
              ),
              Expanded(
                child: _buildEnergyFlowItem(
                  icon: Icons.battery_charging_full,
                  label: l10n.battery,
                  value: battPower,
                  unit: 'W',
                  color: AppColors.teal,
                ),
              ),
              Container(
                width: 1,
                height: 40.h,
                color: AppColor.divider(context),
              ),
              Expanded(
                child: _buildEnergyFlowItem(
                  icon: Icons.home_outlined,
                  label: l10n.str('load'),
                  value: loadPower,
                  unit: 'W',
                  color: AppColors.blue,
                ),
              ),
            ],
          ),
        ],
      ),
    );
  }

  Widget _buildEnergyFlowItem({
    required IconData icon,
    required String label,
    required dynamic value,
    required String unit,
    required Color color,
  }) {
    final valStr = value != null
        ? (value is num ? value.toStringAsFixed(0) : value.toString())
        : '—';
    return Column(
      children: [
        Icon(icon, size: 22.sp, color: color),
        SizedBox(height: 4.h),
        Text(
          label,
          style: TextStyle(
            fontSize: 11.sp,
            color: AppColor.textSecondary(context),
          ),
        ),
        SizedBox(height: 2.h),
        Text(
          '$valStr $unit',
          style: TextStyle(
            fontSize: 14.sp,
            fontWeight: FontWeight.w600,
            color: AppColor.textPrimary(context),
          ),
        ),
      ],
    );
  }

  Widget _buildMuteCard() {
    final l10n = AppLocalizations.of(context)!;
    return Container(
      decoration: AppColor.card(context),
      padding: EdgeInsets.symmetric(horizontal: 16.w, vertical: 12.h),
      child: Row(
        children: [
          Container(
            width: 36.w,
            height: 36.w,
            decoration: BoxDecoration(
              color: (_muteEnabled
                      ? AppColors.warning
                      : AppColor.textHint(context))
                  .withValues(alpha: 0.1),
              borderRadius: BorderRadius.circular(8.r),
            ),
            child: Icon(
              _muteEnabled ? Icons.volume_off : Icons.volume_up,
              size: 18.sp,
              color:
                  _muteEnabled ? AppColors.warning : AppColor.textHint(context),
            ),
          ),
          SizedBox(width: 12.w),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  l10n.str('control_temporary_mute'),
                  style: TextStyle(
                    fontSize: 14.sp,
                    fontWeight: FontWeight.w500,
                  ),
                ),
                SizedBox(height: 2.h),
                Text(
                  _muteEnabled
                      ? l10n.str('control_alarm_muted')
                      : l10n.str('control_mute_hint'),
                  style: TextStyle(
                    fontSize: 11.sp,
                    color: AppColor.textHint(context),
                  ),
                ),
              ],
            ),
          ),
          Switch(
            value: _muteEnabled,
            onChanged: _canSend('set_mute')
                ? (v) {
                    _sendCommand('set_mute', params: {'enabled': v});
                  }
                : null,
          ),
        ],
      ),
    );
  }

  // ─────────────────────────────────────────────────────────────────────
  //  Tab 2 — 电池保护
  // ─────────────────────────────────────────────────────────────────────
}
