import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/features/device/presentation/pages/device_settings_advanced_page.dart';

import '../../../../helpers/pump_app.dart';

void main() {
  late bool allowed;
  late bool canRead;
  late bool refreshAfterCommand;
  late List<RequestOptions> calls;
  setUp(() {
    getIt.pushNewScope();
    allowed = true;
    canRead = false;
    refreshAfterCommand = false;
    calls = [];
    final dio = Dio();
    dio.interceptors.add(
      InterceptorsWrapper(
        onRequest: (options, handler) {
          calls.add(options);
          final path = options.path.split('/').last;
          final fresh = refreshAfterCommand &&
              calls.where((r) => r.method == 'POST').length >= 2;
          if (path == 'control' && options.data['command'] == 'restart') {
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
          final Object data = switch (path) {
            'control-capabilities' => [
                {
                  'command_code': 'restart',
                  'is_enabled': true,
                  'can_execute': allowed,
                },
                {'command_code': 'query_config', 'is_enabled': canRead},
              ],
            'config-schema' => [],
            'control-state' => {
                'reported': {'set_buzzer': true},
                'reported_at':
                    fresh ? '2026-12-15T00:01:00Z' : '2026-12-15T00:00:00Z',
              },
            'control' => {'task_id': 'read-1'},
            'commands' => {
                'items': [
                  {
                    'device_sn': 'other',
                    'task_id': 'original',
                    'status': 'failed',
                  },
                  {
                    'device_sn': 'TEST',
                    'task_id': 'original',
                    'status': 'completed',
                  },
                ],
              },
            _ => throw StateError(path),
          };
          handler.resolve(
            Response(requestOptions: options, data: {'code': 0, 'data': data}),
          );
        },
      ),
    );
    getIt.registerSingleton<Dio>(dio);
  });
  tearDown(() => getIt.popScope());

  Future<void> open(WidgetTester tester) async {
    tester.view.physicalSize = const Size(390, 844);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    await pumpMinimalApp(tester, const DeviceSettingsAdvancedPage(sn: 'TEST'));
  }

  testWidgets(
      'restart rechecks capability after confirmation and never sends when revoked',
      (tester) async {
    await open(tester);
    expect(find.text('执行复位'), findsNothing);
    await tester.tap(find.text('重启设备'));
    await tester.pumpAndSettle();
    expect(find.textContaining('TEST'), findsOneWidget);
    allowed = false;
    await tester.tap(find.text('确认'));
    await tester.pumpAndSettle();
    expect(calls.where((r) => r.method == 'POST'), isEmpty);
    expect(find.text('当前设备或账号不支持此操作'), findsOneWidget);
  });

  testWidgets('restart follows a lost reply by original task only',
      (tester) async {
    await open(tester);
    await tester.tap(find.text('重启设备'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('确认'));
    await tester.pumpAndSettle();
    final post = calls.where((r) => r.method == 'POST').single;
    expect(post.data, {'command': 'restart', 'params': {}});
    expect(calls.last.queryParameters, {'task_id': 'original', 'page_size': 1});
    expect(find.textContaining('已生效'), findsOneWidget);
    expect(find.textContaining('original'), findsOneWidget);
  });

  testWidgets('an old snapshot does not complete an advanced settings read',
      (tester) async {
    canRead = true;
    await open(tester);
    expect(find.text('设备配置已更新'), findsNothing);
    refreshAfterCommand = true;
    await tester.tap(find.text('读取设备'));
    await tester.pumpAndSettle();
    expect(find.text('设备配置已更新'), findsOneWidget);
  });
}
