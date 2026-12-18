// 环境配置：本地开发时通过 --dart-define=API_BASE_URL 注入开发环境地址
// 模拟器：--dart-define=API_BASE_URL=http://localhost:8888/api/v1 (经 API Gateway)
// 真机：  --dart-define=API_BASE_URL=http://192.168.8.57:8888/api/v1 (电脑局域网 IP，经 API Gateway)
// 生产环境（默认值，无需注入）: https://101.43.90.25/api/v1
//                         --dart-define=FRONTEND_BASE_URL=https://101.43.90.25
import 'package:package_info_plus/package_info_plus.dart';

class AppConfig {
  static const String appName = '辰烁光伏';

  /// 版本名（展示用）：发版脚本 build_release.bat 注入
  /// `--dart-define=APP_VERSION_NAME=<pubspec version>`，与 pubspec.yaml 保持一致。
  static String? _installedName;
  static int? _installedCode;
  static Future<void> loadInstalledVersion() async {
    try {
      final info =
          await PackageInfo.fromPlatform().timeout(const Duration(seconds: 2));
      final code = int.tryParse(info.buildNumber);
      if (info.version.trim().isNotEmpty) _installedName = info.version.trim();
      if (code != null && code > 0) _installedCode = code;
    } catch (_) {
      // Build-time values also work before platform channels are available.
    }
  }

  static String get version =>
      _installedName ??
      const String.fromEnvironment(
        'APP_VERSION_NAME',
        defaultValue: '1.1.33',
      );

  /// Android 构建版本号：由发版脚本从 pubspec 注入。
  /// 发版脚本 build_release.bat 会注入 `--dart-define=APP_VERSION_CODE=<build number>`。
  static int get versionCode =>
      _installedCode ??
      const int.fromEnvironment(
        'APP_VERSION_CODE',
        defaultValue: 61,
      );

  /// 受信下载域名白名单（逗号分隔）：App 自更新只允许从这些域下载安装包。
  /// 可通过 `--dart-define=TRUSTED_DOWNLOAD_HOSTS=a,b` 覆盖（如对象存储/CDN 直链域）。
  static const String trustedDownloadHosts = String.fromEnvironment(
    'TRUSTED_DOWNLOAD_HOSTS',
    defaultValue: '101.43.90.25,platform.csergy.com',
  );

  // 默认值必须是生产 https 地址：避免构建时漏注入 --dart-define
  // 导致登录密码/JWT 等凭据经明文 HTTP 传输
  static const String defaultApiBaseUrl = String.fromEnvironment(
    'API_BASE_URL',
    defaultValue: 'https://101.43.90.25/api/v1',
  );
  static String _apiBaseUrl = defaultApiBaseUrl;
  static String get apiBaseUrl => _apiBaseUrl;

  /// Called by the signed endpoint migration service after verification.
  static void useVerifiedApiBaseUrl(String url) => _apiBaseUrl = url;

  /// 管理后台（Web）外部访问地址，用于邀请链接等分享场景；
  /// 生产构建时通过 --dart-define=FRONTEND_BASE_URL 注入。
  static const String frontendBaseUrl = String.fromEnvironment(
    'FRONTEND_BASE_URL',
    defaultValue: 'https://101.43.90.25',
  );

  static const int connectTimeout = 30000;
  static const int receiveTimeout = 30000;
  static const int sendTimeout = 30000;

  static const int refreshTokenBeforeExpire = 600;

  static const int maxRetryCount = 3;
  static const int retryDelay = 1000;

  static const int dataRefreshInterval = 3000;
  static const int stationListRefreshInterval = 30000;

  static const List<String> supportedLocales = ['zh', 'en'];
  static const String defaultLocale = 'zh';
}
