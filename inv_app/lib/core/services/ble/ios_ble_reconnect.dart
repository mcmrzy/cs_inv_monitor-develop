import 'dart:async';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter_blue_ultra/flutter_blue_ultra.dart' as fbu;
import 'package:flutter_blue_ultra/flutter_blue_ultra_accessory_setup.dart';

import 'ble_device_manager.dart';

bool get isIosBle => !kIsWeb && defaultTargetPlatform == TargetPlatform.iOS;

bool get hasIosAccessorySetup {
  if (!isIosBle || !Platform.isIOS) return false;
  final version = RegExp(r'\b(\d+)\.\d+')
      .firstMatch(Platform.operatingSystemVersion);
  return (int.tryParse(version?.group(1) ?? '') ?? 0) >= 18;
}

Future<void> configureIosBleRestoration() async {
  if (!isIosBle) return;
  await fbu.FlutterBlueUltra.setOptions(
    restoreState: true,
    showPowerAlert: false,
  );
}

/// Use the same Core Bluetooth manager as foreground connections. Keeping a
/// native pending connection allows iOS to find a known panel without a timer.
class IosBleReconnect {
  IosBleReconnect(this._manager);

  final BleDeviceManager _manager;
  final _subscriptions =
      <String, StreamSubscription<fbu.BluetoothConnectionState>>{};
  Future<void> _queue = Future<void>.value();
  Set<String> _desired = const {};

  bool owns(String address) => _subscriptions.containsKey(address);

  Future<void> synchronize(Set<String> bluetoothIds) {
    if (!isIosBle) return Future<void>.value();
    _desired = Set<String>.of(bluetoothIds);
    return _queue = _queue.then((_) async {
      final removed = _subscriptions.keys.where((id) => !_desired.contains(id));
      for (final id in removed.toList()) {
        await _subscriptions.remove(id)?.cancel();
        try {
          await fbu.BluetoothDevice.fromId(id).disconnect(queue: false);
        } catch (e) {
          debugPrint('[BLE] iOS cancel pending connection failed: $e');
        }
      }
      for (final id in _desired.toList()) {
        if (_subscriptions.containsKey(id) || !_desired.contains(id)) continue;
        final device = fbu.BluetoothDevice.fromId(id);
        _subscriptions[id] = device.connectionState.listen((state) {
          if (state == fbu.BluetoothConnectionState.connected &&
              _desired.contains(id)) {
            unawaited(_adoptConnection(id));
          }
        });
        try {
          await device.connect(autoConnect: true, mtu: null);
        } catch (e) {
          await _subscriptions.remove(id)?.cancel();
          debugPrint('[BLE] iOS could not arm reconnect: $e');
        }
      }
    });
  }

  Future<void> _adoptConnection(String id) async {
    try {
      await _manager.connectDevice(id, autoReconnect: false);
    } catch (e) {
      // The session teardown can remove the plugin's auto-connect registration.
      // Let the discovery path try again instead of treating it as armed.
      if (!fbu.BluetoothDevice.fromId(id).isAutoConnectEnabled) {
        await _subscriptions.remove(id)?.cancel();
      }
      debugPrint('[BLE] iOS restored connection could not open a session: $e');
    }
  }
}

/// Keep the AccessorySetupKit session alive so authorizations can be reused.
class IosPanelAccessoryPicker {
  IosPanelAccessoryPicker._();

  static final instance = IosPanelAccessoryPicker._();
  FlutterAccessorySetup? _setup;
  String? _pendingId;

  Future<String?> selectPanel() async {
    if (_pendingId != null) return _pendingId;
    final setup = await _getActiveSession();
    final current = await setup.getAccessories();
    final known =
        current.map((accessory) => accessory.bluetoothIdentifier).toSet();
    final dismissed = Completer<void>();
    final events = setup.eventStream.listen((event) {
      if (event.type == AccessoryEventType.pickerDidDismiss &&
          !dismissed.isCompleted) {
        dismissed.complete();
      }
    });
    try {
      await setup.showPickerForDevice(
        'CSERGY',
        'assets/images/brand_logo.png',
        BleCtProtocol.provisioningServiceUuid.toUpperCase(),
      );
      await dismissed.future.timeout(const Duration(seconds: 90));
    } on NativeCodeError catch (error) {
      if (error.domain == 'ASErrorDomain' && error.code == 700) return null;
      rethrow;
    } finally {
      await events.cancel();
    }
    final added = (await setup.getAccessories())
        .where((accessory) => accessory.state == AccessoryState.authorized)
        .map((accessory) => accessory.bluetoothIdentifier)
        .whereType<String>()
        .where((id) => !known.contains(id))
        .toList(growable: false);
    _pendingId = added.length == 1 ? added.single : null;
    return _pendingId;
  }

  void clearSelection() => _pendingId = null;

  Future<FlutterAccessorySetup> _getActiveSession() async {
    final existing = _setup;
    if (existing != null) return existing;
    final setup = FlutterAccessorySetup();
    final activated = setup.eventStream
        .firstWhere((event) => event.type == AccessoryEventType.activated)
        .timeout(const Duration(seconds: 10));
    try {
      await setup.activate();
      await activated;
      _setup = setup;
      return setup;
    } catch (_) {
      activated.ignore();
      setup.dispose();
      rethrow;
    }
  }
}
