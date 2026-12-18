import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:flutter_screenutil/flutter_screenutil.dart';
import 'package:inv_app/core/data/alarm_code_mapping.dart';
import 'package:inv_app/core/services/ble/ble_device_manager.dart';
import 'package:inv_app/features/device/presentation/pages/modbus_panel_aux_page.dart';
import 'package:inv_app/features/device/presentation/pages/modbus_panel_page.dart';

class _PanelSession implements BleDeviceSession {
  _PanelSession({this.multipleCategories = false});

  final bool multipleCategories;
  final states = StreamController<BleDeviceState>.broadcast();
  BleDeviceState connectionState = BleDeviceState.ready;
  int value = 24;
  Future<void>? secondSettingGate;
  bool writeObserved = true;
  bool inverterOn = true;
  bool powerResultMissing = false;
  bool bothPowerActionsAllowed = false;
  int telemetryFailuresRemaining = 0;
  int settingFailuresRemaining = 0;
  int telemetryReads = 0;
  int settingReads = 0;
  int statusReads = 0;
  final writes = <Map<String, dynamic>>[];
  final sample = <String, dynamic>{
    'device_sn': 'PANEL-3KU',
    'online': true,
    'age_ms': 0,
    'updated_at': '2026-11-12T07:00:00Z',
    'pv': {'pv_power': 1860, 'pv_voltage': 185.6},
    'ac': {'power': 1250, 'frequency': 50},
    'battery': {'soc': 72, 'charge_state': 'charging'},
  };

  @override
  String get sn => 'PANEL-3KU';
  @override
  String get macAddress => '00:00:00:00:00:01';
  @override
  String get connectionSessionId => 'local-session';
  @override
  bool get supportsPanelApi => true;
  @override
  bool get isOtaInProgress => false;
  @override
  BleDeviceState get state => connectionState;
  @override
  Stream<BleDeviceState> get stateStream => states.stream;
  @override
  Stream<Map<String, dynamic>> get telemetry => const Stream.empty();

  @override
  Future<Map<String, dynamic>> readTelemetrySnapshot() async {
    telemetryReads++;
    if (telemetryFailuresRemaining > 0) {
      telemetryFailuresRemaining--;
      throw TimeoutException('Temporary BLE read timeout');
    }
    return sample;
  }

  @override
  Future<Map<String, dynamic>> sendCommand(
    String action, [
    Map<String, dynamic> params = const {},
  ]) async {
    switch (action) {
      case 'panel_setting':
        settingReads++;
        if (settingFailuresRemaining > 0) {
          settingFailuresRemaining--;
          throw TimeoutException('Temporary BLE parameter read timeout');
        }
        if (multipleCategories && params['index'] == 1) {
          await secondSettingGate;
          return {
            'id': 'panel_4112',
            'label': 'Output frequency',
            'group': 'Output',
            'access': 1,
            'value': 50,
            'text': '50 Hz',
            'context': 1,
          };
        }
        return {
          'id': 'panel_4101',
          'label': 'Charging current',
          'group': 'Battery',
          'access': 0,
          'value': value,
          'text': '$value A',
          'context': 1,
        };
      case 'panel_step':
        return {'value': 25, 'text': '25 A', 'context': 1};
      case 'set_param':
        writes.add(Map<String, dynamic>.from(params));
        if (powerResultMissing && params['param_id'] == 'panel_4123') {
          inverterOn = false;
          throw TimeoutException('Missing Bluetooth result');
        }
        if (!writeObserved) return {'submitted': true, 'observed': false};
        value = params['value'] as int;
        if (params['param_id'] == 'panel_4123' && value != 0) {
          inverterOn = value == 1;
        }
        return {'observed': true, 'value': value};
      default:
        statusReads++;
        return {
          'model': bothPowerActionsAllowed ? '6KU' : '3KU',
          'count': multipleCategories ? 2 : 1,
          'online': true,
          'context': 1,
          'confirmed': true,
          'power_on': bothPowerActionsAllowed || !inverterOn,
          'power_off': bothPowerActionsAllowed || inverterOn,
        };
    }
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void main() {
  test('grid labels preserve historical wire IDs and exclude other alarms', () {
    expect(AlarmCodeMapping.gridWarningLabel(0x4a06), isNull);
    expect(AlarmCodeMapping.gridWarningLabel(0x4a0c), isNull);
    expect(AlarmCodeMapping.gridWarningLabel(0x490b), isNull);
    for (var i = 0; i < 5; i++) {
      expect(AlarmCodeMapping.gridWarningLabel(18951 + i), 'W${33 + i}');
      expect(AlarmCodeMapping.getEntry(18951 + i)?.code, 18951 + i);
    }
  });
  for (final bit in [7, 8, 9, 10, 11, null]) {
    testWidgets('panel grid warning bit $bit and legacy firmware', (tester) async {
      await tester.pumpWidget(
        ScreenUtilInit(
          builder: (_, __) => MaterialApp(
            home: ModbusPanelStatusPage(
              kind: ModbusPanelStatusKind.alarms,
              sendCommand: (action, params) async {
                expect(action, 'panel_alarms');
                return {
                  'valid': 15,
                  'fresh': 15,
                  'model': '3KU',
                  if (bit != null) 'panel_warn': 1 << bit,
                };
              },
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      final expected = switch (bit) {
        7 => 'Grid undervoltage',
        8 => 'Grid overvoltage',
        9 => 'Grid power lost',
        10 => 'Grid underfrequency',
        11 => 'Grid overfrequency',
        _ => 'No active alarms',
      };
      expect(find.text(expected), findsOneWidget);
      if (bit != null) {
        expect(find.text('No active alarms'), findsNothing);
        expect(find.textContaining('W${26 + bit} ·'), findsOneWidget);
        expect(find.textContaining('4A0'), findsNothing);
      }
      await tester.pumpWidget(const SizedBox.shrink());
    });
  }

  testWidgets('parallel 6KU configuration is editable in connection settings',
      (tester) async {
    await tester.pumpWidget(ScreenUtilInit(
      builder: (_, __) => MaterialApp(
        home: ModbusPanelStatusPage(
          kind: ModbusPanelStatusKind.diagnostics,
          sendCommand: (_, __) async => {
            'model': '6KU Parallel',
            'detected': '6KU Parallel',
            'profile': 2,
            'context': 1,
            'address': 1,
            'baud': 9600,
            'parity': 0,
            'online': true,
          },
        ),
      ),
    ),);
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(
      find.text('Edit connection configuration').hitTestable(),
      120,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.text('Edit connection configuration'));
    await tester.pumpAndSettle();
    expect(find.text('6KU (parallel)'), findsOneWidget);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  for (final (stayConnected, powerResultMissing) in [
    (true, false),
    (false, false),
    (true, true),
  ]) {
    testWidgets(
        'power button waits for confirmation '
        'connected=$stayConnected resultMissing=$powerResultMissing',
        (tester) async {
      final session = _PanelSession()..powerResultMissing = powerResultMissing;
      await tester.pumpWidget(ScreenUtilInit(
        builder: (_, __) =>
            MaterialApp(home: ModbusPanelPage(session: session)),
      ),);
      await tester.pumpAndSettle();
      await tester.tap(find.text('Device'));
      await tester.pumpAndSettle();
      final start = find.widgetWithText(FilledButton, 'Start');
      final stop = find.widgetWithText(FilledButton, 'Stop');
      expect(start, findsNothing);
      expect(tester.widget<FilledButton>(stop).onPressed, isNotNull);
      await tester.tap(stop);
      await tester.pumpAndSettle();
      expect(session.writes, isEmpty);
      expect(find.byType(AlertDialog), findsOneWidget);
      if (!stayConnected) {
        session.connectionState = BleDeviceState.disconnected;
        session.states.add(BleDeviceState.disconnected);
        await tester.pumpAndSettle();
      }
      final earlierReads = session.statusReads;
      await tester.tap(find.widgetWithText(FilledButton, 'Stop inverter'));
      await tester.pumpAndSettle();
      expect(
        session.writes,
        stayConnected ? [containsPair('param_id', 'panel_4123')] : isEmpty,
      );
      if (stayConnected) {
        expect(session.writes.single['value'], 2);
        expect(start, findsOneWidget);
        expect(stop, findsNothing);
        expect(session.statusReads, greaterThan(earlierReads));
      }
      if (powerResultMissing) {
        expect(find.textContaining('Power result unconfirmed.'), findsOneWidget);
        expect(find.text('Verified by readback'), findsNothing);
      }
      await tester.pumpWidget(const SizedBox.shrink());
      await session.states.close();
    });
  }

  for (final (state, voltage, age, expected) in [
    ('standby', 0, 0, 'Start'),
    ('off', 0, 0, 'Start'),
    ('grid', 230, 0, 'Stop'),
    ('battery', 260, 0, 'Stop'),
    ('grid', 0, 0, null),
    ('fault', 230, 0, null),
    ('standby', null, 0, null),
    ('standby', 0, 8000, null),
  ]) {
    testWidgets('legacy power flags with $state, $voltage V, age $age ms',
        (tester) async {
      final session = _PanelSession()..bothPowerActionsAllowed = true;
      session.sample['age_ms'] = age;
      session.sample['ac'] = {'voltage': voltage};
      session.sample['sys_status'] = {'state': state};
      await tester.pumpWidget(ScreenUtilInit(
        builder: (_, __) =>
            MaterialApp(home: ModbusPanelPage(session: session)),
      ),);
      await tester.pumpAndSettle();
      await tester.tap(find.text('Device'));
      await tester.pumpAndSettle();
      final start = find.widgetWithText(FilledButton, 'Start');
      final stop = find.widgetWithText(FilledButton, 'Stop');
      expect(start, expected == 'Start' ? findsOneWidget : findsNothing);
      expect(stop, expected == 'Stop' ? findsOneWidget : findsNothing);
      expect(session.writes, isEmpty);
      if (expected != null) {
        final action = expected == 'Start' ? start : stop;
        expect(tester.widget<FilledButton>(action).onPressed, isNotNull);
        await tester.tap(action);
        await tester.pumpAndSettle();
        expect(session.writes, isEmpty);
        final confirm = find.widgetWithText(FilledButton, '$expected inverter');
        await tester.tap(confirm);
        await tester.pumpAndSettle();
        expect(session.writes.single['param_id'], 'panel_4123');
        expect(session.writes.single['value'], expected == 'Start' ? 1 : 2);
      } else {
        final unavailable =
            find.widgetWithText(FilledButton, 'Power state unknown');
        expect(tester.widget<FilledButton>(unavailable).onPressed, isNull);
        expect(find.textContaining('Check the operating state'), findsOneWidget);
      }
      await tester.pumpWidget(const SizedBox.shrink());
      await session.states.close();
    });
  }

  testWidgets('a single BLE read timeout recovers without a communication error',
      (tester) async {
    final session = _PanelSession()
      ..telemetryFailuresRemaining = 1
      ..settingFailuresRemaining = 1;
    await tester.pumpWidget(ScreenUtilInit(
      builder: (_, __) => MaterialApp(
        home: ModbusPanelPage(session: session, startInSettings: true),
      ),
    ),);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 300));
    await tester.pumpAndSettle();
    expect(session.telemetryReads, 2);
    expect(session.settingReads, 2);
    expect(find.textContaining('Communication failed'), findsNothing);
    expect(find.text('Battery'), findsOneWidget);
    expect(session.writes, isEmpty);
    await tester.pumpWidget(const SizedBox.shrink());
    await session.states.close();
  });

  testWidgets('metrics show the first batch while the next batch is pending',
      (tester) async {
    var second = Completer<Map<String, dynamic>>();
    var voltage = '230 V';
    await tester.pumpWidget(
      ScreenUtilInit(
        builder: (_, __) => MaterialApp(
          home: ModbusPanelStatusPage(
            kind: ModbusPanelStatusKind.metrics,
            sendCommand: (_, params) async => params['offset'] == 4
                ? second.future
                : {
                    'next': 4,
                    'rows': [
                      ['Grid voltage', voltage],
                    ],
                  },
          ),
        ),
      ),
    );
    await tester.pump();
    expect(find.text('230 V'), findsOneWidget);
    expect(find.byType(LinearProgressIndicator), findsOneWidget);
    second.complete({
      'rows': [
        ['Load', '800 W'],
      ],
    });
    await tester.pumpAndSettle();
    expect(find.text('230 V'), findsOneWidget);
    expect(find.text('800 W'), findsOneWidget);
    expect(find.byType(LinearProgressIndicator), findsNothing);

    second = Completer<Map<String, dynamic>>();
    voltage = '231 V';
    await tester.pump(const Duration(seconds: 3));
    await tester.pump();
    expect(find.text('230 V'), findsNothing);
    expect(find.text('231 V'), findsOneWidget);
    expect(find.text('800 W'), findsOneWidget);
    second.completeError(TimeoutException('Slow panel'));
    await tester.pumpAndSettle();
    expect(find.textContaining('The panel did not respond'), findsOneWidget);
    expect(find.text('231 V'), findsOneWidget);
    expect(find.text('800 W'), findsOneWidget);
    expect(find.text('Last reading'), findsNWidgets(2));
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('full readings switch category without showing another group',
      (tester) async {
    final battery = Completer<Map<String, dynamic>>();
    await tester.pumpWidget(ScreenUtilInit(
      builder: (_, __) => MaterialApp(
          home: ModbusPanelStatusPage(
        kind: ModbusPanelStatusKind.metrics,
        sendCommand: (_, params) async => params['page'] == 1
            ? battery.future
            : {
                'rows': [
                  ['Grid voltage', '230 V'],
                ],
              },
      ),),
    ),);
    await tester.pumpAndSettle();
    expect(find.text('230 V'), findsOneWidget);
    await tester.tap(find.widgetWithText(ChoiceChip, 'Battery and charging'));
    await tester.pump();
    expect(find.text('230 V'), findsNothing);
    battery.complete({
      'rows': [
        ['Battery voltage', '25.8 V*'],
      ],
    });
    await tester.pumpAndSettle();
    expect(find.text('25.8 V'), findsOneWidget);
    expect(find.text('Last reading'), findsOneWidget);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('device page switches from parameters to Bluetooth settings',
      (tester) async {
    final session = _PanelSession();
    await tester.pumpWidget(ScreenUtilInit(
        builder: (_, __) =>
            MaterialApp(home: ModbusPanelPage(session: session)),),);
    await tester.pumpAndSettle();

    expect(find.text('3KU'), findsOneWidget);
    expect(find.text('1,860 W'), findsWidgets);
    expect(find.textContaining('Live Bluetooth data'), findsOneWidget);
    await tester.tap(find.text('Settings'));
    await tester.pumpAndSettle();
    expect(find.text('Inverter settings'), findsOneWidget);
    expect(find.text('Charging current'), findsOneWidget);
    expect(find.text('Read device'), findsOneWidget);
    expect(find.text('1,860 W'), findsNothing);
    await tester.tap(find.text('Device'));
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(
      find.text('Wi-Fi setup').hitTestable(),
      120,
      scrollable: find
          .descendant(
            of: find.byType(ListView),
            matching: find.byType(Scrollable),
          )
          .first,
    );
    expect(find.text('Wi-Fi setup'), findsOneWidget);

    await tester.pumpWidget(const SizedBox.shrink());
    await session.states.close();
  });

  for (final observed in [true, false]) {
    testWidgets(
        'Bluetooth settings distinguish readback from submission $observed',
        (tester) async {
      final session = _PanelSession()..writeObserved = observed;
      await tester.pumpWidget(ScreenUtilInit(
        builder: (_, __) => MaterialApp(
          home: ModbusPanelPage(session: session, startInSettings: true),
        ),
      ),);
      await tester.pumpAndSettle();
      await tester.scrollUntilVisible(
        find.text('Charging current').hitTestable(),
        120,
        scrollable: find
            .descendant(
              of: find.byType(ListView),
              matching: find.byType(Scrollable),
            )
            .first,
      );
      await tester.tap(find.text('Charging current'));
      await tester.pumpAndSettle();
      final dialog = find.byType(AlertDialog);
      expect(find.descendant(of: dialog, matching: find.text('Current value')),
          findsOneWidget,);
      await tester.tap(find.byTooltip('Increase'));
      await tester.pumpAndSettle();
      expect(find.descendant(of: dialog, matching: find.text('Target value')),
          findsOneWidget,);
      expect(find.descendant(of: dialog, matching: find.text('25 A')),
          findsOneWidget,);
      await tester.tap(find.text('Apply'));
      await tester.pumpAndSettle();
      expect(
          find.text(observed ? 'Verified by readback' : 'Accepted by inverter'),
          findsOneWidget,);
      expect(
          find.descendant(
              of: dialog, matching: find.text(observed ? '25 A' : '24 A'),),
          findsOneWidget,);
      await tester.pumpWidget(const SizedBox.shrink());
      await session.states.close();
    });
  }

  testWidgets(
      'a disconnect retains measurements and labels them as last readings',
      (tester) async {
    final session = _PanelSession();
    await tester.pumpWidget(ScreenUtilInit(
        builder: (_, __) =>
            MaterialApp(home: ModbusPanelPage(session: session)),),);
    await tester.pumpAndSettle();

    session.connectionState = BleDeviceState.disconnected;
    session.states.add(BleDeviceState.disconnected);
    await tester.pumpAndSettle();
    expect(find.text('1,860 W'), findsWidgets);
    expect(find.textContaining('Last readings'), findsOneWidget);
    expect(find.textContaining('Live Bluetooth data'), findsNothing);

    await tester.pumpWidget(const SizedBox.shrink());
    await session.states.close();
  });

  testWidgets('the settings entry works on a narrow screen with larger text',
      (tester) async {
    final session = _PanelSession();
    tester.view.physicalSize = const Size(320, 740);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    await tester.pumpWidget(
      ScreenUtilInit(
        builder: (_, __) => MaterialApp(
          builder: (context, child) => MediaQuery(
            data: MediaQuery.of(context)
                .copyWith(textScaler: const TextScaler.linear(1.5)),
            child: child!,
          ),
          home: ModbusPanelPage(session: session, startInSettings: true),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Inverter settings'), findsOneWidget);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox.shrink());
    await session.states.close();
  });

  testWidgets('Bluetooth settings focus one category and search across groups',
      (tester) async {
    final session = _PanelSession(multipleCategories: true);
    await tester.pumpWidget(
      ScreenUtilInit(
        builder: (_, __) => MaterialApp(
          home: ModbusPanelPage(session: session, startInSettings: true),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Parameter categories'), findsOneWidget);
    expect(find.text('Charging current'), findsNothing);
    await tester.tap(find.text('Battery'));
    await tester.pumpAndSettle();
    expect(find.text('Charging current'), findsOneWidget);
    expect(find.text('Output frequency'), findsNothing);

    await tester.tap(find.text('All categories'));
    await tester.pumpAndSettle();
    expect(find.text('Output'), findsOneWidget);
    await tester.enterText(find.byType(TextField), 'frequency');
    await tester.pumpAndSettle();
    expect(find.text('Output frequency'), findsOneWidget);
    expect(find.text('Charging current'), findsNothing);
    expect(session.writes, isEmpty);
    expect(tester.takeException(), isNull);

    await tester.pumpWidget(const SizedBox.shrink());
    await session.states.close();
  });

  testWidgets('partial settings can be browsed and searched before completion',
      (tester) async {
    final pending = Completer<void>();
    final session = _PanelSession(multipleCategories: true)
      ..secondSettingGate = pending.future;
    addTearDown(session.states.close);
    await tester.pumpWidget(
      ScreenUtilInit(
        builder: (_, __) => MaterialApp(
          home: ModbusPanelPage(session: session, startInSettings: true),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Reading 1/2'), findsOneWidget);
    expect(find.text('Parameter categories'), findsOneWidget);
    expect(find.textContaining('Charging current'), findsOneWidget);
    expect(find.text('Output'), findsNothing);
    await tester.tap(find.text('Battery'));
    await tester.pumpAndSettle();
    expect(find.text('24 A'), findsOneWidget);
    final row = find.widgetWithText(ListTile, 'Charging current');
    expect(tester.widget<ListTile>(row).onTap, isNull);
    await tester.enterText(find.byType(TextField), 'frequency');
    await tester.pumpAndSettle();
    expect(find.text('No matching settings'), findsNothing);
    pending.complete();
    await tester.pumpAndSettle();
    expect(find.text('Output frequency'), findsOneWidget);
    await tester.enterText(find.byType(TextField), '');
    await tester.pumpAndSettle();
    expect(find.text('24 A'), findsOneWidget);
    expect(tester.widget<ListTile>(row).onTap, isNotNull);
    expect(session.writes, isEmpty);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  for (final changed in [false, true]) {
    testWidgets('partial settings after a read failure, context changed: $changed',
        (tester) async {
      final pending = Completer<void>();
      final session = _PanelSession(multipleCategories: true)
        ..secondSettingGate = pending.future;
      addTearDown(session.states.close);
      await tester.pumpWidget(
        ScreenUtilInit(
          builder: (_, __) => MaterialApp(
            home: ModbusPanelPage(session: session, startInSettings: true),
          ),
        ),
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('Battery'));
      await tester.pumpAndSettle();
      pending.completeError(
        BleCommandException(changed ? 'CONTEXT_CHANGED' : 'NOT_READY', 'Read'),
      );
      await tester.pumpAndSettle();
      expect(find.text('24 A'), changed ? findsNothing : findsOneWidget);
      if (!changed) {
        final row = find.widgetWithText(ListTile, 'Charging current');
        expect(tester.widget<ListTile>(row).onTap, isNull);
      }
      session.secondSettingGate = null;
      await tester.tap(find.text('Read device'));
      await tester.pumpAndSettle();
      if (changed) {
        await tester.tap(find.text('Battery'));
        await tester.pumpAndSettle();
      }
      expect(find.text('24 A'), findsOneWidget);
      expect(session.writes, isEmpty);
      await tester.pumpWidget(const SizedBox.shrink());
    });
  }

  testWidgets('rereading settings updates each value in the current category',
      (tester) async {
    final session = _PanelSession(multipleCategories: true);
    await tester.pumpWidget(
      ScreenUtilInit(
        builder: (_, __) => MaterialApp(
          home: ModbusPanelPage(session: session, startInSettings: true),
        ),
      ),
    );
    addTearDown(session.states.close);
    await tester.pumpAndSettle();
    await tester.tap(find.text('Battery'));
    await tester.pumpAndSettle();

    final read = find.widgetWithText(OutlinedButton, 'Read device');
    final position = tester.getRect(read);
    final pending = Completer<void>();
    session.secondSettingGate = pending.future;
    session.value = 27;
    await tester.tap(read);
    await tester.pump();

    expect(find.text('24 A'), findsNothing);
    expect(find.text('27 A'), findsOneWidget);
    expect(tester.getRect(read), position);
    expect(tester.widget<OutlinedButton>(read).onPressed, isNull);

    pending.complete();
    await tester.pumpAndSettle();
    expect(find.text('24 A'), findsNothing);
    expect(find.text('27 A'), findsOneWidget);
    expect(tester.getRect(read), position);
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
