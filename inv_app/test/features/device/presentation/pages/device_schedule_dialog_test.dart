import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/features/device/presentation/pages/device_control_page.dart';

import '../../../../helpers/pump_app.dart';

Widget _host({required SaveDeviceSchedule onSave}) {
  return Builder(
    builder: (context) => Center(
      child: ElevatedButton(
        onPressed: () => showDialog<void>(
          context: context,
          builder: (_) => DeviceScheduleDialog(
            title: '编辑计划',
            initialPeriod: const {
              'id': 'charge',
              'action': 'ac_charge',
              'start': '08:00',
              'end': '10:00',
              'target_soc_pct': 80,
              'max_charge_kw': 2.5,
              'days': [1, 2, 3, 4, 5],
            },
            availableActions: const {'ac_charge', 'ac_on'},
            onSave: onSave,
          ),
        ),
        child: const Text('打开'),
      ),
    ),
  );
}

Future<void> _open(
  WidgetTester tester,
  SaveDeviceSchedule onSave,
) async {
  await pumpMinimalApp(tester, _host(onSave: onSave));
  await tester.tap(find.text('打开'));
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('取消时释放输入 controller', (tester) async {
    await _open(tester, (_) => true);

    final controllers = tester
        .widgetList<EditableText>(find.byType(EditableText))
        .map((field) => field.controller)
        .toList();
    expect(controllers, hasLength(4));

    await tester.tap(find.text('取消'));
    await tester.pumpAndSettle();

    for (final controller in controllers) {
      expect(() => controller.addListener(() {}), throwsFlutterError);
    }
  });

  testWidgets('保存 pending 时快速连点只提交一次', (tester) async {
    final result = Completer<bool>();
    var submitCount = 0;
    await _open(tester, (period) {
      submitCount++;
      expect(period['start'], '08:00');
      expect(period['end'], '10:00');
      expect(period['action'], 'ac_charge');
      expect(period['target_soc_pct'], 80);
      expect(period['max_charge_kw'], 2.5);
      return result.future;
    });

    await tester.tap(find.text('保存'));
    await tester.tap(find.byType(FilledButton));
    await tester.pump();

    expect(submitCount, 1);
    expect(find.byType(DeviceScheduleDialog), findsOneWidget);

    await tester.tapAt(const Offset(4, 4));
    await tester.pump();
    expect(find.byType(DeviceScheduleDialog), findsOneWidget);

    result.complete(true);
    await tester.pumpAndSettle();

    expect(find.byType(DeviceScheduleDialog), findsNothing);
    expect(tester.takeException(), isNull);
  });

  testWidgets('切换为开机计划后清除充电功率上限', (tester) async {
    Map<String, dynamic>? saved;
    await _open(tester, (period) {
      saved = period;
      return true;
    });

    await tester.tap(find.text('市电给电池充电'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('开启交流输出').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();

    expect(saved?['action'], 'ac_on');
    expect(saved!.containsKey('max_charge_kw'), isFalse);
  });

  testWidgets('保存失败时保留输入并允许重试', (tester) async {
    var submitCount = 0;
    await _open(tester, (_) {
      submitCount++;
      return false;
    });

    final fields = find.byType(TextField);
    await tester.enterText(fields.at(0), '09:30');
    await tester.tap(find.text('保存'));
    await tester.pump();

    expect(submitCount, 1);
    expect(find.byType(DeviceScheduleDialog), findsOneWidget);
    expect(tester.widget<TextField>(fields.at(0)).controller!.text, '09:30');

    await tester.tap(find.text('保存'));
    await tester.pump();
    expect(submitCount, 2);
  });

  testWidgets('异步保存完成前页面销毁不访问已失效 Navigator', (tester) async {
    final result = Completer<bool>();
    await _open(tester, (_) => result.future);

    await tester.tap(find.text('保存'));
    await tester.pumpWidget(const SizedBox.shrink());
    result.complete(true);
    await tester.pump();

    expect(tester.takeException(), isNull);
  });
}
