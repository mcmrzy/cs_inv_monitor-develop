import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

import '../config/app_config.dart';

class AndroidAppUpdate {
  static const _channel = MethodChannel('csergy/app_updates');

  static Future<void> initialize() async {
    if (kIsWeb || defaultTargetPlatform != TargetPlatform.android) return;
    try {
      await _channel.invokeMethod<void>('initialize', _settings());
    } on PlatformException catch (error) {
      debugPrint('Android app update scheduling failed: ${error.code}');
    }
  }

  static Future<({bool download, bool install, bool supportsSilent})>
      preferences() async {
    final data = await _channel.invokeMapMethod<String, bool>('preferences');
    return (
      download: data?['auto_download'] == true,
      install: data?['auto_install'] == true,
      supportsSilent: data?['supports_silent'] == true,
    );
  }

  static Future<void> configure({
    required bool download,
    required bool install,
  }) => _channel.invokeMethod<void>('configure', {
    ..._settings(),
    'auto_download': download,
    'auto_install': install,
  });

  static Map<String, Object> _settings() {
    final base = AppConfig.apiBaseUrl.replaceFirst(RegExp(r'/+$'), '');
    final hosts = <String>{
      Uri.tryParse(base)?.host ?? '',
      Uri.tryParse(AppConfig.frontendBaseUrl)?.host ?? '',
      ...AppConfig.trustedDownloadHosts.split(',').map((host) => host.trim()),
    }..remove('');
    return {
      'check_url': '$base/ota/app/check',
      'hosts': hosts.toList(),
    };
  }

  static Future<String?> preparedPath(int version, String hash, int size) =>
      _channel.invokeMethod<String>('preparedPath', {
        'version': version,
        'file_sha256': hash.toLowerCase(),
        'file_size': size,
      });

  static Future<bool> matchesBase(int version, String hash) async =>
      await _channel.invokeMethod<bool>('baseMatches', {
        'base_version': version,
        'base_sha256': hash,
      }) ??
      false;

  static Future<void> applyDelta({
    required String patchPath,
    required String targetPath,
    required String baseHash,
    required String patchHash,
    required int patchSize,
    required int targetSize,
  }) =>
      _channel.invokeMethod<void>('applyDelta', {
        'patch_path': patchPath,
        'target_path': targetPath,
        'base_sha256': baseHash,
        'patch_sha256': patchHash,
        'patch_size': patchSize,
        'target_size': targetSize,
      });

  static Future<String?> tryInstall(String path, int version, String hash) =>
      _channel.invokeMethod<String>('tryInstall', {
        'file_path': path,
        'version': version,
        'file_sha256': hash.toLowerCase(),
      });
}
