part of 'device_control_page.dart';

// This extension and the owning State share the same library.
// ignore_for_file: invalid_use_of_protected_member

extension _DeviceEnergyPlan on _DeviceControlPageState {
  bool get _canEditEnergyPlan => _scheduleEditable && !_savingSchedule;

  Widget _buildEnergyScheduleTab() {
    final l10n = AppLocalizations.of(context)!;
    final pause = _controlOverrides
        .whereType<Map<String, dynamic>>()
        .where(
          (item) =>
              item['domain'] == 'schedule' &&
              item['value'] is Map &&
              item['value']['paused'] == true,
        )
        .firstOrNull;
    final next = _nextScheduleAction;
    final nextAt = DateTime.tryParse('${next?['at']}');
    final pausedUntil = DateTime.tryParse('${pause?['expires_at']}');
    final pausedAtNext =
        nextAt != null && pausedUntil != null && pausedUntil.isAfter(nextAt);
    return StyledRefreshIndicator(
      onRefresh: () => _fetchAllData(showLoading: false),
      child: ListView(
        padding: EdgeInsets.all(16.w),
        children: [
          _buildOfflineWarning(),
          Card(
            child: Column(
              children: [
                SwitchListTile(
                  title: Text(l10n.str('control_schedule_list')),
                  subtitle: Text(
                    l10n.str(
                      'energy_plan_station_timezone',
                      {'zone': _energyScheduleTimezone},
                    ),
                  ),
                  value: _energyScheduleEnabled,
                  onChanged: _canEditEnergyPlan
                      ? (enabled) => _writeEnergySchedule(enabled: enabled)
                      : null,
                ),
                if (next != null &&
                    nextAt != null &&
                    nextAt.isAfter(DateTime.now()) &&
                    EnergyScheduleAction.fromCode(next['action']) != null)
                  ListTile(
                    leading: const Icon(Icons.schedule_outlined),
                    title: Text(l10n.str('energy_plan_next_action', {
                      'action': _scheduleActionTitle(l10n, next['action']),
                    }),),
                    subtitle: Text([
                      _scheduleLocalDateTime(next['at']),
                      l10n.str(next['armed'] != true
                          ? 'energy_plan_not_armed'
                          : !_pauseStatusKnown
                              ? 'energy_plan_pause_unknown'
                              : pausedAtNext
                                  ? 'energy_plan_skip_paused'
                                  : 'energy_plan_next_hint',),
                    ].join(' · '),),
                  ),
                if (!_pauseStatusKnown && _scheduleEditable && next == null)
                  ListTile(title: Text(l10n.str('energy_plan_pause_unknown'))),
                if (pause != null)
                  ListTile(
                    leading: const Icon(Icons.pause_circle_outline),
                    title: Text(
                      l10n.str('energy_plan_paused_until', {
                        'time': _scheduleLocalDateTime(pause['expires_at']),
                      }),
                    ),
                    trailing: TextButton(
                      onPressed: _canEditEnergyPlan
                          ? () => _pauseEnergySchedule(existing: pause)
                          : null,
                      child: Text(l10n.str('energy_plan_resume')),
                    ),
                  ),
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
                  child: Wrap(
                    spacing: 8,
                    children: [
                      OutlinedButton.icon(
                        onPressed: _canEditEnergyPlan
                            ? () => _showEnergyScheduleEditor()
                            : null,
                        icon: const Icon(Icons.add),
                        label: Text(l10n.str('control_add_schedule')),
                      ),
                      OutlinedButton(
                        key: const ValueKey('energy-plan-settings'),
                        onPressed: _canEditEnergyPlan
                            ? _showEnergyScheduleSettings
                            : null,
                        child: Text(l10n.str('energy_plan_settings')),
                      ),
                      if (_pauseStatusKnown && pause == null)
                        TextButton(
                          onPressed:
                              _canEditEnergyPlan && _energyScheduleEnabled
                                  ? _pauseEnergySchedule
                                  : null,
                          child: Text(l10n.str('energy_plan_pause_for_hour')),
                        ),
                    ],
                  ),
                ),
              ],
            ),
          ),
          if (_energySchedule.isEmpty)
            ListTile(title: Text(l10n.noData))
          else
            ..._energySchedule.map(_buildEnergyScheduleItem),
          const SizedBox(height: 12),
          _buildEnergyAdviceCard(),
          const SizedBox(height: 12),
          _buildEnergyScheduleRuns(),
        ],
      ),
    );
  }

  Widget _buildEnergyScheduleItem(Map<String, dynamic> period) {
    final l10n = AppLocalizations.of(context)!;
    final action = EnergyScheduleAction.fromCode(period['action']);
    final start = (period['start'] ?? period['start_time'] ?? '—').toString();
    final end = period['end'] ?? period['end_time'];
    final weekly = period['date'] == null
        ? _scheduleWeekdaySummary(context, period['days'])
        : '${period['date']}';
    final socField = action?.socField;
    final soc = socField == null ? null : period[socField];
    final maxCharge = period['max_charge_kw'];
    final lines = [
      end is String && end.isNotEmpty ? '$start – $end' : start,
      weekly,
      if (soc != null) l10n.str('energy_plan_$socField', {'value': '$soc'}),
      if (action == EnergyScheduleAction.acCharge && maxCharge is num)
        l10n.str('energy_plan_charge_cap', {'value': '$maxCharge'}),
      if (period['enabled'] == false) l10n.str('control_disabled'),
      if (action == null)
        l10n.str('energy_plan_legacy', {
          'value': '${period['mode'] ?? period['action'] ?? '—'}',
        }),
      if (action != null &&
          _scheduleCapabilities[action.code]?['available'] != true)
        l10n.str('energy_plan_unavailable'),
    ];
    return Card(
      child: ListTile(
        leading: const Icon(Icons.timer_outlined),
        title: Text(
          action == null
              ? l10n.str('energy_plan_legacy_title')
              : l10n.str('energy_plan_${action.code}'),
        ),
        subtitle: Text(lines.join(' · ')),
        trailing: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            IconButton(
              tooltip: l10n.str('control_edit_schedule'),
              onPressed: _canEditEnergyPlan
                  ? () => _showEnergyScheduleEditor(period)
                  : null,
              icon: const Icon(Icons.edit_outlined),
            ),
            IconButton(
              tooltip: l10n.str('energy_plan_delete'),
              onPressed: _canEditEnergyPlan
                  ? () => _writeEnergySchedule(
                        periods: removeSchedulePeriod(_energySchedule, period),
                      )
                  : null,
              icon: const Icon(Icons.delete_outline),
            ),
          ],
        ),
      ),
    );
  }

  Future<void> _showEnergyScheduleEditor([Map<String, dynamic>? period]) async {
    final baseRevision = _energyScheduleRevision;
    final l10n = AppLocalizations.of(context)!;
    await showDialog<void>(
      context: context,
      builder: (_) => DeviceScheduleDialog(
        title: l10n.str(
          period == null ? 'control_add_schedule' : 'control_edit_schedule',
        ),
        initialPeriod: period,
        stationTimezone: _energyScheduleTimezone,
        availableActions: {
          for (final entry in _scheduleCapabilities.entries)
            if (entry.value['available'] == true) entry.key,
        },
        onSave: (updated) {
          final periods = period == null
              ? [..._energySchedule, updated]
              : replaceSchedulePeriod(_energySchedule, period, updated);
          return _writeEnergySchedule(
            periods: periods,
            baseRevision: baseRevision,
          );
        },
      ),
    );
  }

  Future<bool> _writeEnergySchedule({
    List<Map<String, dynamic>>? periods,
    bool? enabled,
    Map<String, dynamic>? settings,
    int? baseRevision,
  }) async {
    if (!_canEditEnergyPlan || !mounted) return false;
    final l10n = AppLocalizations.of(context)!;
    if (baseRevision != null && baseRevision != _energyScheduleRevision) {
      AppToast.show(
        context,
        l10n.str('energy_plan_revision_conflict'),
        type: ToastType.error,
      );
      return false;
    }
    setState(() => _savingSchedule = true);
    try {
      final response = await getIt<Dio>().put(
        _energySchedulePath,
        data: {
          'timezone': _energyScheduleTimezone,
          'enabled': enabled ?? _energyScheduleEnabled,
          'periods': periods ?? _energySchedule,
          if (settings != null) 'settings': settings,
        },
        options: Options(headers: {'If-Match': '$_energyScheduleRevision'}),
      );
      final data = unwrapApiResponse<Map<String, dynamic>>(
        response.data,
        validate: isEnergySchedulePayload,
        expected: 'an updated schedule object',
      );
      if (!mounted) return false;
      setState(() => _acceptEnergySchedule(data));
      _fetchEnergyScheduleRuns();
      AppToast.show(
        context,
        l10n.str('energy_plan_saved'),
        type: ToastType.success,
      );
      return true;
    } catch (error) {
      if (!mounted) return false;
      final businessError = error is ApiBusinessException ? error : null;
      final httpError = error is DioException ? error.response : null;
      final responseBody = httpError?.data;
      final conflict = businessError?.code == 409 ||
          httpError?.statusCode == 409 ||
          businessError?.code == 412 ||
          httpError?.statusCode == 412;
      final serverMessage = businessError?.message ??
          (responseBody is Map ? responseBody['message'] : null);
      AppToast.show(
        context,
        conflict
            ? l10n.str('energy_plan_revision_conflict')
            : (serverMessage is String && serverMessage.isNotEmpty
                ? serverMessage
                : l10n.str('control_schedule_save_failed')),
        type: ToastType.error,
      );
      if (conflict) _fetchEnergySchedule();
      return false;
    } finally {
      if (mounted) setState(() => _savingSchedule = false);
    }
  }

  Future<void> _pauseEnergySchedule({Map<String, dynamic>? existing}) async {
    if (!_canEditEnergyPlan || !mounted) return;
    final l10n = AppLocalizations.of(context)!;
    final path =
        '/devices/by-sn/${Uri.encodeComponent(widget.deviceSN)}/control-overrides';
    setState(() => _savingSchedule = true);
    try {
      final dio = getIt<Dio>();
      final response = existing == null
          ? await dio.post(
              path,
              data: {
                'domain': 'schedule',
                'value': {'paused': true},
                'expires_at': DateTime.now()
                    .toUtc()
                    .add(const Duration(hours: 1))
                    .toIso8601String(),
              },
            )
          : await dio.delete('$path/${existing['id']}');
      final body = response.data;
      if (body is! Map || body['code'] != 0) {
        throw const FormatException('schedule pause unsuccessful');
      }
      await _fetchEnergySchedule();
      if (mounted) AppToast.show(context, l10n.str('energy_plan_saved'));
    } catch (_) {
      if (mounted) {
        AppToast.show(
          context,
          l10n.str('control_schedule_save_failed'),
          type: ToastType.error,
        );
      }
    } finally {
      if (mounted) setState(() => _savingSchedule = false);
    }
  }

  String _scheduleLocalDateTime(Object? timestamp) =>
      TimezoneUtils.formatLocalTime(
        timestamp?.toString(),
        timezone: _energyScheduleTimezone,
        format: 'MM-dd HH:mm',
      );

  Widget _buildEnergyScheduleRuns() {
    final l10n = AppLocalizations.of(context)!;
    final runs = _energyScheduleRuns;
    return Card(
      child: Column(
        children: [
          ListTile(
            title: Text(l10n.str('energy_plan_run_history')),
            subtitle: runs == null
                ? Text(l10n.str('energy_plan_history_unavailable'))
                : (runs.isEmpty ? Text(l10n.noData) : null),
          ),
          for (final run in runs?.take(10) ?? const <Map<String, dynamic>>[])
            ListTile(
              dense: true,
              title: Text(_scheduleActionTitle(l10n, run['action'])),
              subtitle: Text(
                [
                  _scheduleLocalDateTime(run['scheduled_at']),
                  if (run['reason'] is String && run['reason'] != '')
                    _energyPlanExplanation(l10n, run['reason']),
                  if (run['task_id'] is String && run['task_id'] != '')
                    '${run['task_id']}',
                ].join(' · '),
              ),
              trailing: Text(_energyPlanRunStatus(l10n, run['status'])),
            ),
        ],
      ),
    );
  }

  Future<void> _fetchEnergyAdvice() async {
    if (_loadingEnergyAdvice || !mounted) return;
    setState(() {
      _loadingEnergyAdvice = true;
      _failedEnergyAdvice = false;
      _energyAdvice = null;
    });
    try {
      final response = await getIt<Dio>().get('$_energySchedulePath/advice');
      final data = unwrapApiResponse<Map<String, dynamic>>(
        response.data,
        validate: (value) => value is Map<String, dynamic>,
        expected: 'an energy recommendation object',
      );
      if (mounted) setState(() => _energyAdvice = data);
    } catch (_) {
      if (mounted) setState(() => _failedEnergyAdvice = true);
    } finally {
      if (mounted) setState(() => _loadingEnergyAdvice = false);
    }
  }

  Widget _buildEnergyAdviceCard() {
    final l10n = AppLocalizations.of(context)!;
    final advice = _energyAdvice;
    final rawSuggestions = advice?['suggestions'];
    final suggestions = rawSuggestions is List
        ? rawSuggestions.whereType<Map<String, dynamic>>().toList()
        : const <Map<String, dynamic>>[];
    final rawMissing = advice?['missing_inputs'];
    final missing =
        rawMissing is List ? rawMissing.whereType<String>() : const <String>[];
    final rawNotes = advice?['notes'];
    final notes =
        rawNotes is List ? rawNotes.whereType<String>() : const <String>[];
    final readyAt = advice?['ready_at'];
    final readySoc = advice?['ready_soc_pct'];
    final estimate = advice?['estimated_saving'];
    final summaryKey = switch ((advice?['status'], _failedEnergyAdvice)) {
      (_, true) => 'energy_plan_advice_failed',
      ('limited', false) when missing.isNotEmpty =>
        'energy_plan_advice_limited',
      ('limited', false) => 'energy_plan_advice_no_plan',
      ('ready', false) => 'energy_plan_advice_ready',
      _ => 'energy_plan_advice_hint',
    };
    return Card(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          ListTile(
            leading: const Icon(Icons.wb_sunny_outlined),
            title: Text(l10n.str('energy_plan_advice')),
            subtitle: Text(l10n.str(summaryKey)),
          ),
          if (missing.isNotEmpty)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 16),
              child: Text(
                missing
                    .map((value) => _energyPlanExplanation(l10n, value))
                    .join(' · '),
              ),
            ),
          if (advice != null) ...[
            for (final item in [
              ('forecast_today_kwh', 'energy_forecast_today', 'kWh'),
              ('forecast_pv_kwh', 'energy_forecast_pv', 'kWh'),
              ('forecast_load_kwh', 'energy_forecast_load', 'kWh'),
              ('backup_hours', 'energy_backup_hours', 'h'),
              ('night_soc_pct', 'energy_night_soc', '%'),
            ])
              if (advice[item.$1] case final num amount when amount.isFinite)
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 2, 16, 4),
                  child: Text(l10n.str(item.$2, {
                    'value': '${amount.toStringAsFixed(1)} ${item.$3}',
                  }),),
                ),
            if (advice['month_saving'] is num &&
                advice['currency'] is String &&
                advice['month_sample_hours'] is num)
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 2, 16, 4),
                child: Text(l10n.str('energy_month_saving', {
                  'value':
                      '${advice['currency']} ${(advice['month_saving'] as num).toStringAsFixed(2)}',
                  'hours': '${advice['month_sample_hours']}',
                }),),
              ),
          ],
          if (readyAt is String && readySoc is num)
            ListTile(
              dense: true,
              leading: const Icon(Icons.battery_charging_full),
              title: Text(
                l10n.str('energy_plan_smart_charge_target', {
                  'time': _scheduleLocalDateTime(readyAt),
                  'soc': readySoc.toStringAsFixed(0),
                }),
              ),
            ),
          for (final note in notes)
            Padding(
              key: ValueKey('energy-plan-note-$note'),
              padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
              child: Text(_energyPlanExplanation(l10n, note)),
            ),
          if (estimate is num && advice?['currency'] is String)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 16),
              child: Text(
                l10n.str('energy_plan_estimated_saving', {
                  'value':
                      '${advice!['currency']} ${estimate.toStringAsFixed(2)}',
                }),
              ),
            ),
          for (final suggestion in suggestions)
            ListTile(
              dense: true,
              title: Text(_scheduleActionTitle(l10n, suggestion['action'])),
              subtitle: Text(
                [
                  '${_scheduleLocalDateTime(suggestion['start_at'])} – ${_scheduleLocalDateTime(suggestion['end_at'])}',
                  _energyPlanExplanation(l10n, suggestion['reason_code']),
                  if (suggestion['target_soc_pct'] != null)
                    l10n.str(
                      'energy_plan_target_soc_pct',
                      {'value': '${suggestion['target_soc_pct']}'},
                    ),
                  if (suggestion['reserve_soc_pct'] != null)
                    l10n.str(
                      'energy_plan_reserve_soc_pct',
                      {'value': '${suggestion['reserve_soc_pct']}'},
                    ),
                  if (suggestion['max_charge_kw'] is num)
                    l10n.str('energy_plan_charge_cap', {
                      'value': '${suggestion['max_charge_kw']}',
                    }),
                ].join(' · '),
              ),
            ),
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
            child: Wrap(
              spacing: 8,
              children: [
                OutlinedButton(
                  key: const ValueKey('energy-plan-get-advice'),
                  onPressed: _loadingEnergyAdvice ? null : _fetchEnergyAdvice,
                  child: Text(l10n.str('energy_plan_get_advice')),
                ),
                if (advice?['status'] == 'ready' && suggestions.isNotEmpty)
                  FilledButton(
                    onPressed: _canEditEnergyPlan && _energyScheduleEnabled
                        ? () => _applyEnergyAdvice(suggestions)
                        : null,
                    child: Text(l10n.str('energy_plan_apply_once')),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  Future<void> _applyEnergyAdvice(
    List<Map<String, dynamic>> suggestions,
  ) async {
    if (!mounted || !_canEditEnergyPlan) return;
    final l10n = AppLocalizations.of(context)!;
    final revision = _energyScheduleRevision;
    List<Map<String, dynamic>> datedPeriods;
    try {
      final now = DateTime.now();
      if (_energyAdvice?['timezone'] != _energyScheduleTimezone ||
          suggestions.any(
            (suggestion) => !(DateTime.tryParse('${suggestion['start_at']}')
                    ?.isAfter(now) ??
                false),
          )) {
        throw const FormatException('recommendation is stale');
      }
      datedPeriods = [
        for (final suggestion in suggestions)
          schedulePeriodFromAdvice(
            suggestion,
            timezone: _energyScheduleTimezone,
            id: const Uuid().v4(),
          ),
      ];
    } catch (_) {
      AppToast.show(
        context,
        l10n.str('energy_plan_advice_stale'),
        type: ToastType.error,
      );
      return;
    }
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(l10n.str('energy_plan_apply_once')),
        content: Text(l10n.str('energy_plan_apply_confirm')),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: Text(l10n.cancel),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: Text(l10n.save),
          ),
        ],
      ),
    );
    if (confirmed == true && mounted) {
      final saved = await _writeEnergySchedule(
        periods: [..._energySchedule, ...datedPeriods],
        baseRevision: revision,
      );
      if (saved && mounted) setState(() => _energyAdvice = null);
    }
  }

  Future<void> _showEnergyScheduleSettings() async {
    final baseRevision = _energyScheduleRevision;
    await showDialog<void>(
      context: context,
      builder: (_) => _EnergyPlanSettingsDialog(
        settings: _scheduleSettings,
        onSave: (settings) async {
          final saved = await _writeEnergySchedule(
            settings: settings,
            baseRevision: baseRevision,
          );
          if (saved && mounted) setState(() => _energyAdvice = null);
          return saved;
        },
      ),
    );
  }
}

String _scheduleActionTitle(AppLocalizations l10n, Object? code) =>
    EnergyScheduleAction.fromCode(code) == null
        ? l10n.str('energy_plan_legacy_title')
        : l10n.str('energy_plan_$code');

String _energyPlanRunStatus(AppLocalizations l10n, Object? code) {
  const statuses = {
    'pending',
    'sent',
    'applied',
    'skipped',
    'failed',
    'unknown',
  };
  return l10n
      .str('energy_plan_status_${statuses.contains(code) ? code : 'unknown'}');
}

String _energyPlanExplanation(AppLocalizations l10n, Object? code) {
  const codes = {
    'unsupported',
    'offline',
    'paused',
    'permission_changed',
    'expired',
    'device_rejected',
    'missed',
    'conflicts_with_backup',
    'parallel',
    'precondition',
    'plan_changed',
    'delivery_unconfirmed',
    'validation_failed',
    'audit_unavailable',
    'station_location',
    'station_timezone',
    'hourly_solar_forecast',
    'pv_capacity',
    'current_soc',
    'backup_reserve',
    'battery_capacity',
    'load_history',
    'confirmed_tariff',
    'low_tariff_before_peak',
    'peak_tariff_use_battery',
    'scheduled_load_top_up',
    'smart_charge_settings',
    'ready_by_target',
    'forecast_covers_need',
    'charge_window_insufficient',
    'planned_discharge_not_covered',
    'conflicting_charge_window',
  };
  return codes.contains(code)
      ? l10n.str('energy_plan_reason_$code')
      : '${code ?? '—'}';
}

String _scheduleWeekdaySummary(BuildContext context, Object? rawDays) {
  final l10n = AppLocalizations.of(context)!;
  final days = scheduleWeekdays(rawDays);
  if (days.length == 7) return l10n.str('energy_plan_every_day');
  final labels = l10n.str('energy_plan_weekdays').split('|');
  return days.map((day) => labels[day - 1]).join(' · ');
}

typedef SaveDeviceSchedule = FutureOr<bool> Function(
  Map<String, dynamic> period,
);

class DeviceScheduleDialog extends StatefulWidget {
  const DeviceScheduleDialog({
    super.key,
    required this.title,
    required this.onSave,
    this.initialPeriod,
    this.availableActions = const {},
    this.stationTimezone = 'Asia/Shanghai',
  });

  final String title;
  final Map<String, dynamic>? initialPeriod;
  final Set<String> availableActions;
  final String stationTimezone;
  final SaveDeviceSchedule onSave;

  @override
  State<DeviceScheduleDialog> createState() => _DeviceScheduleDialogState();
}

class _DeviceScheduleDialogState extends State<DeviceScheduleDialog> {
  final _form = GlobalKey<FormState>();
  late final TextEditingController _start;
  late final TextEditingController _end;
  late final TextEditingController _soc;
  late final TextEditingController _power;
  late final Set<int> _days;
  EnergyScheduleAction? _action;
  String? _date;
  bool _enabled = true;
  bool _confirmOff = false;
  bool _submitting = false;

  @override
  void initState() {
    super.initState();
    final period = widget.initialPeriod;
    _action = EnergyScheduleAction.fromCode(period?['action']);
    _start = TextEditingController(
      text: (period?['start'] ?? period?['start_time'] ?? '00:00').toString(),
    );
    _end = TextEditingController(
      text: (period?['end'] ?? period?['end_time'] ?? '06:00').toString(),
    );
    _soc = TextEditingController(
      text: period?[_action?.socField]?.toString() ?? '',
    );
    _power = TextEditingController(text: period?['max_charge_kw']?.toString());
    _days = scheduleWeekdays(period?['days']).toSet();
    _date = period?['date'] as String?;
    _enabled = period?['enabled'] != false;
  }

  @override
  void dispose() {
    _start.dispose();
    _end.dispose();
    _soc.dispose();
    _power.dispose();
    super.dispose();
  }

  Future<void> _pickDate() async {
    final today = DateTime.parse(
      TimezoneUtils.formatLocalTime(
        DateTime.now().toUtc().toIso8601String(),
        format: 'yyyy-MM-dd',
        timezone: widget.stationTimezone,
      ),
    );
    final existing = DateTime.tryParse(_date ?? '');
    final lastDate = DateTime(today.year + 5, today.month, today.day);
    final initialDate = existing != null &&
            !existing.isBefore(today) &&
            !existing.isAfter(lastDate)
        ? existing
        : today;
    final date = await showDatePicker(
      context: context,
      initialDate: initialDate,
      firstDate: today,
      lastDate: lastDate,
    );
    if (date != null && mounted) {
      setState(() => _date = date.toIso8601String().substring(0, 10));
    }
  }

  Future<void> _save() async {
    if (_submitting ||
        !(_form.currentState?.validate() ?? false) ||
        _action == null) {
      return;
    }
    if (_date == null && _days.isEmpty) return;
    final action = _action!;
    if (action == EnergyScheduleAction.acOff && !_confirmOff) return;
    setState(() => _submitting = true);
    try {
      final days = _days.toList()..sort();
      final maxCharge = double.tryParse(_power.text.trim());
      final saved = await widget.onSave({
        'id': widget.initialPeriod?['id'] ?? const Uuid().v4(),
        'action': action.code,
        'start': _start.text,
        if (action.isWindow) 'end': _end.text,
        if (_date == null) 'days': days else 'date': _date,
        if (action.socField case final String field)
          if (_soc.text.isNotEmpty) field: int.parse(_soc.text),
        if (action == EnergyScheduleAction.acCharge && maxCharge != null)
          'max_charge_kw': maxCharge,
        'enabled': _enabled,
      });
      if (mounted && saved) Navigator.pop(context);
    } finally {
      if (mounted) setState(() => _submitting = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final l10n = AppLocalizations.of(context)!;
    final labels = l10n.str('energy_plan_weekdays').split('|');
    final action = _action;
    final saveEnabled = !_submitting &&
        (_date != null || _days.isNotEmpty) &&
        (action != EnergyScheduleAction.acOff || _confirmOff);
    return PopScope(
      canPop: !_submitting,
      child: AlertDialog(
        title: Text(widget.title),
        content: SingleChildScrollView(
          child: Form(
            key: _form,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                DropdownButtonFormField<EnergyScheduleAction>(
                  initialValue: action,
                  isExpanded: true,
                  decoration: InputDecoration(
                    labelText: l10n.str('energy_plan_action'),
                  ),
                  items: [
                    for (final choice in EnergyScheduleAction.values)
                      DropdownMenuItem(
                        value: choice,
                        child: Text(_scheduleActionTitle(l10n, choice.code)),
                      ),
                  ],
                  validator: (value) => value == null
                      ? l10n.str('energy_plan_choose_action')
                      : null,
                  onChanged: _submitting
                      ? null
                      : (value) {
                          setState(() {
                            _action = value;
                            _soc.clear();
                            if (value != EnergyScheduleAction.acCharge) {
                              _power.clear();
                            }
                            _confirmOff = false;
                          });
                        },
                ),
                if (action != null &&
                    !widget.availableActions.contains(action.code))
                  Padding(
                    padding: const EdgeInsets.only(top: 8),
                    child: Text(l10n.str('energy_plan_unavailable')),
                  ),
                _ScheduleTimeField(
                  controller: _start,
                  enabled: !_submitting,
                  label: l10n.str('control_start_time'),
                ),
                if (action?.isWindow == true)
                  _ScheduleTimeField(
                    controller: _end,
                    enabled: !_submitting,
                    allowEndOfDay: true,
                    label: l10n.str('control_end_time'),
                    otherTime: _start,
                  ),
                if (action?.socField case final String field)
                  TextFormField(
                    controller: _soc,
                    enabled: !_submitting,
                    keyboardType: TextInputType.number,
                    decoration: InputDecoration(
                      labelText: l10n.str('energy_plan_edit_$field'),
                    ),
                    validator: (value) {
                      final number = int.tryParse(value ?? '');
                      return number == null || number < 1 || number > 100
                          ? l10n.str('energy_plan_invalid_soc')
                          : null;
                    },
                  ),
                if (action == EnergyScheduleAction.acCharge)
                  TextFormField(
                    controller: _power,
                    enabled: !_submitting,
                    keyboardType: const TextInputType.numberWithOptions(
                      decimal: true,
                    ),
                    decoration: InputDecoration(
                      labelText: l10n.str('energy_plan_smart_max_power'),
                    ),
                    validator: (value) {
                      final input = value?.trim() ?? '';
                      if (input.isEmpty) return null;
                      final power = double.tryParse(input);
                      return power == null ||
                              !power.isFinite ||
                              power < 0.01 ||
                              power > 1000
                          ? l10n.str('energy_plan_invalid_number')
                          : null;
                    },
                  ),
                if (_date == null)
                  Padding(
                    padding: const EdgeInsets.only(top: 12),
                    child: Wrap(
                      spacing: 5,
                      children: [
                        for (var day = 1; day <= 7; day++)
                          FilterChip(
                            label: Text(labels[day - 1]),
                            selected: _days.contains(day),
                            onSelected: _submitting
                                ? null
                                : (selected) {
                                    setState(
                                      () => selected
                                          ? _days.add(day)
                                          : _days.remove(day),
                                    );
                                  },
                          ),
                      ],
                    ),
                  ),
                Wrap(
                  spacing: 8,
                  children: [
                    TextButton.icon(
                      label: Text(_date ?? l10n.str('energy_plan_pick_date')),
                      icon: const Icon(Icons.event_outlined),
                      onPressed: _submitting ? null : _pickDate,
                    ),
                    if (_date != null)
                      TextButton(
                        onPressed: _submitting
                            ? null
                            : () => setState(() => _date = null),
                        child: Text(l10n.str('energy_plan_repeat_weekly')),
                      ),
                  ],
                ),
                SwitchListTile(
                  contentPadding: EdgeInsets.zero,
                  title: Text(l10n.str('control_enabled')),
                  value: _enabled,
                  onChanged: _submitting
                      ? null
                      : (enabled) => setState(() => _enabled = enabled),
                ),
                if (action == EnergyScheduleAction.acOff)
                  CheckboxListTile(
                    contentPadding: EdgeInsets.zero,
                    value: _confirmOff,
                    title: Text(l10n.str('energy_plan_confirm_power_off')),
                    onChanged: _submitting
                        ? null
                        : (checked) =>
                            setState(() => _confirmOff = checked == true),
                  ),
              ],
            ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: _submitting ? null : () => Navigator.pop(context),
            child: Text(l10n.cancel),
          ),
          FilledButton(
            onPressed: saveEnabled ? _save : null,
            child: Text(l10n.save),
          ),
        ],
      ),
    );
  }
}

class _ScheduleTimeField extends StatelessWidget {
  const _ScheduleTimeField({
    this.fieldKey,
    required this.controller,
    required this.label,
    required this.enabled,
    this.otherTime,
    this.allowEndOfDay = false,
  });

  final TextEditingController controller;
  final Key? fieldKey;
  final String label;
  final bool enabled;
  final TextEditingController? otherTime;
  final bool allowEndOfDay;
  static final _clockFormat = RegExp(r'^(?:[01]\d|2[0-3]):[0-5]\d$');

  @override
  Widget build(BuildContext context) {
    final l10n = AppLocalizations.of(context)!;
    return TextFormField(
      key: fieldKey,
      controller: controller,
      enabled: enabled,
      decoration: InputDecoration(
        labelText: label,
        hintText: 'HH:mm',
        suffixIcon: IconButton(
          tooltip: label,
          onPressed: enabled
              ? () async {
                  final current = controller.text;
                  final components = current.split(':');
                  final initial = _clockFormat.hasMatch(current)
                      ? TimeOfDay(
                          hour: int.parse(components[0]),
                          minute: int.parse(components[1]),
                        )
                      : const TimeOfDay(hour: 0, minute: 0);
                  final selection = await showTimePicker(
                    context: context,
                    initialTime: initial,
                  );
                  if (context.mounted && selection != null) {
                    controller.text =
                        '${selection.hour.toString().padLeft(2, '0')}:${selection.minute.toString().padLeft(2, '0')}';
                  }
                }
              : null,
          icon: const Icon(Icons.schedule),
        ),
      ),
      validator: (value) {
        if (value == null ||
            (!_clockFormat.hasMatch(value) &&
                !(allowEndOfDay && value == '24:00'))) {
          return l10n.str('energy_plan_invalid_time');
        }
        if (otherTime?.text == value) {
          return l10n.str('energy_plan_equal_times');
        }
        return null;
      },
    );
  }
}

class _EnergyPlanSettingsDialog extends StatefulWidget {
  const _EnergyPlanSettingsDialog({
    required this.settings,
    required this.onSave,
  });

  final Map<String, dynamic> settings;
  final Future<bool> Function(Map<String, dynamic>) onSave;

  @override
  State<_EnergyPlanSettingsDialog> createState() =>
      _EnergyPlanSettingsDialogState();
}

class _EnergyPlanSettingsDialogState extends State<_EnergyPlanSettingsDialog> {
  final _form = GlobalKey<FormState>();
  late final TextEditingController _reserve;
  late final TextEditingController _batteryCapacity;
  late final TextEditingController _pvCapacity;
  late final TextEditingController _currency;
  late final TextEditingController _readyBy;
  late final TextEditingController _gridStart;
  late final TextEditingController _gridEnd;
  late final TextEditingController _minimumSoc;
  late final TextEditingController _maxCharge;
  late final List<_TariffBand> _bands;
  bool _withSmartCharge = false;
  bool _automaticSmartCharge = false;
  bool _withTariff = false;
  bool _confirmed = false;
  bool _saving = false;

  @override
  void initState() {
    super.initState();
    _reserve = TextEditingController(
      text: widget.settings['reserve_soc_pct']?.toString(),
    );
    _batteryCapacity = TextEditingController(
      text: widget.settings['battery_capacity_kwh']?.toString(),
    );
    _pvCapacity = TextEditingController(
      text: widget.settings['pv_capacity_kw']?.toString(),
    );
    final rawSmartCharge = widget.settings['smart_charge'];
    final smartCharge = rawSmartCharge is Map ? rawSmartCharge : const {};
    _withSmartCharge = smartCharge.isNotEmpty;
    _automaticSmartCharge = smartCharge['automatic'] == true;
    _readyBy = TextEditingController(
      text: smartCharge['ready_by']?.toString() ?? '07:00',
    );
    _gridStart = TextEditingController(
      text: smartCharge['grid_start']?.toString() ?? '00:00',
    );
    _gridEnd = TextEditingController(
      text: smartCharge['grid_end']?.toString() ?? '07:00',
    );
    _minimumSoc =
        TextEditingController(text: smartCharge['minimum_soc_pct']?.toString());
    _maxCharge =
        TextEditingController(text: smartCharge['max_charge_kw']?.toString());
    final rawTariff = widget.settings['tariff'];
    final tariff = rawTariff is Map ? rawTariff : const {};
    final rawBands = tariff['bands'];
    _bands = rawBands is List
        ? [
            for (final band in rawBands.whereType<Map>())
              _TariffBand(
                '${band['start'] ?? ''}',
                '${band['end'] ?? ''}',
                '${band['price'] ?? ''}',
              ),
          ]
        : [];
    _withTariff = _bands.isNotEmpty;
    _confirmed = tariff['confirmed'] == true;
    _currency = TextEditingController(text: tariff['currency']?.toString());
  }

  @override
  void dispose() {
    _reserve.dispose();
    _batteryCapacity.dispose();
    _pvCapacity.dispose();
    _currency.dispose();
    _readyBy.dispose();
    _gridStart.dispose();
    _gridEnd.dispose();
    _minimumSoc.dispose();
    _maxCharge.dispose();
    for (final band in _bands) {
      band.dispose();
    }
    super.dispose();
  }

  Future<void> _save() async {
    if (_saving || !(_form.currentState?.validate() ?? false)) return;
    if (_withTariff && (!_confirmed || _bands.isEmpty)) return;
    setState(() => _saving = true);
    try {
      final reserve = int.tryParse(_reserve.text.trim());
      final capacity = double.tryParse(_batteryCapacity.text.trim());
      final solar = double.tryParse(_pvCapacity.text.trim());
      final saved = await widget.onSave({
        if (reserve != null) 'reserve_soc_pct': reserve,
        if (capacity != null) 'battery_capacity_kwh': capacity,
        if (solar != null) 'pv_capacity_kw': solar,
        if (_withSmartCharge)
          'smart_charge': {
            'ready_by': _readyBy.text,
            'grid_start': _gridStart.text,
            'grid_end': _gridEnd.text,
            'minimum_soc_pct': int.parse(_minimumSoc.text.trim()),
            'max_charge_kw': double.parse(_maxCharge.text.trim()),
            'automatic': _automaticSmartCharge,
          },
        if (_withTariff)
          'tariff': {
            'currency': _currency.text.trim().toUpperCase(),
            'confirmed': true,
            'bands': [
              for (final band in _bands)
                {
                  'start': band.start.text,
                  'end': band.end.text,
                  'price': double.parse(band.price.text.trim()),
                },
            ],
          },
      });
      if (mounted && saved) Navigator.pop(context);
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  Widget _numericField(
    String key,
    TextEditingController controller, {
    bool integer = false,
    bool required = false,
    double min = 0,
    double? max,
  }) {
    final l10n = AppLocalizations.of(context)!;
    return TextFormField(
      controller: controller,
      enabled: !_saving,
      keyboardType: TextInputType.numberWithOptions(decimal: !integer),
      decoration: InputDecoration(labelText: l10n.str(key)),
      validator: (value) {
        final input = value?.trim() ?? '';
        if (input.isEmpty && !required) return null;
        final number = integer ? int.tryParse(input) : double.tryParse(input);
        if (number == null ||
            !number.isFinite ||
            number < min ||
            (max != null && number > max)) {
          return l10n.str('energy_plan_invalid_number');
        }
        return null;
      },
    );
  }

  @override
  Widget build(BuildContext context) {
    final l10n = AppLocalizations.of(context)!;
    return PopScope(
      canPop: !_saving,
      child: AlertDialog(
        title: Text(l10n.str('energy_plan_settings')),
        content: SingleChildScrollView(
          child: Form(
            key: _form,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                _numericField(
                  'energy_plan_edit_reserve_soc_pct',
                  _reserve,
                  integer: true,
                  min: 1,
                  max: 100,
                ),
                _numericField(
                  'energy_plan_battery_capacity',
                  _batteryCapacity,
                  min: 0.01,
                ),
                _numericField(
                  'energy_plan_pv_capacity',
                  _pvCapacity,
                  min: 0.01,
                ),
                SwitchListTile(
                  key: const ValueKey('smart-charge-enabled'),
                  contentPadding: EdgeInsets.zero,
                  title: Text(l10n.str('energy_plan_smart_charge')),
                  subtitle: Text(l10n.str('energy_plan_smart_charge_hint')),
                  value: _withSmartCharge,
                  onChanged: _saving
                      ? null
                      : (enabled) => setState(() {
                            _withSmartCharge = enabled;
                            if (!enabled) _automaticSmartCharge = false;
                          }),
                ),
                if (_withSmartCharge) ...[
                  _ScheduleTimeField(
                    fieldKey: const ValueKey('smart-charge-ready-by'),
                    controller: _readyBy,
                    label: l10n.str('energy_plan_smart_ready_by'),
                    enabled: !_saving,
                  ),
                  _ScheduleTimeField(
                    controller: _gridStart,
                    label: l10n.str('energy_plan_smart_grid_start'),
                    enabled: !_saving,
                  ),
                  _ScheduleTimeField(
                    controller: _gridEnd,
                    otherTime: _gridStart,
                    label: l10n.str('energy_plan_smart_grid_end'),
                    allowEndOfDay: true,
                    enabled: !_saving,
                  ),
                  _numericField(
                    'energy_plan_smart_minimum_soc',
                    _minimumSoc,
                    integer: true,
                    required: true,
                    min: 1,
                    max: 100,
                  ),
                  _numericField(
                    'energy_plan_smart_max_power',
                    _maxCharge,
                    required: true,
                    min: 0.01,
                    max: 1000,
                  ),
                  SwitchListTile(
                    key: const ValueKey('smart-charge-automatic'),
                    contentPadding: EdgeInsets.zero,
                    title: Text(l10n.str('energy_plan_smart_automatic')),
                    subtitle:
                        Text(l10n.str('energy_plan_smart_automatic_hint')),
                    value: _automaticSmartCharge,
                    onChanged: _saving
                        ? null
                        : (enabled) =>
                            setState(() => _automaticSmartCharge = enabled),
                  ),
                ],
                SwitchListTile(
                  contentPadding: EdgeInsets.zero,
                  title: Text(l10n.str('energy_plan_tariff')),
                  value: _withTariff,
                  onChanged: _saving
                      ? null
                      : (enabled) {
                          setState(() {
                            _withTariff = enabled;
                            if (_withTariff && _bands.isEmpty) {
                              _bands.add(_TariffBand('00:00', '08:00', ''));
                            }
                          });
                        },
                ),
                if (_withTariff) ...[
                  TextFormField(
                    controller: _currency,
                    enabled: !_saving,
                    textCapitalization: TextCapitalization.characters,
                    decoration: InputDecoration(
                      labelText: l10n.str('energy_plan_currency'),
                      hintText: 'CNY / USD / EUR',
                    ),
                    validator: (value) =>
                        RegExp(r'^[a-zA-Z]{3}$').hasMatch(value?.trim() ?? '')
                            ? null
                            : l10n.str('energy_plan_invalid_currency'),
                  ),
                  for (final band in _bands)
                    Padding(
                      key: ObjectKey(band),
                      padding: const EdgeInsets.only(top: 12),
                      child: Column(
                        children: [
                          Row(
                            children: [
                              Expanded(
                                child: _ScheduleTimeField(
                                  controller: band.start,
                                  label: l10n.str('control_start_time'),
                                  enabled: !_saving,
                                ),
                              ),
                              const SizedBox(width: 8),
                              Expanded(
                                child: _ScheduleTimeField(
                                  controller: band.end,
                                  otherTime: band.start,
                                  label: l10n.str('control_end_time'),
                                  enabled: !_saving,
                                  allowEndOfDay: true,
                                ),
                              ),
                            ],
                          ),
                          Row(
                            children: [
                              Expanded(
                                child: _numericField(
                                  'energy_plan_tariff_price',
                                  band.price,
                                  required: true,
                                ),
                              ),
                              IconButton(
                                tooltip: l10n.str('energy_plan_delete'),
                                onPressed: !_saving && _bands.length > 1
                                    ? () {
                                        setState(() {
                                          _bands.remove(band);
                                          _confirmed = false;
                                        });
                                        WidgetsBinding.instance
                                            .addPostFrameCallback(
                                          (_) => band.dispose(),
                                        );
                                      }
                                    : null,
                                icon: const Icon(Icons.delete_outline),
                              ),
                            ],
                          ),
                        ],
                      ),
                    ),
                  TextButton.icon(
                    onPressed: _saving
                        ? null
                        : () => setState(() {
                              _bands.add(_TariffBand('', '', ''));
                              _confirmed = false;
                            }),
                    icon: const Icon(Icons.add),
                    label: Text(l10n.str('energy_plan_add_tariff_band')),
                  ),
                  CheckboxListTile(
                    contentPadding: EdgeInsets.zero,
                    title: Text(l10n.str('energy_plan_confirm_tariff')),
                    value: _confirmed,
                    onChanged: _saving
                        ? null
                        : (value) => setState(() => _confirmed = value == true),
                  ),
                ],
              ],
            ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: _saving ? null : () => Navigator.pop(context),
            child: Text(l10n.cancel),
          ),
          FilledButton(
            onPressed: !_saving && (!_withTariff || _confirmed) ? _save : null,
            child: Text(l10n.save),
          ),
        ],
      ),
    );
  }
}

class _TariffBand {
  _TariffBand(String start, String end, String price)
      : start = TextEditingController(text: start),
        end = TextEditingController(text: end),
        price = TextEditingController(text: price);

  final TextEditingController start;
  final TextEditingController end;
  final TextEditingController price;

  void dispose() {
    start.dispose();
    end.dispose();
    price.dispose();
  }
}
