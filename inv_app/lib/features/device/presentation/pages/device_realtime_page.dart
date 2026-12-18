import 'package:inv_app/features/device/presentation/widgets/modbus_panel_overview.dart';
import 'package:inv_app/features/device/presentation/widgets/device_section_navigation.dart';
import 'package:inv_app/features/device/presentation/widgets/device_connection_card.dart';
import 'package:inv_app/features/device/presentation/widgets/device_settings_heading.dart';
// 设备详情页 —— 实时监控与远程设置
//
// 结构：AppBar + 横幅区（MQTT 降级 / 数据滞后）+ TabBarView + 底部 Tab 栏（4 Tab）
//   Tab1 实时数据    Tab2 能量统计    Tab3 远程设置    Tab4 设备健康
//
// 取数机制保持不变：
//   - _fetchDeviceDetail：GET /devices/by-sn/:sn（realtime_data 展平为 derived 来源）
//   - RealtimeDataService：订阅/轮询获取 InverterRealtime 结构化遥测
//   - DeviceBloc 本地直连：DeviceStartLocalPoll / DeviceStopLocalPoll / DeviceLocalDisconnected

import 'dart:async';
import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter_bloc/flutter_bloc.dart';
import 'package:flutter_screenutil/flutter_screenutil.dart';
import 'package:go_router/go_router.dart';
import 'package:inv_app/core/theme/app_theme.dart';
import 'package:inv_app/core/theme/csergy_assets.dart';
import 'package:inv_app/core/widgets/xiaoshuo_state_panel.dart';
import 'package:inv_app/core/widgets/skeleton_widgets.dart';
import 'package:inv_app/core/widgets/settings_widgets.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/core/services/ble/ble_device_manager.dart';
import 'package:inv_app/core/services/realtime_data_service.dart';
import 'package:inv_app/core/services/connection_mode_service.dart';
import 'package:inv_app/features/device/presentation/bloc/device_bloc.dart';
import 'package:inv_app/features/device/presentation/pages/device_settings_page.dart';
import 'package:inv_app/features/device/presentation/pages/modbus_panel_page.dart';
import 'package:inv_app/features/device/presentation/widgets/energy_dashboard_tabs.dart';
import 'package:inv_app/core/entities/inverter_data.dart';
import 'package:inv_app/core/utils/api_response.dart';
import 'package:inv_app/core/utils/realtime_payload.dart';
import 'package:inv_app/core/utils/device_card_data.dart';
import 'package:inv_app/core/utils/timezone_utils.dart';
import 'package:inv_app/core/widgets/app_toast.dart';
import 'package:inv_app/l10n/app_localizations.dart';

class DeviceRealtimePage extends StatefulWidget {
  final String sn;
  final String type;
  final bool openRemoteSettings;

  const DeviceRealtimePage({
    super.key,
    required this.sn,
    required this.type,
    this.openRemoteSettings = false,
  });

  @override
  State<DeviceRealtimePage> createState() => _DeviceRealtimePageState();
}

class _DeviceRealtimePageState extends State<DeviceRealtimePage>
    with SingleTickerProviderStateMixin {
  Widget _buildRealtimeTab() {
    if (!_isModbusPanel) {
      return RealtimeDataTab(data: _latest, footer: _buildProtocolEntry());
    }
    final zh = Localizations.localeOf(context).languageCode == 'zh';
    final entry = SettingsCard(
      [
        SettingsValueRow(
          icon: Icons.insights_outlined,
          accent: AppColors.primary,
          title: zh ? '完整运行参数' : 'All parameters',
          onTap: () => setState(() => _showFullPanelReadings = true),
        ),
      ],
      margin: EdgeInsets.zero,
    );
    if (_showFullPanelReadings) {
      return RealtimeDataTab(
        data: _latest,
        header: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            TextButton.icon(
              onPressed: () => setState(() => _showFullPanelReadings = false),
              icon: const Icon(Icons.arrow_back_rounded, size: 17),
              label: Text(zh ? '返回运行概览' : 'Back to overview'),
            ),
            DeviceSettingsHeading(title: zh ? '完整运行参数' : 'All parameters'),
          ],
        ),
        footer: _buildProtocolEntry(),
        selectedCategory: _panelReadingCategory,
        onCategorySelected: (index) =>
            setState(() => _panelReadingCategory = index),
        readingsStatus: _latest == null
            ? (zh ? '等待设备上报' : 'Waiting for device data')
            : _cloudDataFresh
                ? (zh ? '云端实时读数' : 'Live cloud readings')
                : (zh ? '云端上次读数' : 'Last cloud readings'),
      );
    }
    return ListView(
      padding: EdgeInsets.fromLTRB(16.w, 0, 16.w, 24.h),
      children: [
        ModbusPanelOverview(
          telemetry: _panelOverviewTelemetry(),
          live: _cloudDataFresh,
        ),
        entry,
      ],
    );
  }

  /// 底部 Tab 栏控制器（4 Tab：实时数据 / 能量统计 / 远程设置 / 设备健康）
  late final TabController _tabController;

  /// 扁平 realtime map（_fetchDeviceDetail 的 realtime_data 展平结果，
  /// 供 derived_health_score / diag_work_time_total 等 derived 字段使用）
  final Map<String, dynamic> _realtimeData = {};

  /// 最新结构化遥测（RealtimeDataService / API realtime_data 解析结果）
  InverterRealtime? _latest;

  bool _online = false;
  bool _cached = false;
  bool _loading = true;
  String? _error;
  double? _recordedTotalPV;
  bool _statisticsFetching = false;
  String _timezone = TimezoneUtils.defaultTimezone;
  StreamSubscription? _realtimeSub;
  bool _hasMqttData = false;
  bool _apiUnavailable = false;
  bool _isLocalMode = false;
  bool _isModbusPanel = false;
  String? _bluetoothDeviceModel;
  bool _modelBindingMismatch = false;
  bool _showFullPanelReadings = false;
  int _panelReadingCategory = 0;
  BleDeviceSession? _panelSession;

  BleDeviceSession? _readyPanel() => getIt.isRegistered<BleDeviceManager>()
      ? getIt<BleDeviceManager>().readyPanelFor(widget.sn)
      : null;

  /// 遥测数据时间戳（用于滞后提示；null 表示未知）
  DateTime? _dataUpdatedAt;

  /// 周期性刷新滞后状态：设备离线后数据不再更新，
  /// 需要定时器驱动 UI 进入"数据滞后"态
  Timer? _staleRefreshTimer;

  /// 超过该时长未更新的遥测数据视为滞后
  static const Duration _staleThreshold = Duration(minutes: 5);
  bool get _cloudDataFresh {
    final time = _dataUpdatedAt;
    return !_cached && (_online || _isLocalMode) &&
        time != null &&
        !time.isAfter(DateTime.now().add(const Duration(minutes: 1))) &&
        DateTime.now().difference(time) <= _staleThreshold;
  }

  @override
  void initState() {
    super.initState();
    _tabController = TabController(
      length: 4,
      vsync: this,
      initialIndex: widget.openRemoteSettings ? 2 : 0,
    );
    _panelSession = widget.openRemoteSettings ? null : _readyPanel();
    if (_panelSession != null) return;
    // 初始化本地模式（异步），完成后再决定是否调用云端 API
    _initLocalMode().then((_) {
      if (!mounted) return;
      if (!_isLocalMode) {
        _subscribeMqttData();
        _fetchDeviceDetail();
        _fetchEnergyStatistics();
      } else {
        // 本地模式：等 DeviceBloc 推送数据，先显示加载态
        setState(() => _loading = true);
      }
    });
    // 每 30 秒刷新一次，保证数据停更后滞后提示能及时出现
    _staleRefreshTimer = Timer.periodic(const Duration(seconds: 30), (_) {
      if (mounted && _dataUpdatedAt != null) {
        setState(() {});
      }
      if (!_isLocalMode) _fetchEnergyStatistics();
    });
  }

  /// 检测本地模式并启动 bloc 本地轮询（含逆变器连接监控）
  Future<void> _initLocalMode() async {
    try {
      final modeService = getIt<ConnectionModeService>();
      await modeService.init();
      if (modeService.isLocal && mounted) {
        setState(() => _isLocalMode = true);
        // 启动 bloc 本地轮询：每 3 秒拉取逆变器实时数据并喂给连接监控
        context.read<DeviceBloc>().add(
              const DeviceStartLocalPoll(deviceIP: '192.168.4.1'),
            );
      }
    } catch (_) {
      // ConnectionModeService 不可用时忽略
    }
  }

  Future<void> _fetchEnergyStatistics() async {
    if (_statisticsFetching || _isLocalMode) return;
    _statisticsFetching = true;
    try {
      final res = await getIt<Dio>()
          .get('/devices/by-sn/${Uri.encodeComponent(widget.sn)}/statistics')
          .timeout(const Duration(seconds: 10));
      final data = unwrapApiResponse<Map<String, dynamic>>(
        res.data,
        validate: (value) => value is Map<String, dynamic>,
        expected: 'an object',
      );
      final total = deviceNumber(data['total_energy']);
      if (mounted && total != null && total >= 0) {
        setState(() => _recordedTotalPV = total);
      }
    } catch (_) {
      // Realtime measurements remain usable if aggregate statistics are unavailable.
    } finally {
      _statisticsFetching = false;
    }
  }

  @override
  void dispose() {
    _tabController.dispose();
    // 本地模式下停止 bloc 本地轮询和连接监控
    if (_isLocalMode) {
      try {
        // 使用全局 bloc 访问，避免 context 已失效
        final bloc =
            getIt.isRegistered<DeviceBloc>() ? getIt<DeviceBloc>() : null;
        bloc?.add(const DeviceStopLocalPoll());
      } catch (_) {}
    }
    _realtimeSub?.cancel();
    _staleRefreshTimer?.cancel();
    if (_panelSession == null && !_isLocalMode) {
      try {
        getIt<RealtimeDataService>().stopPolling(widget.sn);
      } catch (_) {}
    }
    super.dispose();
  }

  Future<void> _fetchDeviceDetail() async {
    try {
      final dio = getIt<Dio>();
      if (kDebugMode) {
        debugPrint(
          '[DeviceRealtimePage] Fetching device detail for ${widget.sn}',
        );
      }
      // API 路径: /devices/by-sn/:sn
      final res = await dio
          .get('/devices/by-sn/${widget.sn}')
          .timeout(const Duration(seconds: 10));
      if (kDebugMode) {
        debugPrint(
          '[DeviceRealtimePage] API response status: ${res.statusCode}',
        );
      }
      if (res.statusCode == 200 && mounted) {
        final data = unwrapApiResponse<Map<String, dynamic>>(
          res.data,
          validate: (value) {
            if (kDebugMode) {
              debugPrint(
                '[DeviceRealtimePage] Validating data type: ${value.runtimeType}, isMap: ${value is Map<String, dynamic>}',
              );
            }
            return value is Map<String, dynamic>;
          },
          expected: 'an object',
        );
        if (kDebugMode) {
          debugPrint(
            '[DeviceRealtimePage] API data keys: ${data.keys.toList()}',
          );
          debugPrint(
            '[DeviceRealtimePage] has realtime_data: ${data.containsKey('realtime_data')}, value: ${data['realtime_data'] != null}',
          );
          debugPrint(
            '[DeviceRealtimePage] has online_status: ${data.containsKey('online_status')}, value: ${data['online_status']}',
          );
        }

        // 解析 realtime_data
        final realtimeRaw =
            data['realtime_data'] as Map<String, dynamic>? ?? {};
        if (kDebugMode) {
          debugPrint(
            '[DeviceRealtimePage] realtimeRaw keys: ${realtimeRaw.keys.toList()}',
          );
        }
        final flatData = normalizeRealtimePayload(realtimeRaw);

        // 尝试将 realtime_data 解析为结构化遥测
        final structured = InverterRealtime.fromJson({
          ...realtimeRaw,
          if (data['diagnostics'] is Map) 'diagnostics': data['diagnostics'],
          'device_sn': widget.sn,
          'updated_at': realtimeRaw['updated_at'] ?? data['data_time'],
        });
        final hasSection = structured.ac != null ||
            structured.pv != null ||
            structured.battery != null ||
            structured.sysStatus != null ||
            structured.energy != null ||
            structured.bmsSummary != null;

        if (kDebugMode) {
          debugPrint(
            '[DeviceRealtimePage] structured: ac=${structured.ac != null}, pv=${structured.pv != null}, batt=${structured.battery != null}, sys=${structured.sysStatus != null}, energy=${structured.energy != null}',
          );
          if (structured.ac != null) {
            debugPrint(
              '[DeviceRealtimePage] ac: voltage=${structured.ac!.voltage}, power=${structured.ac!.power}, current=${structured.ac!.current}',
            );
          }
          if (structured.pv != null) {
            debugPrint(
              '[DeviceRealtimePage] pv: power=${structured.pv!.pvPower}, pv1V=${structured.pv!.pvVoltage}',
            );
          }
          if (structured.battery != null) {
            debugPrint(
              '[DeviceRealtimePage] batt: soc=${structured.battery!.soc}, voltage=${structured.battery!.voltage}, power=${structured.battery!.power}',
            );
          }
          if (structured.energy != null) {
            debugPrint(
              '[DeviceRealtimePage] energy: dailyPv=${structured.energy!.dailyPV}, dailyCharge=${structured.energy!.dailyCharge}, dailyLoad=${structured.energy!.dailyLoad}',
            );
          }
          debugPrint(
            '[DeviceRealtimePage] hasSection=$hasSection, flatData keys: ${flatData.keys.toList()}',
          );
        }

        setState(() {
          if (hasSection &&
              canReplaceTelemetry(_latest?.updatedAt, structured.updatedAt)) {
            _realtimeData
              ..clear()
              ..addAll(flatData);
            _latest = structured;
            _cached = false;
            _dataUpdatedAt = structured.updatedAt;
          }
          if (canReplaceTelemetry(_latest?.updatedAt, structured.updatedAt)) {
            _online = deviceCloudOnline(data);
          }
          final device = data['device'];
          if (device is Map) {
            const models = {'PWR2KH12H1', '2KU', '3KU', '6KU', '12KU'};
            String canonicalModel(String value) {
              final code=value.trim().toUpperCase();
              return code=='PWR2KH12H1' ? '2KU' : code;
            }
            final firmware = device['firmware_esp'];
            final reported = device['reported_model'];
            final assigned = device['model'];
            _bluetoothDeviceModel = reported is String &&
                    CsergyAssets.inverterThumbnailForModel(reported) != null
                ? reported
                : assigned is String
                    ? assigned
                    : null;
            _modelBindingMismatch = reported is String &&
                reported.isNotEmpty &&
                assigned is String &&
                assigned.isNotEmpty &&
                canonicalModel(reported) != canonicalModel(assigned);
            _isModbusPanel = models.contains(device['reported_model']) ||
                models.contains(device['model']) ||
                (firmware is String && firmware.contains('-modbus-full'));
            _timezone = device['timezone'] as String? ?? _timezone;
          }
          _loading = false;
          _error = null;
          _apiUnavailable = false;
          if (kDebugMode) {
            debugPrint(
              '[DeviceRealtimePage] setState complete: _loading=$_loading, _error=$_error, _online=$_online',
            );
          }
        });
      }
    } catch (e, stackTrace) {
      if (kDebugMode) {
        debugPrint('[DeviceRealtimePage] _fetchDeviceDetail failed: $e');
        debugPrint('[DeviceRealtimePage] Stack trace: $stackTrace');
      }
      if (mounted) {
        setState(() {
          _apiUnavailable = true;
          _loading = false;
          _error = _hasMqttData
              ? null
              : AppLocalizations.of(context)!.str('realtime_load_failed');
        });
      }
    }
  }

  /// 订阅实时数据流，通过 API 轮询获取实时数据
  void _subscribeMqttData() {
    try {
      final realtimeService = getIt<RealtimeDataService>();
      // 页面打开时先读取已缓存的实时数据（避免数据未变化导致流不触发）
      final cached = realtimeService.getLatestData(widget.sn);
      if (cached != null && mounted) {
        setState(() {
          _latest = cached;
          _cached = true;
          final newMqttData = _inverterToFlatMap(cached);
          _realtimeData
            ..clear()
            ..addAll(newMqttData);
          _hasMqttData = true;
          if (cached.updatedAt != null) {
            _dataUpdatedAt = cached.updatedAt;
          }
          if (cached.onlineStatus != null) {
            _online = cached.onlineStatus!.online;
          }
          if (_loading) {
            _loading = false;
            _error = null;
          }
        });
      }
      realtimeService.startPolling(widget.sn);
      _realtimeSub = realtimeService.realtimeDataStream
          .where((rt) => rt.deviceSN == widget.sn)
          .listen((rt) {
        if (mounted &&
            !_isLocalMode &&
            canReplaceTelemetry(_latest?.updatedAt, rt.updatedAt)) {
          setState(() {
            _latest = rt;
            _cached = false;
            final newMqttData = _inverterToFlatMap(rt);
            _realtimeData
              ..clear()
              ..addAll(newMqttData);
            _hasMqttData = true;
            if (rt.updatedAt != null) {
              _dataUpdatedAt = rt.updatedAt;
            }
            if (_apiUnavailable) {
              _error = null;
            }
            if (rt.onlineStatus != null) {
              _online = rt.onlineStatus!.online;
            }
            // 首次收到 MQTT 数据时取消 loading 状态
            if (_loading) {
              _loading = false;
              _error = null;
            }
          });
        }
      });
    } catch (_) {
      // MQTT 服务不可用时忽略
    }
  }

  /// 将 InverterRealtime 转为与云端 API 一致的扁平 Map（V2.1 键，
  /// 与服务端 normalizeRealtimeData 展平后的顶层键一致），
  /// 保留当前快照的 derived 字段，不沿用上一快照的缺失字段。
  Map<String, dynamic> _inverterToFlatMap(InverterRealtime rt) {
    if (rt.telemetryFields.isNotEmpty) {
      return normalizeRealtimePayload(rt.telemetryFields);
    }
    final map = <String, dynamic>{};
    // AC
    if (rt.ac != null) {
      map['ac_output_voltage'] = rt.ac!.voltage;
      map['output_current'] = rt.ac!.current;
      map['output_power'] = rt.ac!.power;
      map['ac_output_frequency'] = rt.ac!.frequency;
      map['output_apparent_power'] = rt.ac!.apparentPower;
    }
    // Battery
    if (rt.battery != null) {
      map['battery_soc'] = rt.battery!.soc;
      map['battery_soh'] = rt.battery!.soh;
      map['battery_voltage'] = rt.battery!.voltage;
      map['battery_current'] = rt.battery!.current;
      map['battery_power'] = rt.battery!.power;
      map['battery_charge_power'] = rt.battery!.chargePower;
      map['battery_discharge_power'] = rt.battery!.dischargePower;
    }
    // PV
    if (rt.pv != null) {
      map['pv1_voltage'] = rt.pv!.pvVoltage;
      map['pv1_current'] = rt.pv!.pvCurrent;
      map['pv_total_power'] = rt.pv!.pvPower;
      map['mppt_state'] = rt.pv!.mpptState;
    }
    // System Status
    if (rt.sysStatus != null) {
      map['work_state'] = rt.sysStatus!.state;
      map['fault_code'] = rt.sysStatus!.faultCode;
      map['alarm_code'] = rt.sysStatus!.alarmCode;
      map['inverter_temperature'] = rt.sysStatus!.tempInv;
      map['boost_temperature'] = rt.sysStatus!.boostTemp;
      map['transformer_temperature'] = rt.sysStatus!.transformerTemp;
      map['pv_temperature'] = rt.sysStatus!.pvTemp;
      map['dc_bus_voltage'] = rt.sysStatus!.dcBusVoltage;
      map['load_percent'] = rt.sysStatus!.loadPercent;
    }
    // Fan（V2.1 双风扇）
    if (rt.fan != null) {
      map['mppt_fan_speed'] = rt.fan!.mpptSpeed;
      map['inv_fan_speed'] = rt.fan!.invSpeed;
    }
    // Diag（V2.1 诊断量）
    map['work_time_total'] = rt.workTimeTotalSec;
    // Energy
    if (rt.energy != null) {
      map['daily_pv_energy'] = rt.energy!.dailyPV;
      map['total_pv_energy'] = rt.energy!.totalPV;
      map['daily_charge_energy'] = rt.energy!.dailyCharge;
      map['total_charge_energy'] = rt.energy!.totalCharge;
      map['daily_discharge_energy'] = rt.energy!.dailyDischarge;
      map['total_discharge_energy'] = rt.energy!.totalDischarge;
      map['daily_load_energy'] = rt.energy!.dailyLoad;
      map['output_energy_daily'] = rt.energy!.dailyLoad;
      map['total_load_energy'] = rt.energy!.totalLoad;
      map['output_energy_total'] = rt.energy!.totalLoad;
      // V2 能量分项
      map['gen_energy_daily'] = rt.energy!.dailyGenEnergy;
      map['gen_energy_total'] = rt.energy!.totalGenEnergy;
      map['ac_charge_energy_daily'] = rt.energy!.dailyAcChargeEnergy;
      map['ac_charge_energy_total'] = rt.energy!.totalAcChargeEnergy;
      map['ac_bypass_energy_daily'] = rt.energy!.dailyAcBypassEnergy;
      map['ac_bypass_energy_total'] = rt.energy!.totalAcBypassEnergy;
    }
    // Cells
    if (rt.cells != null && rt.cells!.voltages.isNotEmpty) {
      map['cell_count'] = rt.cells!.cellCount;
    }
    // Device Info
    if (rt.deviceInfo != null) {
      map['model'] = rt.deviceInfo!.model;
    }
    if (rt.loadPower != 0) {
      map['load_power'] = rt.loadPower;
    }
    return map;
  }

  Map<String, dynamic> _panelOverviewTelemetry() {
    Object? value(String key) => _realtimeData[key];
    return {
      'pv': {
        'pv_voltage': value('pv1_voltage'),
        'pv_current': value('pv1_current'),
        'pv2_voltage': value('pv2_voltage'),
        'pv2_current': value('pv2_current'),
        'pv_power': value('pv_total_power'),
      },
      'battery': {
        'soc': value('battery_soc'),
        'voltage': value('battery_voltage'),
        'current': value('battery_current'),
        'power': value('battery_power'),
        'charge_state': _latest?.battery?.chargeState,
      },
      'ac': {
        'voltage': value('ac_output_voltage'),
        'current': value('output_current'),
        'power': value('output_power'),
        'frequency': value('ac_output_frequency'),
        'load_percent': value('load_percent'),
        'grid_voltage': value('grid_voltage'),
        'input_power': value('ac_input_power'),
      },
      'energy': {
        'daily_pv': value('daily_pv_energy'),
        'total_pv': value('total_pv_energy'),
      },
      'sys_status': {
        'state': value('work_state'),
        'fault_code': value('fault_code'),
        'temp_inv': value('inverter_temperature'),
      },
    };
  }

  @override
  Widget build(BuildContext context) {
    final panel = _panelSession;
    if (panel != null) return ModbusPanelPage(session: panel);
    final readyPanel = _readyPanel();
    final l10n = AppLocalizations.of(context)!;
    return BlocListener<DeviceBloc, DeviceState>(
      listener: (context, state) {
        if (state is DeviceLocalDisconnected) {
          // 逆变器无响应，已自动断开设备热点并切回家用 WiFi
          final l10n = AppLocalizations.of(context)!;
          AppToast.show(
            context,
            l10n.inverterNoResponse,
            type: ToastType.error,
          );
          context.pop();
        }
        // 本地直连模式：接收 DeviceBloc 的本地实时数据
        if (_isLocalMode &&
            state is DeviceDetailLoaded &&
            state.realtimeData != null &&
            (state.realtimeData!.deviceSN.isEmpty ||
                state.realtimeData!.deviceSN == widget.sn)) {
          final rt = state.realtimeData!;
          setState(() {
            _latest = rt;
            _cached = false;
            final newMqttData = _inverterToFlatMap(rt);
            _realtimeData
              ..clear()
              ..addAll(newMqttData);
            _hasMqttData = true;
            _apiUnavailable = false;
            _error = null;
            _loading = false;
            if (rt.updatedAt != null) {
              _dataUpdatedAt = rt.updatedAt;
            }
            if (rt.onlineStatus != null) {
              _online = rt.onlineStatus!.online;
            }
          });
        }
      },
      child: Scaffold(
        backgroundColor: AppColor.background(context),
        appBar: AppBar(
          title: Text(
            l10n.deviceDetail,
            style: TextStyle(fontWeight: FontWeight.w600, fontSize: 17.sp),
          ),
          centerTitle: true,
          elevation: 0,
          scrolledUnderElevation: 0.5,
          backgroundColor: AppColor.surfaceContainer(context),
          foregroundColor: AppColor.textPrimary(context),
          actions: [
            if (readyPanel != null || _isModbusPanel)
              IconButton(
                icon: Icon(
                  readyPanel != null
                      ? Icons.bluetooth_connected
                      : Icons.bluetooth,
                ),
                tooltip: Localizations.localeOf(context).languageCode == 'zh'
                    ? '蓝牙设置'
                    : 'Bluetooth settings',
                onPressed: () => _openPanelBluetooth(readyPanel),
              ),
            if (!_isLocalMode)
              IconButton(
                icon: const Icon(Icons.history_rounded),
                tooltip: AppLocalizations.of(context)!.str('telemetry_history'),
                onPressed: () => context.push(
                  '/device/${widget.sn}/history?tz=${Uri.encodeComponent(_timezone)}',
                ),
              ),
            if (!_isLocalMode)
              IconButton(
                icon: const Icon(Icons.battery_charging_full_rounded),
                tooltip: AppLocalizations.of(context)!.str('storage_title'),
                onPressed: () => context.push(
                  '/device/${Uri.encodeComponent(widget.sn)}/storage?tz=${Uri.encodeComponent(_timezone)}',
                ),
              ),
            // 云端调试入口（区别于局域网直连的本地模式）
            IconButton(
              icon: const Icon(Icons.bug_report_outlined),
              tooltip: AppLocalizations.of(context)!.str('device_debug'),
              onPressed: () => context.push('/device/${widget.sn}/debug'),
            ),
            IconButton(
              icon: const Icon(Icons.refresh_rounded),
              onPressed: () {
                setState(() => _loading = true);
                _fetchDeviceDetail();
              },
            ),
          ],
        ),
        body: _loading
            ? const PageSkeleton(cardCount: 4)
            : _error != null
                ? _buildError()
                : _buildContent(),
      ),
    );
  }

  Widget _buildError() {
    final l10n = AppLocalizations.of(context)!;
    // 小烁离线动作插画：设备详情加载失败/断网态（美术路由 C4/offline）
    return XiaoshuoStatePanel(
      asset: CsergyAssets.xiaoshuoOffline,
      title: _error!,
      message: l10n.loadFailed,
      size: 176,
      action: OutlinedButton(
        onPressed: () {
          setState(() {
            _loading = true;
            _error = null;
          });
          _fetchDeviceDetail();
        },
        child: Text(l10n.retry),
      ),
    );
  }

  /// 内容区：横幅区（顶部）+ TabBarView（4 Tab）+ 底部品牌 Tab 栏
  Future<void> _openPanelBluetooth(BleDeviceSession? session) async {
    if (session != null) {
      await Navigator.of(context).push<void>(
        MaterialPageRoute(
          builder: (_) =>
              ModbusPanelPage(session: session, startInSettings: true),
        ),
      );
      if (mounted) setState(() {});
      return;
    }
    final zh = Localizations.localeOf(context).languageCode == 'zh';
    final proceed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(zh ? '蓝牙设置' : 'Bluetooth settings'),
        content: Text(
          zh
              ? '请在面板打开「手机连接」，然后选择序列号 ${widget.sn}。'
              : 'Open Phone connection on the panel, then select ${widget.sn}.',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(dialogContext),
            child: Text(zh ? '取消' : 'Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(dialogContext, true),
            child: Text(zh ? '查找设备' : 'Find device'),
          ),
        ],
      ),
    );
    if (mounted && proceed == true) {
      await context.pushNamed(
        'offlineModeSettings',
        queryParameters: {
          'sn': widget.sn,
          if (_bluetoothDeviceModel case final String model) 'model': model,
        },
      );
      if (mounted) setState(() {});
    }
  }

  Widget _buildContent() {
    return Column(
      children: [
        if (!_isLocalMode)
          Align(
            alignment: Alignment.centerRight,
            child: Wrap(
              alignment: WrapAlignment.end,
              children: [
                TextButton.icon(
                  icon: const Icon(Icons.event_repeat_outlined),
                  label: Text(AppLocalizations.of(context)!.str('control_tab_energy_plan')),
                  onPressed: () => context.pushNamed(
                    'deviceControl',
                    pathParameters: {'sn': widget.sn},
                    queryParameters: {'tab': 'energy'},
                  ),
                ),
                if (!_isModbusPanel)
                  TextButton.icon(
                    key: const ValueKey('device-detail-history'),
                    icon: const Icon(Icons.history_rounded),
                    label: Text(AppLocalizations.of(context)!.str('telemetry_history')),
                    onPressed: () => context.push(
                      '/device/${Uri.encodeComponent(widget.sn)}/history?tz=${Uri.encodeComponent(_timezone)}',
                    ),
                  ),
              ],
            ),
          ),
        // ── 横幅区（位于 TabBarView 上方）──
        if (_apiUnavailable && _hasMqttData)
          Padding(
            padding: EdgeInsets.fromLTRB(16.w, 12.h, 16.w, 0),
            child: _buildMqttFallbackBanner(),
          ),
        // 数据滞后提示：设备离线时陈旧数据不再被误当实时值
        Padding(
          padding: EdgeInsets.fromLTRB(16.w, 12.h, 16.w, 0),
          child: _buildStaleDataBanner(),
        ),
        // ── TabBarView ──
        Expanded(
          child: TabBarView(
            controller: _tabController,
            children: [
              _buildRealtimeTab(),
              EnergyStatsTab(data: _latest, recordedTotalPV: _recordedTotalPV),
              RemoteSettingsTab(
                sn: widget.sn,
                modelBindingMismatch: _isModbusPanel && _modelBindingMismatch,
                cloudOnline: _isModbusPanel || widget.openRemoteSettings
                    ? _online
                    : null,
              ),
              DeviceHealthTab(
                data: _latest,
                flat: _realtimeData,
                online: _online,
              ),
            ],
          ),
        ),
        // 设备详情页签。
        _buildBottomTabBar(),
      ],
    );
  }

  /// 设备页签用浅色背景突出当前选择。
  Widget _buildBottomTabBar() {
    final l10n = AppLocalizations.of(context)!;
    final tabs = [
      (Icons.assessment_outlined, l10n.str('realtime_data')),
      (Icons.insights_outlined, l10n.str('energy_stats')),
      (Icons.tune_rounded, l10n.str('remote_settings')),
      (Icons.health_and_safety_outlined, l10n.str('health_title')),
    ];

    return AnimatedBuilder(
      animation: _tabController,
      builder: (context, _) => DeviceSectionNavigation(
        tabs: tabs,
        selectedIndex:
            _tabController.animation?.value.round() ?? _tabController.index,
        onSelected: _tabController.animateTo,
      ),
    );
  }

  /// 数据滞后提示：遥测时间戳超过阈值时展示，
  /// 避免设备离线时用户把陈旧功率/SOC 等数值当实时值
  Widget _buildStaleDataBanner() {
    final zh = Localizations.localeOf(context).languageCode == 'zh';
    final diagnostics = _latest?.telemetryFields['diagnostics'];
    final state = diagnostics is Map ? diagnostics['state'] : null;
    final fault = switch (state) {
      'inverter_fault' => zh ? '逆变器通信异常' : 'Inverter communication error',
      'bms_fault' => zh ? 'BMS 通信异常' : 'BMS communication error',
      _ => null,
    };
    final cached = _cached || !_cloudDataFresh || state == 'stale' || state == 'offline';
    final source = _isLocalMode
        ? (zh ? '本地 Wi-Fi 直连' : 'Local Wi-Fi')
        : cached
            ? (zh ? '离线缓存' : 'Cached data')
            : (zh ? '云端实时连接' : 'Live cloud connection');
    final dataStatus = fault ?? (_dataUpdatedAt == null
        ? (zh ? '等待有效采样时间' : 'Waiting for a dated sample')
        : cached
            ? (zh ? '上次采样，数据可能已过期' : 'Last sample, readings may be stale')
            : (zh ? '实时数据' : 'Live data'));
    return Padding(
      padding: const EdgeInsets.only(bottom: 12),
      child: DeviceConnectionCard(
        icon: fault != null ? Icons.error_outline :
            cached ? Icons.history : _isLocalMode ? Icons.wifi : Icons.cloud_outlined,
        connection: source,
        connected: !cached && fault == null,
        dataStatus: dataStatus,
        sampleTime: _dataUpdatedAt,
        statusColor: fault != null ? AppColors.error :
            cached ? AppColors.warning : AppColors.success,
      ),
    );
  }

  Widget _buildMqttFallbackBanner() {
    final l10n = AppLocalizations.of(context)!;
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
          Icon(Icons.cloud_off_outlined, size: 18.w, color: AppColors.warning),
          SizedBox(width: 8.w),
          Expanded(
            child: Text(
              l10n.str('realtime_mqtt_fallback'),
              style: TextStyle(fontSize: 12.sp, color: AppColors.warning),
            ),
          ),
          TextButton(
            onPressed: _fetchDeviceDetail,
            child: Text(l10n.retry),
          ),
        ],
      ),
    );
  }

  /// 协议遥测入口（push /device/:sn/protocol）
  Widget _buildProtocolEntry() {
    return GestureDetector(
      onTap: () => context.push('/device/${widget.sn}/protocol'),
      child: Container(
        padding: EdgeInsets.symmetric(horizontal: 16.w, vertical: 14.h),
        decoration: AppColor.card(context),
        child: Row(
          children: [
            Container(
              padding: EdgeInsets.all(8.w),
              decoration: BoxDecoration(
                color: AppColors.blue.withValues(alpha: 0.1),
                borderRadius: BorderRadius.circular(10.r),
              ),
              child: Icon(
                Icons.monitor_heart_outlined,
                size: 20.sp,
                color: AppColors.blue,
              ),
            ),
            SizedBox(width: 12.w),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    AppLocalizations.of(context)!.protocolTelemetryTitle,
                    style: TextStyle(
                      fontSize: 14.sp,
                      fontWeight: FontWeight.w600,
                      color: AppColor.textPrimary(context),
                    ),
                  ),
                  SizedBox(height: 2.h),
                  Text(
                    AppLocalizations.of(context)!.protocolTelemetryDesc,
                    style: TextStyle(
                      fontSize: 12.sp,
                      color: AppColor.textHint(context),
                    ),
                  ),
                ],
              ),
            ),
            Icon(
              Icons.chevron_right_rounded,
              size: 20.sp,
              color: AppColor.textHint(context),
            ),
          ],
        ),
      ),
    );
  }
}
