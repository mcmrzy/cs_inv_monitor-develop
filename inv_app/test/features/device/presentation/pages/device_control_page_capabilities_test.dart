import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/features/device/presentation/pages/device_control_page.dart';

import '../../../../helpers/pump_app.dart';

void main() {
  setUp(() => getIt.pushNewScope());
  tearDown(() => getIt.popScope());

  Future<void> showControl(
    WidgetTester tester,
    List<dynamic>? capabilities, {
    bool? outputOn,
    Map<String, dynamic>? readings,
    List<String>? calls,
    bool lostReply = false,
    bool withTimestamp = true,
    Map<String, dynamic>? schedule,
    List<dynamic> overrides = const [],
  }) async {
    final dio = Dio();
    dio.interceptors.add(
      InterceptorsWrapper(
        onRequest: (options, handler) {
          final endpoint = options.path.split('/').last;
          calls?.add(endpoint);
          if (lostReply && endpoint == 'control') {
            handler.reject(
              DioException(
                requestOptions: options,
                response: Response(
                  requestOptions: options,
                  statusCode: 503,
                  data: {
                    'reject_code': 'DELIVERY_UNKNOWN',
                    'task_id': 'original',
                  },
                ),
              ),
            );
            return;
          }
          if (lostReply && endpoint == 'commands') {
            expect(
              options.queryParameters,
              {'task_id': 'original', 'page_size': 1},
            );
          }
          if (endpoint == 'control-capabilities' && capabilities == null) {
            handler.reject(DioException(requestOptions: options));
            return;
          }
          final dynamic data = switch (endpoint) {
            'control-capabilities' => capabilities,
            'control-fields' || 'runs' => <dynamic>[],
            'control-overrides' => overrides,
            'commands' => {'items': <dynamic>[]},
            'realtime' => {
                'online': true,
                if (withTimestamp)
                  'data_time': DateTime.now().toUtc().toIso8601String(),
                'realtime': readings ??
                    {if (outputOn != null) 'ac_output_on': outputOn},
              },
            'energy-schedule' => schedule ?? {'periods': <dynamic>[]},
            'TEST-SN' => {
                'online_status': {'online': true},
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
    await pumpMinimalApp(
      tester,
      DeviceControlPage(deviceSN: 'TEST-SN', showEnergyPlan: schedule != null),
    );
  }

  testWidgets('lost reply keeps the control busy and polls the original task',
      (tester) async {
    final calls = <String>[];
    await showControl(
      tester,
      [
        {'command_code': 'ac_on', 'is_enabled': true, 'risk_level': 1},
      ],
      outputOn: false,
      calls: calls,
      lostReply: true,
    );
    await tester.tap(find.widgetWithText(FilledButton, '开启'));
    await tester.pump();
    await tester.pump(const Duration(seconds: 3));
    expect(calls.where((name) => name == 'control'), hasLength(1));
    expect(calls.where((name) => name == 'commands'), hasLength(2));
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets(
    'unknown AC output displays one disabled button',
    (tester) async {
      await showControl(tester, []);
      final button = find.widgetWithText(FilledButton, '开关机状态未知');
      expect(tester.widget<FilledButton>(button).onPressed, isNull);
      expect(find.widgetWithText(FilledButton, '开启'), findsNothing);
      expect(find.widgetWithText(FilledButton, '关闭'), findsNothing);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets(
      'station timer explains a skipped period without requesting live control',
      (tester) async {
    final calls = <String>[];
    await showControl(
      tester,
      [],
      calls: calls,
      schedule: {
        'periods': <dynamic>[],
        'timezone': 'Asia/Shanghai',
        'enabled': true,
        'next_action': {
          'action': 'ac_charge',
          'armed': true,
          'at': '2099-12-10T15:30:00Z',
        },
      },
      overrides: [
        {
          'domain': 'schedule',
          'value': {'paused': true},
          'expires_at': '2099-12-11T01:00:00Z',
        },
      ],
    );
    expect(find.textContaining('下次定时动作'), findsOneWidget);
    expect(find.textContaining('12-10 23:30'), findsOneWidget);
    expect(find.textContaining('预计跳过'), findsOneWidget);
    expect(calls, isNot(contains('realtime')));
    expect(calls, isNot(contains('control-capabilities')));
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('nested telemetry and lazy tab requests', (tester) async {
    final calls = <String>[];
    await showControl(
      tester,
      [],
      calls: calls,
      readings: {
        'pv': {'pv_total_power': 1200},
        'ac': {'output_power': 850},
        'bat': {'battery_charge_power': 350},
        'sys': {'work_state': 1},
      },
    );
    await tester.scrollUntilVisible(
      find.text('1200 W'),
      160,
      scrollable: find.byType(Scrollable).last,
      maxScrolls: 6,
    );
    expect(find.text('逆变'), findsOneWidget);
    for (final power in ['1200 W', '350 W', '850 W']) {
      expect(find.text(power), findsOneWidget);
    }
    expect(calls, isNot(contains('energy-schedule')));
    expect(calls, isNot(contains('commands')));
    expect(calls, isNot(contains('control-fields')));
    await tester.pump(const Duration(seconds: 30));
    await tester.pumpAndSettle();
    expect(calls.where((name) => name == 'control-capabilities'), hasLength(1));
    expect(calls.where((name) => name == 'realtime'), hasLength(2));
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('true zero stays visible while missing readings remain unknown',
      (tester) async {
    await showControl(tester, [], readings: {'pv_power': 0});
    await tester.scrollUntilVisible(
      find.text('0 W'),
      160,
      scrollable: find.byType(Scrollable).last,
      maxScrolls: 6,
    );
    expect(find.text('0 W'), findsOneWidget);
    expect(find.text('— W'), findsNWidgets(2));
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('undated sample cannot enable power control', (tester) async {
    await showControl(
      tester,
      [
        {'command_code': 'ac_on', 'is_enabled': true},
      ],
      outputOn: false,
      withTimestamp: false,
    );
    final button = find.widgetWithText(FilledButton, '开关机状态未知');
    expect(tester.widget<FilledButton>(button).onPressed, isNull);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('disabled command explains missing permission', (tester) async {
    await showControl(
      tester,
      [
        {
          'command_code': 'ac_on',
          'is_enabled': true,
          'can_execute': false,
          'disabled_reason': 'permission_denied',
        },
      ],
      outputOn: false,
    );
    final button = find.widgetWithText(FilledButton, '开启');
    expect(tester.widget<FilledButton>(button).onPressed, isNull);
    expect(find.text('无权限执行此操作'), findsOneWidget);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('rechecks a temporary block on the next visible refresh',
      (tester) async {
    final calls = <String>[];
    final caps = <dynamic>[
      {
        'command_code': 'ac_on',
        'is_enabled': true,
        'can_execute': false,
        'disabled_reason': 'stale_telemetry',
      },
    ];
    await showControl(tester, caps, calls: calls, outputOn: false);
    final action = find.widgetWithText(FilledButton, '开启');
    expect(tester.widget<FilledButton>(action).onPressed, isNull);
    caps.single['can_execute'] = true;
    caps.single.remove('disabled_reason');
    await tester.pump(const Duration(seconds: 30));
    await tester.pumpAndSettle();
    expect(calls.where((name) => name == 'control-capabilities'), hasLength(2));
    expect(tester.widget<FilledButton>(action).onPressed, isNotNull);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('suspends network refresh in background', (tester) async {
    final calls = <String>[];
    await showControl(tester, [], calls: calls);
    final before = calls.length;
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
    await tester.pump(const Duration(seconds: 70));
    expect(calls, hasLength(before));
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pumpAndSettle();
    expect(calls.length, greaterThan(before));
    await tester.pumpWidget(const SizedBox.shrink());
  });

  for (final outputOn in [false, true]) {
    testWidgets('the single action follows output and permission: $outputOn',
        (tester) async {
      await showControl(
        tester,
        [
          {'command_code': 'ac_on', 'risk_level': 2, 'is_enabled': true},
          {'command_code': 'ac_off', 'is_enabled': false},
        ],
        outputOn: outputOn,
      );
      final action = find.widgetWithText(FilledButton, outputOn ? '关闭' : '开启');
      expect(
        tester.widget<FilledButton>(action).onPressed,
        outputOn ? isNull : isNotNull,
      );
      expect(
        find.widgetWithText(FilledButton, outputOn ? '开启' : '关闭'),
        findsNothing,
      );
      await tester.pumpWidget(const SizedBox.shrink());
    });
  }

  testWidgets(
    'capability request failure keeps the power button disabled',
    (tester) async {
      await showControl(tester, null, outputOn: true);
      final action = find.widgetWithText(FilledButton, '关闭');
      expect(tester.widget<FilledButton>(action).onPressed, isNull);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );
}
