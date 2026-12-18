import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/features/device/presentation/pages/device_control_page.dart';

import '../../../../helpers/pump_app.dart';

void main() {
  setUp(() => getIt.pushNewScope());
  tearDown(() => getIt.popScope());

  testWidgets('round-trips the smart charge settings and explains advice',
      (tester) async {
    final dio = Dio();
    final settings = <String, dynamic>{
      'reserve_soc_pct': 25,
      'smart_charge': {
        'ready_by': '07:00',
        'grid_start': '22:00',
        'grid_end': '24:00',
        'minimum_soc_pct': 55,
        'max_charge_kw': 2.5,
      },
    };
    var revision = 4;
    RequestOptions? saved;
    dio.interceptors.add(
      InterceptorsWrapper(
        onRequest: (options, handler) {
          final endpoint = options.path.split('/').last;
          if (endpoint == 'energy-schedule' && options.method == 'PUT') {
            saved = options;
            settings
              ..clear()
              ..addAll(options.data['settings'] as Map<String, dynamic>);
            revision++;
          }
          final dynamic data = switch (endpoint) {
            'control-capabilities' ||
            'control-fields' ||
            'control-overrides' ||
            'runs' =>
              <dynamic>[],
            'commands' => {'items': <dynamic>[]},
            'realtime' => {'online': true},
            'TEST-SN' => {
                'online_status': {'online': true},
              },
            'energy-schedule' => {
                'periods': <dynamic>[],
                'enabled': true,
                'timezone': 'Asia/Shanghai',
                'revision': revision,
                'can_edit': true,
                'settings': settings,
              },
            'advice' => {
                'status': 'ready',
                'timezone': 'Asia/Shanghai',
                'notes': ['ready_by_target'],
                'ready_at': '2026-12-11T23:00:00Z',
                'ready_soc_pct': 55,
                'forecast_today_kwh': 12.3,
                'backup_hours': 3.6,
                'night_soc_pct': 48,
                'month_sample_hours': 16,
                'month_saving': 5.5,
                'currency': 'CNY',
                'suggestions': [
                  {
                    'action': 'ac_charge',
                    'start_at': '2026-12-11T14:00:00Z',
                    'end_at': '2026-12-11T16:00:00Z',
                    'reason_code': 'scheduled_load_top_up',
                    'max_charge_kw': 2.5,
                  },
                ],
              },
            _ => <String, dynamic>{},
          };
          handler.resolve(
            Response(
              requestOptions: options,
              statusCode: 200,
              data: {'code': 0, 'data': data},
            ),
          );
        },
      ),
    );
    getIt.registerSingleton<Dio>(dio);
    await pumpMinimalApp(tester, const DeviceControlPage(deviceSN: 'TEST-SN'));
    await tester.tap(find.text('能源计划'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('energy-plan-settings')));
    await tester.pumpAndSettle();

    final readyBy = find.byKey(const ValueKey('smart-charge-ready-by'));
    final automatic = find.byKey(const ValueKey('smart-charge-automatic'));
    final smartCharge = find.byKey(const ValueKey('smart-charge-enabled'));
    await tester.ensureVisible(readyBy);
    expect(tester.widget<TextFormField>(readyBy).controller?.text, '07:00');
    expect(tester.widget<SwitchListTile>(automatic).value, isFalse);
    await tester.enterText(readyBy, '24:00');
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(saved, isNull);

    await tester.enterText(readyBy, '08:30');
    await tester.ensureVisible(automatic);
    await tester.tap(automatic);
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();

    expect(saved?.headers['If-Match'], '4');
    expect(settings['smart_charge'], {
      'ready_by': '08:30',
      'grid_start': '22:00',
      'grid_end': '24:00',
      'minimum_soc_pct': 55,
      'max_charge_kw': 2.5,
      'automatic': true,
    });
    expect((settings['smart_charge'] as Map)['minimum_soc_pct'], isA<int>());

    await tester
        .ensureVisible(find.byKey(const ValueKey('energy-plan-get-advice')));
    await tester.tap(find.byKey(const ValueKey('energy-plan-get-advice')));
    await tester.pumpAndSettle();
    expect(
      find.byKey(const ValueKey('energy-plan-note-ready_by_target')),
      findsOneWidget,
    );
    expect(find.textContaining('按用电计划提前补电'), findsOneWidget);
    expect(find.textContaining('充电功率上限 2.5 kW'), findsOneWidget);
    expect(find.textContaining('目标在 12-12 07:00 达到 55%'), findsOneWidget);

    expect(find.textContaining('12.3 kWh'), findsOneWidget);
    expect(find.textContaining('3.6 h'), findsOneWidget);
    expect(find.textContaining('48.0 %'), findsOneWidget);
    expect(find.textContaining('CNY 5.50'), findsOneWidget);
    final settingsButton = find.byKey(const ValueKey('energy-plan-settings'));
    await tester.ensureVisible(settingsButton);
    await tester.tap(settingsButton);
    await tester.pumpAndSettle();
    expect(tester.widget<SwitchListTile>(automatic).value, isTrue);
    await tester.ensureVisible(smartCharge);
    await tester.tap(smartCharge);
    await tester.pumpAndSettle();
    expect(automatic, findsNothing);
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(saved?.headers['If-Match'], '5');
    expect(settings.containsKey('smart_charge'), isFalse);
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
