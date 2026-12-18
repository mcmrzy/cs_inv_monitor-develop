import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

class PanelCompanion {
  static const _channel = MethodChannel('com.csergy.app1/panel_companion');

  static Future<void> setEnabled(bool enabled) =>
      _invoke('setEnabled', {'enabled': enabled});

  static Future<void> enroll(String address) =>
      _invoke('enroll', {'address': address});

  static Future<void> forget(String address) =>
      _invoke('forget', {'address': address});

  static Future<void> _invoke(
    String method,
    Map<String, Object> arguments,
  ) async {
    if (kIsWeb || defaultTargetPlatform != TargetPlatform.android) return;
    try {
      await _channel.invokeMethod<bool>(method, arguments);
    } on MissingPluginException {
      // The BLE feature can run in tests and on builds without this channel.
    } on PlatformException catch (error) {
      debugPrint('Panel companion $method failed: ${error.code}');
    }
  }
}
