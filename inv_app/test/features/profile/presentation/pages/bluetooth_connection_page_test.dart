import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/data/local_cache_database.dart';
import 'package:inv_app/core/platform/app_platform.dart';
import 'package:inv_app/core/services/ble/ble_device_manager.dart';
import 'package:inv_app/core/services/ble/ble_direct_service.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/core/services/storage_service.dart';
import 'package:inv_app/features/profile/presentation/pages/offline_mode_settings_page.dart';
import 'package:mocktail/mocktail.dart';
import 'package:permission_handler/permission_handler.dart';

import '../../../../helpers/mock_providers.dart';
import '../../../../helpers/pump_app.dart';

class _Manager extends Mock implements BleDeviceManager {}

class _DirectService extends Mock implements BleDirectService {}

class _DeviceSession extends Mock implements BleDeviceSession {}

class _LocalCache extends Mock implements LocalCacheDatabase {}

void main() {
  final binding = TestWidgetsFlutterBinding.ensureInitialized();
  const permissions = MethodChannel('flutter.baseflow.com/permissions/methods');
  final discoveryAction =
      find.byKey(const ValueKey('bluetooth-discovery-action'));
  late _Manager manager;
  late _DirectService direct;
  late MockStorageService storage;

  setUp(() {
    getIt.pushNewScope();
    manager = _Manager();
    direct = _DirectService();
    storage = MockStorageService();
    when(() => manager.sessions).thenReturn({});
    when(() => manager.readyPanelFor(any())).thenReturn(null);
    when(() => manager.sessionOf(any())).thenReturn(null);
    when(() => storage.getIsBleAutoConnect()).thenAnswer((_) async => true);
    when(() => storage.getBlePollInterval()).thenAnswer((_) async => 180);
    when(() => storage.getIsOfflineMode()).thenAnswer((_) async => false);
    when(() => storage.getDirectConnectedDevices()).thenAnswer((_) async => {});
    when(() => storage.saveIsBleDirectEnabled(any())).thenAnswer((_) async {});
    when(() => direct.enabled).thenReturn(true);
    when(() => direct.setEnabled(any())).thenAnswer((_) async {});
    when(() => direct.scanResults).thenReturn(const [
      BleDiscoveredDevice(macAddress: '01', name: 'CS_INV_3KU-001'),
      BleDiscoveredDevice(macAddress: '02', name: 'CS_INV_3KU-002'),
    ]);
    when(() => direct.scanResultsStream)
        .thenAnswer((_) => const Stream.empty());
    getIt.registerSingleton<BleDeviceManager>(manager);
    getIt.registerSingleton<BleDirectService>(direct);
    getIt.registerSingleton<StorageService>(storage);
  });
  tearDown(() => getIt.popScope());

  group('Android discovery permissions', () {
    late Map<int, PermissionStatus> statuses;
    late PermissionStatus requestResult;
    late List<List<int>> requests;
    late bool locationEnabled;
    late int settingsOpened;

    setUp(() {
      AppPlatform.debugOverrideOs(AppOs.android);
      statuses = {Permission.location.value: PermissionStatus.denied};
      requestResult = PermissionStatus.denied;
      requests = [];
      locationEnabled = true;
      settingsOpened = 0;
      binding.defaultBinaryMessenger.setMockMethodCallHandler(permissions,
          (call) async {
        switch (call.method) {
          case 'checkPermissionStatus':
            return (statuses[call.arguments] ?? PermissionStatus.granted).index;
          case 'requestPermissions':
            final ids = (call.arguments as List).cast<int>();
            requests.add(ids);
            for (final id in ids) {
              statuses[id] = requestResult;
            }
            return {for (final id in ids) id: requestResult.index};
          case 'checkServiceStatus':
            return locationEnabled ? 1 : 0;
          case 'openAppSettings':
            settingsOpened++;
            return true;
        }
        throw StateError('Unexpected permissions call: ${call.method}');
      });
    });

    tearDown(() {
      AppPlatform.debugOverrideOs(null);
      binding.defaultBinaryMessenger.setMockMethodCallHandler(permissions, null);
    });

    testWidgets('requests location before enabling direct connections',
        (tester) async {
      when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => false);
      statuses[Permission.bluetoothScan.value] = PermissionStatus.denied;
      statuses[Permission.bluetoothConnect.value] = PermissionStatus.denied;
      await pumpMinimalApp(tester, const OfflineModeSettingsPage());

      await tester.tap(discoveryAction);
      await tester.pumpAndSettle();
      expect(requests.single, [
        Permission.location.value,
        Permission.bluetoothScan.value,
        Permission.bluetoothConnect.value,
      ]);
      expect(find.text('需要位置权限'), findsOneWidget);
      verifyNever(() => direct.setEnabled(true));

      requestResult = PermissionStatus.granted;
      await tester.tap(discoveryAction);
      await tester.pumpAndSettle();
      expect(find.text('需要位置权限'), findsNothing);
      verify(() => direct.setEnabled(true)).called(1);
    });

    testWidgets('opens settings after denial and restores a saved direct mode',
        (tester) async {
      when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
      when(() => direct.enabled).thenReturn(false);
      when(() => direct.scanResults).thenReturn(const []);
      requestResult = PermissionStatus.permanentlyDenied;
      await pumpMinimalApp(tester, const OfflineModeSettingsPage());

      expect(requests, isEmpty);
      expect(find.text('需要位置权限'), findsOneWidget);
      await tester.tap(discoveryAction);
      await tester.pumpAndSettle();
      verifyNever(() => direct.setEnabled(true));
      verifyNever(() => direct.rescan());
      await tester.tap(find.text('系统设置'));
      await tester.pumpAndSettle();
      expect(settingsOpened, 1);

      statuses[Permission.location.value] = PermissionStatus.granted;
      await tester.tap(discoveryAction);
      await tester.pumpAndSettle();
      expect(find.text('需要位置权限'), findsNothing);
      verify(() => direct.setEnabled(true)).called(1);
    });

    testWidgets('waits for location services before rescanning', (tester) async {
      when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
      statuses.clear();
      locationEnabled = false;
      await pumpMinimalApp(tester, const OfflineModeSettingsPage());
      expect(find.text('请先开启位置服务(GPS)'), findsOneWidget);
      await tester.tap(discoveryAction);
      await tester.pumpAndSettle();
      verifyNever(() => direct.rescan());

      locationEnabled = true;
      await tester.tap(discoveryAction);
      await tester.pumpAndSettle();
      expect(find.text('请先开启位置服务(GPS)'), findsNothing);
      expect(requests, isEmpty);
      verify(() => direct.rescan()).called(1);
    });
  });

  testWidgets(
      'target connection only shows the matching device and a scan action',
      (tester) async {
    tester.view.physicalSize = const Size(320, 720);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
    await pumpMinimalApp(
      tester,
      const OfflineModeSettingsPage(expectedSn: '3KU-001'),
    );

    expect(find.text('目标设备'), findsOneWidget);
    expect(find.text('3KU-002'), findsNothing);
    expect(find.text('连接设备').hitTestable(), findsOneWidget);
    expect(find.byType(SwitchListTile), findsOneWidget);
    await tester.tap(find.byKey(const ValueKey('bluetooth-discovery-action')));
    await tester.pumpAndSettle();
    verify(() => direct.rescan()).called(1);
    expect(tester.takeException(), isNull);
  });

  testWidgets(
      'Bluetooth off exposes the enable action and hides discovered rows',
      (tester) async {
    when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => false);
    await pumpMinimalApp(tester, const OfflineModeSettingsPage());
    expect(find.text('蓝牙直连已关闭'), findsOneWidget);
    expect(find.text('开启蓝牙直连').hitTestable(), findsOneWidget);
    expect(find.text('3KU-001'), findsNothing);
  });

  testWidgets('compact discovery row opens only the selected device',
      (tester) async {
    when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
    when(() => manager.connectDevice('02', autoReconnect: false)).thenThrow(
      const BleCommandException('NOT_READY', 'Device not ready'),
    );
    await pumpMinimalApp(tester, const OfflineModeSettingsPage());

    expect(find.byTooltip('连接设备'), findsNWidgets(2));
    await tester.tap(find.text('3KU-002'));
    await tester.pumpAndSettle();

    verify(() => manager.connectDevice('02', autoReconnect: false)).called(1);
    verifyNever(() => manager.connectDevice('01', autoReconnect: false));
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
  });

  testWidgets('discovery loads model thumbnails and keeps an unknown fallback',
      (tester) async {
    when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
    when(() => direct.scanResults).thenReturn(const [
      BleDiscoveredDevice(macAddress: '01', name: 'CS_INV_3KU-001'),
      BleDiscoveredDevice(macAddress: '02', name: 'CS-INV-6KU-002'),
      BleDiscoveredDevice(macAddress: '03', name: 'CS_INV_H1CNA0013500001O'),
    ]);
    await pumpMinimalApp(tester, const OfflineModeSettingsPage());

    expect(_thumbnailFor(tester, '01'), 'assets/images/inverter_3ku.webp');
    expect(_thumbnailFor(tester, '02'), 'assets/images/inverter_6ku.webp');
    expect(_thumbnailFor(tester, '03'), 'assets/images/inverter_thumbnail.png');
    expect(tester.takeException(), isNull);
  });

  testWidgets('shows cached models by SN and updates from a connected panel',
      (tester) async {
    const sn = 'H1CNA0013500001O';
    final cache = _LocalCache();
    when(() => cache.loadDevices()).thenAnswer(
      (_) async => [
        {'sn': sn, 'model': 'PWR2KH12H1'},
      ],
    );
    getIt.registerSingleton<LocalCacheDatabase>(cache);
    final session = _DeviceSession();
    final panelInfo = Completer<Map<String, dynamic>>();
    when(() => session.sn).thenReturn(sn);
    when(() => session.state).thenReturn(BleDeviceState.ready);
    when(() => session.supportsPanelApi).thenReturn(true);
    when(() => session.isOtaInProgress).thenReturn(false);
    when(() => session.sendCommand('panel_info', const {}))
        .thenAnswer((_) => panelInfo.future);
    when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
    const devices = [
      BleDiscoveredDevice(macAddress: '01', name: 'CS_INV_$sn'),
      BleDiscoveredDevice(macAddress: '02', name: 'CS_INV_H1CNA0013500002W'),
    ];
    final scanUpdates = StreamController<List<BleDiscoveredDevice>>();
    addTearDown(scanUpdates.close);
    when(() => direct.scanResults).thenReturn(devices);
    when(() => direct.scanResultsStream).thenAnswer((_) => scanUpdates.stream);

    await pumpMinimalApp(tester, const OfflineModeSettingsPage());
    expect(_thumbnailFor(tester, '01'), 'assets/images/inverter_2ku.webp');
    expect(_thumbnailFor(tester, '02'), 'assets/images/inverter_thumbnail.png');

    when(() => manager.sessionOf('01')).thenReturn(session);
    scanUpdates.add(devices);
    await tester.pump();
    panelInfo.complete({'model': '12KU', 'count': 0, 'context': 1});
    await tester.pumpAndSettle();
    expect(_thumbnailFor(tester, '01'), 'assets/images/inverter_12ku.webp');
    verify(() => session.sendCommand('panel_info', const {})).called(1);
    expect(tester.takeException(), isNull);
  });

  testWidgets('can use the target model before connecting to an opaque SN',
      (tester) async {
    const sn = 'H1CNA0013500001O';
    when(() => storage.getIsBleDirectEnabled()).thenAnswer((_) async => true);
    when(() => direct.scanResults).thenReturn(const [
      BleDiscoveredDevice(macAddress: '01', name: 'CS_INV_$sn'),
    ]);

    await pumpMinimalApp(
      tester,
      const OfflineModeSettingsPage(
        expectedSn: sn,
        expectedModel: 'CS-L10-6K2',
      ),
    );
    expect(_thumbnailFor(tester, '01'), 'assets/images/inverter_6k2.webp');
    expect(tester.takeException(), isNull);
  });
}

String _thumbnailFor(WidgetTester tester, String mac) {
  final image = tester.widget<Image>(
    find.descendant(
      of: find.byKey(ValueKey(mac)),
      matching: find.byType(Image),
    ),
  );
  final resized = image.image as ResizeImage;
  return (resized.imageProvider as AssetImage).assetName;
}
