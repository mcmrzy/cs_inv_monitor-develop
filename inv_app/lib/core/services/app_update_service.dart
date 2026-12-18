import 'dart:io';
import 'package:crypto/crypto.dart';
import 'package:dio/dio.dart';
import 'package:flutter/foundation.dart';
import 'package:open_filex/open_filex.dart';
import 'package:package_info_plus/package_info_plus.dart';
import 'package:path_provider/path_provider.dart';
import 'package:url_launcher/url_launcher.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:uuid/uuid.dart';

import '../config/app_config.dart';
import 'android_app_update.dart';

/// 当下载URL返回的是网页而非直接安装包时抛出此异常
class WebPageUrlException implements Exception {
  final String url;
  WebPageUrlException(this.url);
  @override
  String toString() => 'WebPageUrlException: $url 返回的是网页而非安装包';
}

/// 下载URL不满足安全约束（非 https / 非受信域名）时抛出此异常
class InsecureDownloadUrlException implements Exception {
  final String url;
  final String reason;
  InsecureDownloadUrlException(this.url, this.reason);
  @override
  String toString() => 'InsecureDownloadUrlException: $url ($reason)';
}

/// 下载文件哈希校验失败时抛出此异常（安装包可能被篡改，禁止安装）
class ChecksumMismatchException implements Exception {
  final String expected;
  final String actual;
  ChecksumMismatchException(this.expected, this.actual);
  @override
  String toString() =>
      'ChecksumMismatchException: expected $expected, got $actual';
}

class AppUpdateDelta {
  final int baseVersion;
  final String baseHash;
  final String downloadUrl;
  final String hash;
  final int size;

  const AppUpdateDelta._(
    this.baseVersion,
    this.baseHash,
    this.downloadUrl,
    this.hash,
    this.size,
  );

  static AppUpdateDelta? parse(
    Object? raw,
    int currentVersion,
    String targetHash,
    int targetSize,
  ) {
    if (raw is! Map) return null;
    final base = raw['base_sha256'];
    final patch = raw['file_sha256'];
    final target = raw['target_sha256'];
    final url = raw['download_url'];
    final size = raw['file_size'];
    if (currentVersion <= 0 ||
        raw['base_version_code'] != currentVersion ||
        size is! int ||
        size <= 0 ||
        size >= targetSize ||
        targetSize > (64 << 20) ||
        url is! String ||
        Uri.tryParse(url)?.scheme != 'https' ||
        base is! String ||
        patch is! String ||
        target is! String ||
        target.toLowerCase() != targetHash.toLowerCase()) {
      return null;
    }
    final digest = RegExp(r'^[a-fA-F0-9]{64}$');
    if (!digest.hasMatch(base) ||
        !digest.hasMatch(patch) ||
        !digest.hasMatch(target)) {
      return null;
    }
    return AppUpdateDelta._(
      currentVersion,
      base.toLowerCase(),
      url,
      patch.toLowerCase(),
      size,
    );
  }
}

class AppUpdateInfo {
  final bool hasUpdate;
  final bool checkFailed;
  final String latestVersionName;
  final int latestVersionCode;
  final String downloadUrl;
  final int fileSize;
  final String fileMd5;
  final String fileSha256;
  final String changelog;
  final bool isForce;
  final bool shouldForceUpdate;
  final bool backgroundEligible;
  final AppUpdateDelta? delta;

  AppUpdateInfo({
    required this.hasUpdate,
    this.checkFailed = false,
    this.latestVersionName = '',
    this.latestVersionCode = 0,
    this.downloadUrl = '',
    this.fileSize = 0,
    this.fileMd5 = '',
    this.fileSha256 = '',
    this.changelog = '',
    this.isForce = false,
    this.shouldForceUpdate = false,
    this.backgroundEligible = false,
    this.delta,
  });
}

class AppUpdateService {
  final Dio _dio;

  AppUpdateService(this._dio);

  /// 分片并发下载的启用阈值（小于该体积不值得分片）
  static const int _chunkThresholdBytes = 4 << 20;

  /// 分片数量：CDN 单连接限速时，并发分片可显著提速
  static const int _chunkCount = 4;

  /// 读取当前安装包的真实版本号（整数）：
  /// Android 取 versionCode，桌面端取可执行文件版本信息中的 build number。
  /// 读取失败时回退到编译期常量 [AppConfig.versionCode]。
  Future<int> resolveCurrentVersionCode() async {
    try {
      final info = await PackageInfo.fromPlatform();
      final parsed = int.tryParse(info.buildNumber.trim());
      if (parsed != null && parsed > 0) return parsed;
    } catch (e) {
      debugPrint('AppUpdateService.resolveCurrentVersionCode fallback: $e');
    }
    return AppConfig.versionCode;
  }

  /// 读取当前安装包的真实版本名（如 1.0.2）。
  /// 来自 pubspec 注入的安装包元数据，与编译产物始终一致；
  /// 读取失败时回退到编译期常量 [AppConfig.version]。
  Future<String> resolveCurrentVersionName() async {
    try {
      final info = await PackageInfo.fromPlatform();
      if (info.version.trim().isNotEmpty) return info.version.trim();
    } catch (e) {
      debugPrint('AppUpdateService.resolveCurrentVersionName fallback: $e');
    }
    return AppConfig.version;
  }

  // An anonymous per-installation bucket. Never use a hardware identifier.
  static Future<String?>? _installation;
  static Future<String?> _readInstallation() async {
    try {
      final prefs = await SharedPreferences.getInstance();
      const key = 'app_update_installation_id';
      final saved = prefs.getString(key);
      if (saved != null && Uuid.isValidUUID(fromString: saved)) return saved;
      final id = const Uuid().v4();
      return await prefs.setString(key, id) ? id : null;
    } catch (_) {
      // Without local persistence request only the stable release.
      return null;
    }
  }

  /// 检查App是否有新版本
  /// [currentVersionCode] 当前App的版本号（整数），传 [resolveCurrentVersionCode] 的返回值
  Future<AppUpdateInfo> checkUpdate(int currentVersionCode) async {
    final platform = Platform.isIOS ? 'ios' : 'android';
    try {
      final id = await (_installation ??= _readInstallation());
      final response = await _dio.get(
        '/ota/app/check',
        queryParameters: {
          'platform': platform,
          'version_code': currentVersionCode,
          if (id != null) 'installation_id': id,
          if (Platform.isAndroid) 'delta_format': 'csad1',
        },
      );

      final data = response.data;
      if (data is Map<String, dynamic> && data['code'] == 0) {
        final d = data['data'] as Map<String, dynamic>? ?? {};
        if (d['has_update'] is! bool) {
          throw const FormatException('Missing update result');
        }
        final hash = d['file_sha256'] as String? ?? '';
        final size = d['file_size'] as int? ?? 0;
        return AppUpdateInfo(
          hasUpdate: d['has_update'] == true,
          latestVersionName: d['latest_version_name'] ?? '',
          latestVersionCode: d['latest_version_code'] ?? 0,
          downloadUrl: d['download_url'] ?? '',
          fileSize: size,
          fileMd5: d['file_md5'] ?? '',
          fileSha256: hash,
          changelog: d['changelog'] ?? '',
          isForce: d['is_force'] == true,
          shouldForceUpdate: d['should_force_update'] == true,
          backgroundEligible: d['background_eligible'] == true,
          delta:
              AppUpdateDelta.parse(d['delta'], currentVersionCode, hash, size),
        );
      }
      return AppUpdateInfo(hasUpdate: false, checkFailed: true);
    } catch (e) {
      debugPrint('AppUpdateService.checkUpdate error: $e');
      return AppUpdateInfo(hasUpdate: false, checkFailed: true);
    }
  }

  Future<String?> preparedAPK(AppUpdateInfo info) async {
    if (!Platform.isAndroid ||
        !info.backgroundEligible ||
        info.fileSha256.isEmpty) {
      return null;
    }
    try {
      return await AndroidAppUpdate.preparedPath(
        info.latestVersionCode,
        info.fileSha256,
        info.fileSize,
      );
    } catch (_) {
      return null;
    }
  }

  Future<bool> trySilentInstall(String filePath, AppUpdateInfo info) async {
    if (!Platform.isAndroid || info.fileSha256.isEmpty) return false;
    try {
      final result = await AndroidAppUpdate.tryInstall(
        filePath,
        info.latestVersionCode,
        info.fileSha256,
      );
      return result == 'installed';
    } catch (_) {
      return false;
    }
  }

  /// 打开应用商店（iOS）
  Future<void> openAppStore(String url) async {
    final uri = Uri.parse(url);
    if (await canLaunchUrl(uri)) {
      await launchUrl(uri, mode: LaunchMode.externalApplication);
    }
  }

  /// 下载APK并安装（Android）
  /// [expectedSize] 服务端下发的安装包字节数；响应缺少 Content-Length（如 CDN
  ///   分块传输）时用它计算进度，仍拿不到则回调 progress < 0（进度未知）。
  /// [onProgress] 下载进度回调：progress 为 0.0 ~ 1.0，< 0 表示总大小未知；
  ///   第二参数为已接收字节数。
  /// [expectedSha256]/[expectedMd5] 服务端下发的安装包哈希，
  ///   SHA-256 优先；下载完成后强制比对，不匹配则删除文件并拒绝安装。
  /// 全程应用内下载，不跳转浏览器。
  /// 如果返回的是网页而非安装包，会抛出 [WebPageUrlException]；
  /// 下载URL不满足安全约束时抛出 [InsecureDownloadUrlException]；
  /// 哈希校验失败时抛出 [ChecksumMismatchException]。
  Future<void> downloadAndInstall(
    String url,
    String fileName, {
    String expectedSha256 = '',
    String expectedMd5 = '',
    int expectedSize = 0,
    AppUpdateInfo? release,
    void Function(double progress, int receivedBytes)? onProgress,
    CancelToken? cancelToken,
  }) async {
    // 安全约束：仅允许 https（调试模式豁免本机/局域网地址），且域名需受信
    _assertSecureDownloadUrl(url);

    final prepared = release == null ? null : await preparedAPK(release);
    if (prepared != null) {
      if (cancelToken?.isCancelled == true) throw cancelToken!.cancelError!;
      onProgress?.call(1, expectedSize);
      await _installAPK(prepared, release);
      return;
    }
    final dir = await getTemporaryDirectory();
    final filePath = '${dir.path}/$fileName';

    // CDN 往往对单连接限速（实测 4 并发吞吐可达单连接的数倍到数十倍）：
    // 已知文件大小且足够大时用 Range 分片并发下载，任何异常都回退到单流。
    var downloaded = release != null &&
        await _downloadDelta(release, filePath, cancelToken, onProgress);
    if (!downloaded && expectedSize >= _chunkThresholdBytes) {
      downloaded = await _downloadInChunks(
        url,
        filePath,
        expectedSize,
        onProgress: onProgress,
        cancelToken: cancelToken,
      );
      if (!downloaded) onProgress?.call(0, 0);
    }

    if (!downloaded) {
      // 使用独立的 Dio 实例下载外部文件，避免带上 baseUrl 和 Auth 头；
      // 设置接收超时，避免 CDN 卡住时界面永远停在"下载中"。
      final downloadDio = Dio(
        BaseOptions(
          connectTimeout: const Duration(seconds: 30),
          receiveTimeout: const Duration(seconds: 60),
        ),
      );
      final response = await downloadDio.download(
        url,
        filePath,
        cancelToken: cancelToken,
        options: Options(
          followRedirects: true,
          validateStatus: (status) => status != null && status < 400,
        ),
        onReceiveProgress: (received, total) {
          if (onProgress == null) return;
          // 分块传输（无 Content-Length）时退回服务端下发的文件大小
          final effectiveTotal = total > 0 ? total : expectedSize;
          onProgress(
            effectiveTotal > 0 ? received / effectiveTotal : -1,
            received,
          );
        },
      );

      // 再次检查 Content-Type，防止 HEAD 请求不准确的情况
      final contentType = response.headers.value('content-type') ?? '';
      if (contentType.contains('text/html')) {
        final file = File(filePath);
        if (await file.exists()) {
          await file.delete();
        }
        throw WebPageUrlException(url);
      }
    }

    // 完整性校验：哈希不匹配说明安装包可能被篡改，删除文件并拒绝安装
    await _verifyPackageHash(
      filePath,
      expectedSha256: expectedSha256,
      expectedMd5: expectedMd5,
    );

    if (cancelToken?.isCancelled == true) throw cancelToken!.cancelError!;
    await _installAPK(filePath, release);
  }

  Future<void> _installAPK(String filePath, AppUpdateInfo? release) async {
    if (release != null && await trySilentInstall(filePath, release)) return;
    final result = await OpenFilex.open(filePath);
    if (result.type != ResultType.done) {
      throw Exception('Cannot open installer: ${result.message}');
    }
  }

  Future<bool> _downloadDelta(
    AppUpdateInfo release,
    String filePath,
    CancelToken? token,
    void Function(double, int)? onProgress,
  ) async {
    final delta = release.delta;
    if (!Platform.isAndroid || delta == null) return false;
    final work = await (await getTemporaryDirectory()).createTemp('app-delta-');
    final patch = File('${work.path}/patch.csad');
    final target = File('${work.path}/target.apk');
    try {
      _assertSecureDownloadUrl(delta.downloadUrl);
      if (!await AndroidAppUpdate.matchesBase(
        delta.baseVersion,
        delta.baseHash,
      )) {
        return false;
      }
      final response = await Dio(
        BaseOptions(
          connectTimeout: const Duration(seconds: 15),
          receiveTimeout: const Duration(seconds: 30),
        ),
      ).get<ResponseBody>(
        delta.downloadUrl,
        cancelToken: token,
        options:
            Options(responseType: ResponseType.stream, followRedirects: false),
      );
      final sink = patch.openWrite();
      var bytes = 0;
      try {
        await for (final block in response.data!.stream) {
          bytes += block.length;
          if (bytes > delta.size) {
            throw const FormatException('APK patch exceeds its reported size');
          }
          sink.add(block);
          onProgress?.call(bytes / delta.size, bytes);
        }
      } finally {
        await sink.close();
      }
      await AndroidAppUpdate.applyDelta(
        patchPath: patch.path,
        targetPath: target.path,
        baseHash: delta.baseHash,
        patchHash: delta.hash,
        patchSize: delta.size,
        targetSize: release.fileSize,
      );
      await _verifyPackageHash(
        target.path,
        expectedSha256: release.fileSha256,
        expectedMd5: '',
      );
      if (token?.isCancelled == true) throw token!.cancelError!;
      await target.rename(filePath);
      return true;
    } catch (error) {
      if (token?.isCancelled == true) throw token!.cancelError!;
      debugPrint('APK patch unavailable, downloading full package: $error');
      onProgress?.call(0, 0);
      return false;
    } finally {
      await work.delete(recursive: true);
    }
  }

  /// 计算 [total] 字节切分为 [count] 片后的字节区间（闭区间），末片对齐到 total-1。
  /// 纯函数，便于单测。
  static List<(int, int)> chunkRanges(int total, int count) {
    if (total <= 0 || count <= 0) return const [];
    final chunkSize = (total / count).ceil();
    final ranges = <(int, int)>[];
    for (var i = 0; i < count; i++) {
      final start = i * chunkSize;
      if (start >= total) break;
      final end =
          start + chunkSize - 1 >= total ? total - 1 : start + chunkSize - 1;
      ranges.add((start, end));
    }
    return ranges;
  }

  /// 分片并发下载：各片写入独立临时文件后顺序合并为 [filePath]。
  /// 任一分片不是 206、字节数不符或发生异常都返回 false（并清理分片），
  /// 由调用方回退到单流下载。
  Future<bool> _downloadInChunks(
    String url,
    String filePath,
    int total, {
    void Function(double progress, int receivedBytes)? onProgress,
    CancelToken? cancelToken,
  }) async {
    final ranges = chunkRanges(total, _chunkCount);
    if (ranges.length < 2) return false;

    final received = List<int>.filled(ranges.length, 0);
    final partPaths = <String>[];

    void report() {
      if (onProgress == null) return;
      final sum = received.fold<int>(0, (a, b) => a + b);
      onProgress(sum / total, sum);
    }

    try {
      final futures = <Future<void>>[];
      for (var i = 0; i < ranges.length; i++) {
        final (start, end) = ranges[i];
        final partPath = '$filePath.part$i';
        partPaths.add(partPath);
        futures.add(
          _downloadChunk(
            url,
            partPath,
            start,
            end,
            index: i,
            received: received,
            onProgress: report,
            cancelToken: cancelToken,
          ),
        );
      }
      await Future.wait(futures);

      final out = File(filePath).openWrite();
      try {
        for (final partPath in partPaths) {
          await out.addStream(File(partPath).openRead());
        }
      } finally {
        await out.close();
      }
      return await File(filePath).length() == total;
    } catch (e) {
      debugPrint('AppUpdateService chunked download fallback: $e');
      return false;
    } finally {
      for (final partPath in partPaths) {
        final part = File(partPath);
        if (await part.exists()) {
          try {
            await part.delete();
          } catch (_) {}
        }
      }
    }
  }

  Future<void> _downloadChunk(
    String url,
    String partPath,
    int start,
    int end, {
    required int index,
    required List<int> received,
    required void Function() onProgress,
    CancelToken? cancelToken,
  }) async {
    final dio = Dio(
      BaseOptions(
        connectTimeout: const Duration(seconds: 30),
        receiveTimeout: const Duration(seconds: 60),
      ),
    );
    // 流式下载：先校验响应状态码（是否真正支持 Range）再消费响应体。
    // 部分 CDN 会忽略 Range 头返回 200 全量文件——旧实现用 dio.download 时，
    // 每个分片都把整个文件下载完才因「非 206」抛错：进度冲到数百百分比、
    // 带宽浪费数倍后回退单流重来。改为流式后，非 206 立即失败回退。
    final response = await dio.get<ResponseBody>(
      url,
      cancelToken: cancelToken,
      options: Options(
        responseType: ResponseType.stream,
        followRedirects: true,
        // 放行 4xx：非 206 的具体状态码由下方检查并抛错
        validateStatus: (status) => status != null && status < 500,
        headers: {'Range': 'bytes=$start-$end'},
      ),
    );

    final statusCode = response.statusCode ?? 0;
    final body = response.data;
    if (statusCode != 206 || body == null) {
      // 排干流避免连接泄漏
      try {
        await body?.stream.drain<void>();
      } catch (_) {}
      throw StateError('range not honored: HTTP $statusCode');
    }

    final expected = end - start + 1;
    var count = 0;
    final sink = File(partPath).openWrite();
    try {
      await for (final chunk in body.stream) {
        count += chunk.length;
        if (count > expected) {
          throw StateError('chunk overflow: $count > $expected');
        }
        sink.add(chunk);
        received[index] = count;
        onProgress();
      }
      await sink.flush();
    } finally {
      await sink.close();
    }

    final actual = await File(partPath).length();
    if (actual != expected) {
      throw StateError('chunk size mismatch: $actual != $expected');
    }
  }

  /// 下载URL安全约束：
  /// 1. 必须为 https（调试模式豁免回环/私有网段，便于本地联调）；
  /// 2. 域名必须与 API/前端基址同源（受信域名白名单）。
  void _assertSecureDownloadUrl(String url) {
    final uri = Uri.tryParse(url);
    if (uri == null || !uri.hasScheme) {
      throw InsecureDownloadUrlException(url, 'invalid url');
    }

    final isLocalHost = _isLoopbackOrPrivateHost(uri.host);
    if (uri.scheme != 'https') {
      if (kDebugMode && isLocalHost) return; // 本地联调豁免
      throw InsecureDownloadUrlException(url, 'https required');
    }
    if (isLocalHost) return;

    final trustedHosts = <String>{
      Uri.tryParse(AppConfig.apiBaseUrl)?.host ?? '',
      Uri.tryParse(AppConfig.frontendBaseUrl)?.host ?? '',
      ...AppConfig.trustedDownloadHosts.split(',').map((h) => h.trim()),
    }..remove('');
    if (trustedHosts.isNotEmpty && !trustedHosts.contains(uri.host)) {
      throw InsecureDownloadUrlException(url, 'host not in trusted list');
    }
  }

  static bool _isLoopbackOrPrivateHost(String host) {
    if (host == 'localhost' || host == '127.0.0.1' || host == '::1') {
      return true;
    }
    final ip = InternetAddress.tryParse(host);
    if (ip == null || ip.type != InternetAddressType.IPv4) return false;
    final parts = ip.rawAddress;
    return parts[0] == 10 ||
        parts[0] == 192 && parts[1] == 168 ||
        parts[0] == 172 && parts[1] >= 16 && parts[1] <= 31;
  }

  /// 流式计算文件哈希并比对：SHA-256 优先，其次 MD5。
  /// 两者均未提供时记录警告（此时依赖 https 传输层保护）。
  Future<void> _verifyPackageHash(
    String filePath, {
    required String expectedSha256,
    required String expectedMd5,
  }) async {
    final file = File(filePath);

    Future<String> digestOf(Hash hash) async {
      // 流式计算摘要，避免大 APK 全量读入内存
      final digest = await hash.bind(file.openRead()).first;
      return digest.toString();
    }

    if (expectedSha256.isNotEmpty) {
      final actual = await digestOf(sha256);
      if (actual.toLowerCase() != expectedSha256.toLowerCase()) {
        if (await file.exists()) await file.delete();
        throw ChecksumMismatchException(expectedSha256, actual);
      }
      return;
    }
    if (expectedMd5.isNotEmpty) {
      final actual = await digestOf(md5);
      if (actual.toLowerCase() != expectedMd5.toLowerCase()) {
        if (await file.exists()) await file.delete();
        throw ChecksumMismatchException(expectedMd5, actual);
      }
      return;
    }
    debugPrint('AppUpdateService: no hash provided by server, '
        'skipping package integrity check (https transport only)');
  }
}
