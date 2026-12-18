import 'package:dio/dio.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:package_info_plus/package_info_plus.dart';

import 'package:inv_app/core/config/app_config.dart';
import 'package:inv_app/core/services/android_app_update.dart';
import 'package:inv_app/core/services/app_update_service.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  late AppUpdateService service;

  setUp(() {
    service = AppUpdateService(Dio());
  });

  test('update check distinguishes unavailable and stable installation',
      () async {
    SharedPreferences.setMockInitialValues({});
    final dio = Dio();
    final ids = <String?>[];
    dio.interceptors.add(InterceptorsWrapper(onRequest: (options, handler) {
      ids.add(options.queryParameters['installation_id'] as String?);
      if (ids.length == 1) {
        handler.reject(DioException(requestOptions: options));
      } else {
        handler.resolve(Response(requestOptions: options, data: {
          'code': 0,
          'data': {if (ids.length == 3) 'has_update': false},
        },),);
      }
    },),);
    expect((await AppUpdateService(dio).checkUpdate(1)).checkFailed, isTrue);
    expect((await AppUpdateService(dio).checkUpdate(1)).checkFailed, isTrue);
    expect((await AppUpdateService(dio).checkUpdate(1)).checkFailed, isFalse);
    expect(ids.first, hasLength(36));
    expect(ids.toSet(), hasLength(1));
  });

  test('Android startup schedules updates without overwriting preferences',
      () async {
    const channel = MethodChannel('csergy/app_updates');
    final messenger =
        TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
    debugDefaultTargetPlatformOverride = TargetPlatform.android;
    addTearDown(() {
      debugDefaultTargetPlatformOverride = null;
      messenger.setMockMethodCallHandler(channel, null);
    });
    MethodCall? initialization;
    messenger.setMockMethodCallHandler(channel, (call) async {
      initialization = call;
      return null;
    });

    await AndroidAppUpdate.initialize();

    expect(initialization?.method, 'initialize');
    expect(initialization?.arguments, contains('check_url'));
    expect(initialization?.arguments, isNot(contains('auto_download')));
    expect(initialization?.arguments, isNot(contains('auto_install')));
  });

  test('offers a patch only for the exact base version and target digest', () {
    final base = List.filled(64, 'a').join();
    final patch = List.filled(64, 'b').join();
    final target = List.filled(64, 'c').join();
    final data = {
      'base_version_code': 50,
      'base_sha256': base,
      'target_sha256': target,
      'file_sha256': patch,
      'file_size': 42,
      'download_url': 'https://download.example.test/release.csad',
    };
    final update = AppUpdateDelta.parse(data, 50, target, 100);
    expect(update?.baseHash, base);
    expect(update?.hash, patch);
    expect(AppUpdateDelta.parse(data, 49, target, 100), isNull);
    expect(AppUpdateDelta.parse(data, 50, base, 100), isNull);
    expect(AppUpdateDelta.parse(data, 50, target, 42), isNull);
    expect(AppUpdateDelta.parse(null, 50, target, 100), isNull);
  });

  group('resolveCurrentVersionCode', () {
    test('读取安装包真实 versionCode 而非编译期常量', () async {
      PackageInfo.setMockInitialValues(
        appName: '辰烁光伏',
        packageName: 'com.csergy.app1',
        version: '1.0.0',
        buildNumber: '5',
        buildSignature: '',
      );

      expect(await service.resolveCurrentVersionCode(), 5);
    });

    test('buildNumber 为空时回退到编译期常量', () async {
      PackageInfo.setMockInitialValues(
        appName: '辰烁光伏',
        packageName: 'com.csergy.app1',
        version: '1.0.0',
        buildNumber: '',
        buildSignature: '',
      );

      expect(await service.resolveCurrentVersionCode(), AppConfig.versionCode);
    });

    test('buildNumber 非数字时回退到编译期常量', () async {
      PackageInfo.setMockInitialValues(
        appName: '辰烁光伏',
        packageName: 'com.csergy.app1',
        version: '1.0.0',
        buildNumber: 'abc',
        buildSignature: '',
      );

      expect(await service.resolveCurrentVersionCode(), AppConfig.versionCode);
    });

    test('buildNumber 带空白时按数字解析', () async {
      PackageInfo.setMockInitialValues(
        appName: '辰烁光伏',
        packageName: 'com.csergy.app1',
        version: '1.0.0',
        buildNumber: ' 7 ',
        buildSignature: '',
      );

      expect(await service.resolveCurrentVersionCode(), 7);
    });
  });

  group('resolveCurrentVersionName', () {
    test('读取安装包真实版本名而非编译期常量', () async {
      PackageInfo.setMockInitialValues(
        appName: '辰烁光伏',
        packageName: 'com.csergy.app1',
        version: '1.0.2',
        buildNumber: '12',
        buildSignature: '',
      );

      expect(await service.resolveCurrentVersionName(), '1.0.2');
    });

    test('版本名为空时回退到编译期常量', () async {
      PackageInfo.setMockInitialValues(
        appName: '辰烁光伏',
        packageName: 'com.csergy.app1',
        version: '',
        buildNumber: '12',
        buildSignature: '',
      );

      expect(await service.resolveCurrentVersionName(), AppConfig.version);
    });
  });

  group('chunkRanges', () {
    test('整除时均分且末片对齐 total-1', () {
      expect(AppUpdateService.chunkRanges(100, 4), [
        (0, 24),
        (25, 49),
        (50, 74),
        (75, 99),
      ]);
    });

    test('不整除时向上取整切分', () {
      expect(AppUpdateService.chunkRanges(10, 4), [
        (0, 2),
        (3, 5),
        (6, 8),
        (9, 9),
      ]);
    });

    test('文件小于分片数时只产生必要的分片', () {
      expect(AppUpdateService.chunkRanges(3, 4), [
        (0, 0),
        (1, 1),
        (2, 2),
      ]);
    });

    test('非正数输入返回空列表', () {
      expect(AppUpdateService.chunkRanges(0, 4), isEmpty);
      expect(AppUpdateService.chunkRanges(100, 0), isEmpty);
    });

    test('真实 APK 大小切片连续且覆盖完整', () {
      const total = 44251369;
      final ranges = AppUpdateService.chunkRanges(total, 4);

      expect(ranges.first.$1, 0);
      expect(ranges.last.$2, total - 1);
      for (var i = 1; i < ranges.length; i++) {
        expect(ranges[i].$1, ranges[i - 1].$2 + 1);
      }
    });
  });
}
