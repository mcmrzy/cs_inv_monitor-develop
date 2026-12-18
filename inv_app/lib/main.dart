import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_localizations/flutter_localizations.dart';
import 'package:flutter_bloc/flutter_bloc.dart';
import 'package:flutter_screenutil/flutter_screenutil.dart';
import 'package:home_widget/home_widget.dart';
import 'package:inv_app/core/config/app_config.dart';
import 'package:inv_app/core/services/android_app_update.dart';
import 'package:inv_app/core/services/ble/ble_direct_service.dart';
import 'package:inv_app/core/services/ble/ios_ble_reconnect.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/core/services/domain_config_service.dart';
import 'package:inv_app/core/services/endpoint_migration_service.dart';
import 'package:inv_app/core/services/locale_service.dart';
import 'package:inv_app/core/services/theme_service.dart';
import 'package:inv_app/core/services/widget_update_service.dart';
import 'package:inv_app/core/services/offline/offline_log_sync_service.dart';
import 'package:inv_app/core/services/storage_service.dart';
import 'package:inv_app/core/services/api_service.dart';
import 'package:inv_app/core/stores/organization_context_store.dart';
import 'package:inv_app/core/theme/app_theme.dart';
import 'package:inv_app/features/auth/presentation/bloc/auth_bloc.dart';
import 'package:inv_app/features/station/presentation/bloc/station_bloc.dart';
import 'package:inv_app/features/device/presentation/bloc/device_bloc.dart';
import 'package:inv_app/features/alarm/presentation/bloc/alarm_bloc.dart';
import 'package:inv_app/features/notification/presentation/bloc/notification_bloc.dart';
import 'package:inv_app/features/dashboard/presentation/bloc/dashboard_bloc.dart';
import 'package:inv_app/core/router/app_router.dart';
import 'package:inv_app/core/services/jpush_service.dart';
import 'package:inv_app/features/ota/data/datasources/local_ota_result_sync_queue.dart';
import 'package:inv_app/core/services/jverify_service.dart';
import 'package:inv_app/core/services/deep_link_service.dart';
import 'package:inv_app/core/services/network_status_service.dart';
import 'package:inv_app/core/services/connection_mode_service.dart';
import 'package:inv_app/l10n/app_localizations.dart';
import 'package:inv_app/core/data/china_regions.dart';
import 'package:inv_app/core/data/regions_data.dart';

void main() {
  // 全局错误边界：捕获框架异常与异步未捕获异常，
  // 避免未处理异常直接红屏/崩溃且无日志可查
  FlutterError.onError = (details) {
    FlutterError.presentError(details);
    _reportError(
      'FlutterError: ${details.exceptionAsString()}',
      details.stack,
    );
  };

  runZonedGuarded(() async {
    WidgetsFlutterBinding.ensureInitialized();
    try {
      await configureIosBleRestoration();
    } catch (error) {
      debugPrint('BLE state restoration unavailable: $error');
    }

  await SystemChrome.setPreferredOrientations([
    DeviceOrientation.portraitUp,
    DeviceOrientation.portraitDown,
  ]);

  await Future.wait([ServiceLocator.init(), AppConfig.loadInstalledVersion()]);

  // 初始化地区数据
  initChinaRegions();
  initGlobalRegions();

  // 提前创建 NotificationBloc 实例，用于接收 JPush 事件
  final notificationBloc = getIt<NotificationBloc>();
  getIt<JPushService>().onNotificationReceived = (notification) {
    notificationBloc.add(
      JPushNotificationReceived(
        notifyType: notification.notifyType,
        deviceSn: notification.deviceSn,
        title: notification.title,
        content: notification.content,
      ),
    );
  };
  getIt<JPushService>().onNotificationOpened = (notification) {
    notificationBloc.add(
      JPushNotificationTapped(
        notifyType: notification.notifyType,
        deviceSn: notification.deviceSn,
      ),
    );
  };

  runApp(InvApp(notificationBloc: notificationBloc));

  unawaited(AndroidAppUpdate.initialize());

  // 启动时恢复本地 OTA 升级结果的云端同步队列：
  // 上次断网/中断遗留的待同步记录在此重试（网络恢复时也会自动重试）
  unawaited(getIt<LocalOtaResultSyncQueue>().start());

  // 网络状态服务初始化：默认乐观在线，启动瞬间不误判离线
  unawaited(getIt<NetworkStatusService>().initialize());

  // 连接模式服务初始化：恢复上次会话的本地/远程模式标记（需求 6）
  unawaited(getIt<ConnectionModeService>().init());

  // 极光推送/认证 SDK 初始化改为首帧渲染后异步执行，
  // 不阻塞冷启动（一键登录的完整性由 SplashPage 的轮询兑底保证）
  unawaited(_initPushSdks());

  // 站点域名配置：异步拉取后端下发的下载域/前端域（失败保留构建期默认值）
  unawaited(getIt<DomainConfigService>().refresh());
  unawaited(getIt<EndpointMigrationService>().start());

  // BLE 直连恢复 + 离线日志同步（首帧渲染后异步执行，不阻塞冷启动）
  unawaited(_restoreBleServices());

  // 智能链接 Deep Link：冷启动 + 热启动接收 csinv://bind
  unawaited(_initDeepLinks());

  // 桌面小组件：初始化共享数据分组 + 点击深链监听（invapp://notifications）
  unawaited(_initWidgetDeepLinks());
  }, (error, stack) {
    _reportError('Uncaught zone error: $error', stack);
  });
}

/// 错误上报钩子：当前输出结构化日志，后续可接入远程崩溃上报服务
void _reportError(String message, StackTrace? stack) {
  debugPrint('[CrashReport] $message');
  if (stack != null) {
    debugPrint('[CrashReport] stack: $stack');
  }
}

Future<void> _restoreBleServices() async {
  try {
    // 恢复 BLE 直连模式（设置开关为开时）
    final storage = getIt<StorageService>();
    if (await storage.getIsBleDirectEnabled()) {
      await getIt<BleDirectService>().restore();
    }
    // 启动离线操作日志同步（监听网络状态，自动退避重试）
    await getIt<OfflineLogSyncService>().start();
  } catch (e) {
    debugPrint('BLE restore failed: $e');
  }
}

/// 最近一次已处理的绑定链接（app_links 冷启动/热启动可能重复投递）。
String? _lastHandledLinkKey;
DateTime? _lastHandledLinkAt;

Future<void> _initDeepLinks() async {
  final service = getIt<DeepLinkService>();

  void handle(BindLink? link) {
    if (link == null) return;
    // 仅压制同一次投递的短时间重复事件；用户重新扫码仍可回到绑定页。
    final now = DateTime.now();
    if (_lastHandledLinkKey == link.dedupeKey &&
        _lastHandledLinkAt != null &&
        now.difference(_lastHandledLinkAt!) < const Duration(seconds: 2)) {
      return;
    }
    _lastHandledLinkKey = link.dedupeKey;
    _lastHandledLinkAt = now;
    AppRouter.router.push(
      Uri(
        path: '/device/qr-bind',
        queryParameters: {'sn': link.sn, 'pin': link.pin},
      ).toString(),
    );
  }

  // 冷启动：等首帧后再跳转，避免路由未就绪
  WidgetsBinding.instance.addPostFrameCallback((_) async {
    handle(await service.getInitialLink());
  });

  // 热启动：运行中收到链接立即处理
  service.linkStream.listen(handle);
}

/// 桌面小组件初始化 + 点击深链
///
/// 通知小组件点击通过 HomeWidgetLaunchIntent 携带 invapp://notifications URI：
/// - 冷启动：读初始 intent 的 URI 后跳转通知中心
/// - 热启动：插件将新 intent 转发到 HomeWidget.widgetClicked 流
Future<void> _initWidgetDeepLinks() async {
  unawaited(WidgetUpdateService.init());

  void handleUri(Uri? uri) {
    if (uri == null) return;
    debugPrint('[WidgetUpdate] widget clicked: $uri');
    if (uri.host == 'notifications') {
      AppRouter.router.push('/alarms');
    }
  }

  // 热启动：点击小组件时插件通过 onNewIntent 转发 URI
  HomeWidget.widgetClicked
      .listen(handleUri)
      .onError((Object e) => debugPrint('[WidgetUpdate] widgetClicked error: $e'));

  // 冷启动：App 由小组件点击拉起时读初始 intent URI
  try {
    final initialUri = await HomeWidget.initiallyLaunchedFromHomeWidget();
    handleUri(initialUri);
  } catch (e) {
    debugPrint('[WidgetUpdate] initiallyLaunchedFromHomeWidget failed: $e');
  }
}

Future<void> _initPushSdks() async {
  // 初始化极光推送（在依赖注入完成后）
  try {
    await getIt<JPushService>().init();
  } catch (e) {
    debugPrint('JPush init failed: $e');
  }

  // 初始化极光认证（一键登录）
  try {
    await getIt<JVerifyService>().init();
  } catch (e) {
    debugPrint('JVerify init failed: $e');
  }
}

class InvApp extends StatefulWidget {
  final NotificationBloc notificationBloc;

  const InvApp({super.key, required this.notificationBloc});

  @override
  State<InvApp> createState() => _InvAppState();
}

class _InvAppState extends State<InvApp> {
  Locale _currentLocale = const Locale('zh', 'CN');
  ThemeMode _themeMode = ThemeMode.system;
  StreamSubscription<Locale>? _localeSubscription;
  StreamSubscription<ThemeMode>? _themeSubscription;

  @override
  void initState() {
    super.initState();
    _currentLocale = getIt<LocaleService>().currentLocale;
    _themeMode = getIt<ThemeService>().currentThemeMode;
    _localeSubscription = getIt<LocaleService>().localeStream.listen((locale) {
      if (mounted) {
        setState(() {
          _currentLocale = locale;
        });
      }
    });
    _themeSubscription = getIt<ThemeService>().themeStream.listen((mode) {
      if (mounted) {
        setState(() {
          _themeMode = mode;
        });
      }
    });
  }

  @override
  void dispose() {
    _localeSubscription?.cancel();
    _themeSubscription?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return MultiBlocProvider(
      providers: [
        RepositoryProvider<OrganizationContextStore>(
          create: (_) => OrganizationContextStore(
            apiService: getIt<ApiService>(),
            storageService: getIt<StorageService>(),
          ),
        ),
        // AuthBloc 立即创建（登录状态检查由 SplashPage 触发，避免重复检查）
        BlocProvider<AuthBloc>(
          create: (_) => getIt<AuthBloc>(),
        ),
        // 以下 Bloc 使用懒加载，只在首次访问时创建
        BlocProvider<StationBloc>(
          lazy: true,
          create: (_) => getIt<StationBloc>(),
        ),
        BlocProvider<DeviceBloc>(
          lazy: true,
          create: (_) => getIt<DeviceBloc>(),
        ),
        BlocProvider<AlarmBloc>(
          lazy: true,
          create: (_) => getIt<AlarmBloc>(),
        ),
        BlocProvider<NotificationBloc>(
          lazy: true,
          create: (_) => widget.notificationBloc,
        ),
        BlocProvider<DashboardBloc>(
          lazy: true,
          create: (_) => getIt<DashboardBloc>(),
        ),
      ],
      child: BlocListener<AuthBloc, AuthState>(
        listener: (context, state) {
          if (state is AuthUnauthenticated) {
            // 离网/本地直连模式（含登录页 guest 入口）下不强制跳登录页，
            // 避免未登录使用本地功能时被云端 401/登出事件踢出
            if (getIt<ConnectionModeService>().isLocal) return;
            // Splash 页自行处理未登录分流（一键登录/登录页）；
            // 此处仅兜底登出/Token 过期等场景。
            // 注意：本 BlocListener 位于 MaterialApp.router 之外，
            // context 不在 Router 的 ModalRoute 内，GoRouterState.of 必抛，
            // 因此从 router 自身的当前路由配置读取路径（go_router 17.3.0 API）
            final currentPath = AppRouter
                    .router.routerDelegate.currentConfiguration.lastOrNull
                    ?.matchedLocation ??
                '';
            if (currentPath != '/splash' &&
                currentPath != '/jverify-login' &&
                currentPath != '/login') {
              AppRouter.router.go('/login');
            }
          }
        },
        child: ScreenUtilInit(
          designSize: const Size(375, 812),
          minTextAdapt: true,
          splitScreenMode: true,
          builder: (context, child) {
            return MaterialApp.router(
              onGenerateTitle: (context) =>
                  AppLocalizations.of(context)?.brandName ?? AppConfig.appName,
              debugShowCheckedModeBanner: false,
              theme: AppTheme.light,
              darkTheme: AppTheme.dark,
              themeMode: _themeMode,
              routerConfig: AppRouter.router,
              localizationsDelegates: const [
                AppLocalizations.delegate,
                GlobalMaterialLocalizations.delegate,
                GlobalWidgetsLocalizations.delegate,
                GlobalCupertinoLocalizations.delegate,
              ],
              supportedLocales: AppLocalizations.supportedLocales,
              locale: _currentLocale,
            );
          },
        ),
      ),
    );
  }
}
