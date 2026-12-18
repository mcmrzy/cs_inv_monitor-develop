import 'package:intl/intl.dart';
import 'package:inv_app/core/utils/timezone_utils.dart';
import 'package:timezone/timezone.dart' as tz;

enum EnergyScheduleAction {
  acOn('ac_on'),
  acOff('ac_off'),
  acCharge('ac_charge'),
  batteryDischarge('battery_discharge');

  const EnergyScheduleAction(this.code);

  final String code;

  bool get isWindow => socField != null;

  String? get socField => switch (this) {
        acCharge => 'target_soc_pct',
        batteryDischarge => 'reserve_soc_pct',
        _ => null,
      };

  static EnergyScheduleAction? fromCode(Object? code) {
    for (final action in values) {
      if (action.code == code) return action;
    }
    return null;
  }
}

List<int> scheduleWeekdays(Object? value) => value is List
    ? (value
        .whereType<int>()
        .where((day) => day >= 1 && day <= 7)
        .toSet()
        .toList()
      ..sort())
    : const [1, 2, 3, 4, 5, 6, 7];

Map<String, dynamic> schedulePeriodFromAdvice(
  Map<String, dynamic> suggestion, {
  required String timezone,
  required String id,
}) {
  final action = EnergyScheduleAction.fromCode(suggestion['action']);
  final start = DateTime.tryParse('${suggestion['start_at']}');
  final end = DateTime.tryParse('${suggestion['end_at']}');
  if (action == null ||
      !action.isWindow ||
      start == null ||
      end == null ||
      !end.isAfter(start) ||
      end.difference(start) >= const Duration(days: 1)) {
    throw const FormatException('invalid recommendation window');
  }
  TimezoneUtils.initialize();
  final location = tz.getLocation(timezone);
  final localStart = tz.TZDateTime.from(start, location);
  final localEnd = tz.TZDateTime.from(end, location);
  final dateFormat = DateFormat('yyyy-MM-dd', 'en_US');
  final timeFormat = DateFormat('HH:mm', 'en_US');
  final date = dateFormat.format(localStart);
  final startTime = timeFormat.format(localStart);
  final endTime = timeFormat.format(localEnd);
  final expectedEndDate = endTime.compareTo(startTime) <= 0
      ? dateFormat.format(
          DateTime.utc(localStart.year, localStart.month, localStart.day + 1),
        )
      : date;
  if (startTime == endTime || dateFormat.format(localEnd) != expectedEndDate) {
    throw const FormatException(
      'recommendation cannot be represented as a plan',
    );
  }
  final socField = action.socField!;
  final maxCharge = suggestion['max_charge_kw'];
  return {
    'id': id,
    'action': action.code,
    'date': date,
    'start': startTime,
    'end': endTime,
    if (suggestion[socField] is num) socField: suggestion[socField],
    if (action == EnergyScheduleAction.acCharge && maxCharge is num)
      'max_charge_kw': maxCharge,
    'enabled': true,
  };
}

bool isEnergySchedulePayload(dynamic value) =>
    value is Map<String, dynamic> &&
    value['periods'] is List &&
    (value['periods'] as List)
        .every((period) => period is Map<String, dynamic>);

List<Map<String, dynamic>> normalizeSchedulePeriods(dynamic periods) {
  if (periods is! List ||
      !periods.every((period) => period is Map<String, dynamic>)) {
    throw const FormatException('schedule periods must be a list of objects');
  }
  return periods
      .cast<Map<String, dynamic>>()
      .map(Map<String, dynamic>.from)
      .toList();
}

int _findPeriodIndex(
  List<Map<String, dynamic>> periods,
  Map<String, dynamic> target,
) {
  final targetID = target['id'];
  return periods.indexWhere((period) {
    if (identical(period, target)) return true;
    if (targetID != null || period['id'] != null) {
      return period['id'] == targetID;
    }
    return (period['start'] ?? period['start_time']) ==
            (target['start'] ?? target['start_time']) &&
        (period['end'] ?? period['end_time']) ==
            (target['end'] ?? target['end_time']) &&
        (period['action'] ?? period['mode']) ==
            (target['action'] ?? target['mode']) &&
        period['date'] == target['date'];
  });
}

List<Map<String, dynamic>> replaceSchedulePeriod(
  List<Map<String, dynamic>> periods,
  Map<String, dynamic> target,
  Map<String, dynamic> replacement,
) {
  final result = periods.map(Map<String, dynamic>.from).toList();
  final index = _findPeriodIndex(periods, target);
  if (index < 0) {
    throw const FormatException('schedule period to edit was not found');
  }
  result[index] = Map<String, dynamic>.from(replacement);
  return result;
}

List<Map<String, dynamic>> removeSchedulePeriod(
  List<Map<String, dynamic>> periods,
  Map<String, dynamic> target,
) {
  final result = periods.map(Map<String, dynamic>.from).toList();
  final index = _findPeriodIndex(periods, target);
  if (index < 0) {
    throw const FormatException('schedule period to delete was not found');
  }
  result.removeAt(index);
  return result;
}
