import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/utils/energy_schedule.dart';

void main() {
  test('replaces the selected canonical period when IDs differ', () {
    final one = <String, dynamic>{
      'id': 'one',
      'action': 'ac_on',
      'start': '08:00',
    };
    final two = <String, dynamic>{
      'id': 'two',
      'action': 'ac_off',
      'start': '20:00',
    };
    expect(removeSchedulePeriod([one, two], two), [one]);
  });

  test('converts dated advice to the station clock across midnight', () {
    expect(
      schedulePeriodFromAdvice({
        'action': 'ac_charge',
        'start_at': '2026-12-10T15:00:00Z',
        'end_at': '2026-12-10T18:00:00Z',
        'target_soc_pct': 60,
        'max_charge_kw': 2.5,
      }, timezone: 'Asia/Shanghai', id: 'suggestion',),
      {
        'id': 'suggestion',
        'action': 'ac_charge',
        'date': '2026-12-10',
        'start': '23:00',
        'end': '02:00',
        'target_soc_pct': 60,
        'max_charge_kw': 2.5,
        'enabled': true,
      },
    );
  });

  final first = <String, dynamic>{
    'start_time': '08:00',
    'end_time': '10:00',
    'mode': 'charge',
  };
  final duplicate = Map<String, dynamic>.from(first);

  test('validates and normalizes schedule payloads', () {
    expect(
      isEnergySchedulePayload({
        'periods': [first],
      }),
      isTrue,
    );
    expect(
      isEnergySchedulePayload({
        'periods': ['bad'],
      }),
      isFalse,
    );
    expect(
      normalizeSchedulePeriods([first]),
      equals([first]),
    );
  });

  test('replaces exactly one matching period', () {
    final result = replaceSchedulePeriod(
      [first, duplicate],
      first,
      {...first, 'mode': 'idle'},
    );

    expect(result, hasLength(2));
    expect(result.first['mode'], 'idle');
    expect(result.last['mode'], 'charge');
  });

  test('removes exactly one duplicate period', () {
    final result = removeSchedulePeriod([first, duplicate], first);

    expect(result, hasLength(1));
    expect(result.single, duplicate);
  });

  test('rejects edits and deletes for a missing period', () {
    final missing = {
      'start_time': '12:00',
      'end_time': '13:00',
      'mode': 'idle',
    };
    expect(
      () => replaceSchedulePeriod([first], missing, missing),
      throwsFormatException,
    );
    expect(
      () => removeSchedulePeriod([first], missing),
      throwsFormatException,
    );
  });
}
