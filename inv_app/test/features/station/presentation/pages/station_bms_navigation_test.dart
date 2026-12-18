import 'dart:io';
import 'dart:async';
import 'dart:ui' as ui;

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_bloc/flutter_bloc.dart';
import 'package:flutter_localizations/flutter_localizations.dart';
import 'package:flutter_screenutil/flutter_screenutil.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:inv_app/core/services/connection_mode_service.dart';
import 'package:inv_app/core/entities/inverter_data.dart';
import 'package:inv_app/core/services/network_status_service.dart';
import 'package:inv_app/core/services/realtime_data_service.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/core/theme/app_theme.dart';
import 'package:inv_app/core/widgets/styled_refresh_indicator.dart';
import 'package:inv_app/features/device/presentation/bloc/device_bloc.dart';
import 'package:inv_app/features/device/presentation/pages/device_realtime_page.dart';
import 'package:inv_app/features/device/presentation/pages/device_storage_page.dart';
import 'package:inv_app/features/station/presentation/bloc/station_bloc.dart';
import 'package:inv_app/features/station/presentation/pages/home_page.dart';
import 'package:inv_app/features/station/presentation/pages/station_detail_page.dart';
import 'package:inv_app/features/station/data/datasources/station_remote_data_source.dart';
import 'package:inv_app/features/station/data/repositories/station_repository_impl.dart';
import 'package:inv_app/l10n/app_localizations.dart';
import 'package:mocktail/mocktail.dart';

import '../../../../bms_summary_test.dart' show summaryFixture;
import '../../../../helpers/golden_fonts.dart';
import '../../../../helpers/mock_providers.dart';

class _StationEvent extends Fake implements StationEvent {}
class _DeviceEvent extends Fake implements DeviceEvent {}

void main() {
  late MockStationBloc stationBloc;
  late MockDeviceBloc deviceBloc;
  late MockRealtimeDataService realtimeService;
  late MockConnectionModeService mode;
  late StreamController<InverterRealtime> realtimeUpdates;
  late Map<String, dynamic> payload;
  final boundary = GlobalKey();
  final station = <String, dynamic>{
    'id': 7, 'station_name': 'Solar Station', 'online_count': 2,
    'timezone': 'Europe/Berlin',
  };

  Map<String, dynamic> battery({bool expired = false}) {
    final now = DateTime.now().toUtc();
    return {...summaryFixture(), 'age_ms': 0, 'warning_flag': 0,
      'protection_flag': 0, 'status_fault_flag': 0,
      'updated_at': now.toIso8601String(),
      'reported_at': now.toIso8601String(),
      'expires_at': now.add(Duration(seconds: expired ? -1 : 210)).toIso8601String(),
    };
  }

  Map<String, dynamic> device(String sn, {bool hasBattery = true}) => {
    'sn': sn, 'alias': 'Inverter $sn', 'status': 1,
    'model_category': 'inverter',
    if (hasBattery) 'bms_summary': battery(),
  };

  Future<GoRouter> pump(WidgetTester tester, Widget page,
      {int width = 390, double scale = 1, bool dark = false,
       String location = '/source', Locale locale = const Locale('en'),}) async {
    tester.view.physicalSize = Size(width.toDouble(), 844);
    tester.view.devicePixelRatio = 1;
    tester.platformDispatcher.textScaleFactorTestValue = scale;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.platformDispatcher.clearTextScaleFactorTestValue);
    final router = GoRouter(initialLocation: location, routes: [
      GoRoute(path: '/source', builder: (_, state) => page),
      GoRoute(path: '/device/:sn/storage', builder: (_, state) =>
          DeviceStoragePage(sn: state.pathParameters['sn']!),),
      GoRoute(path: '/device/:sn/history', builder: (_, state) =>
          Scaffold(body: Text('HISTORY ${state.pathParameters['sn']} ${state.uri.queryParameters['tz']}')),),
    ],);
    addTearDown(router.dispose);
    await tester.pumpWidget(RepaintBoundary(key: boundary,
      child: MultiBlocProvider(providers: [
        BlocProvider<StationBloc>.value(value: stationBloc),
        BlocProvider<DeviceBloc>.value(value: deviceBloc),
      ], child: ScreenUtilInit(designSize: const Size(375, 812), minTextAdapt: true,
        builder: (_, child) => MaterialApp.router(
          routerConfig: router, locale: locale,
          theme: ThemeData(brightness: dark ? Brightness.dark : Brightness.light,
            fontFamily: kGoldenFontFamily, useMaterial3: true,),
          localizationsDelegates: const [AppLocalizations.delegate,
            GlobalMaterialLocalizations.delegate, GlobalWidgetsLocalizations.delegate,
            GlobalCupertinoLocalizations.delegate,],
          supportedLocales: AppLocalizations.supportedLocales,
        ),
      ),),
    ),);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    return router;
  }

  Future<void> capture(WidgetTester tester, String name) async {
    expect(tester.takeException(), isNull);
    await tester.runAsync(() async {
      final render = boundary.currentContext!.findRenderObject()! as RenderRepaintBoundary;
      final image = await render.toImage();
      final bytes = await image.toByteData(format: ui.ImageByteFormat.png);
      final output = File('build/station_bms_previews/$name.png');
      await output.parent.create(recursive: true);
      await output.writeAsBytes(bytes!.buffer.asUint8List());
      image.dispose();
    });
  }

  setUpAll(() async {
    registerFallbackValue(_StationEvent());
    registerFallbackValue(_DeviceEvent());
    await loadGoldenFonts();
    final loader = FontLoader('MaterialIcons')
      ..addFont(rootBundle.load('fonts/MaterialIcons-Regular.otf'));
    await loader.load();
  });
  setUp(() {
    stationBloc = MockStationBloc();
    deviceBloc = MockDeviceBloc();
    realtimeService = MockRealtimeDataService();
    realtimeUpdates = StreamController<InverterRealtime>.broadcast();
    mode = MockConnectionModeService();
    final network = MockNetworkStatusService();
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(
      stationId: 7, station: station, devices: [device('A'), device('B')],),);
    when(() => stationBloc.stream).thenAnswer((_) => const Stream.empty());
    when(() => deviceBloc.state).thenReturn(DeviceInitial());
    when(() => deviceBloc.stream).thenAnswer((_) => const Stream.empty());
    when(() => realtimeService.getLatestData(any())).thenReturn(null);
    when(() => realtimeService.realtimeDataStream).thenAnswer((_) => realtimeUpdates.stream);
    when(() => realtimeService.refresh(any())).thenAnswer((_) async {});
    when(() => realtimeService.statusStream).thenAnswer((_) => const Stream.empty());
    when(() => realtimeService.alarmStream).thenAnswer((_) => const Stream.empty());
    when(() => mode.isLocal).thenReturn(false);
    when(() => mode.isGuestLocalMode).thenReturn(false);
    when(() => mode.init()).thenAnswer((_) async {});
    when(() => network.isOffline).thenReturn(false);
    when(() => network.statusStream).thenAnswer((_) => const Stream.empty());
    payload = {'bms_summary': battery()};
    final dio = Dio()..interceptors.add(InterceptorsWrapper(onRequest: (options, handler) {
      handler.resolve(Response(requestOptions: options, statusCode: 200,
        data: {'code': 0, 'data': options.path.endsWith('/weather')
          ? {'temp_min': 20, 'temp_max': 25}
          : options.path.endsWith('/realtime') ? {'realtime': payload}
          : {'realtime_data': payload, 'online_status': {'online': true}},},),);
    },),);
    getIt.registerSingleton<Dio>(dio);
    getIt.registerSingleton<RealtimeDataService>(realtimeService);
    getIt.registerSingleton<ConnectionModeService>(mode);
    getIt.registerSingleton<NetworkStatusService>(network);
  });
  tearDown(() async {
    await realtimeUpdates.close();
    await getIt.reset();
  });

  testWidgets('all-device energy diagram displays realtime values when station totals are zero', (tester) async {
    final dio = Dio()..interceptors.add(InterceptorsWrapper(onRequest: (options, handler) {
      handler.resolve(Response(requestOptions: options, statusCode: 200,
        data: {'code': 0, 'data': options.path == '/stations/7'
          ? {'station': {...station, 'pv_power': 0.0, 'load_power': 0.0, 'batt_power': 0.0},
              'devices': [device('A')],}
          : {'online': true, 'data_time': DateTime.now().toUtc().toIso8601String(),
              'realtime': {'pv': {'pv_total_power': 2400}, 'ac': {'output_power': 1600, 'ac_input_power': 500},
                'bat': {'battery_charge_power': 1300, 'battery_soc': 78},},},},),);
    },),);
    final result = await tester.runAsync(() => StationRepositoryImpl(StationRemoteDataSource(dio)).getDetail(7));
    final data = result!.getOrElse((_) => throw StateError('detail failed'));
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(stationId: 7,
      station: data['station'], devices: data['devices'] as List,),);
    await pump(tester, const StationDetailPage(stationId: 7));
    expect(find.text('2400'), findsNWidgets(2));
    expect(find.text('1600'), findsOneWidget);
    expect(find.text('1300'), findsOneWidget);
    expect(find.text('500'), findsOneWidget);
    final painter = tester.widgetList<CustomPaint>(find.byType(CustomPaint)).map((w) => w.painter)
        .firstWhere((p) => p.runtimeType.toString() == '_EnergyFlowPainter') as dynamic;
    expect(painter.flows as List<FlowEdge>, isNotEmpty);
    await capture(tester, 'energy_realtime_recovered');
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('first load failure offers retry instead of an endless skeleton', (tester) async {
    when(() => stationBloc.state).thenReturn(const StationError(message: 'Server error: 500'));
    await pump(tester, const StationDetailPage(stationId: 7));
    expect(find.byKey(const ValueKey('station-detail-retry')), findsOneWidget);
    await capture(tester, 'energy_load_error');
    await tester.tap(find.byKey(const ValueKey('station-detail-retry')));
    verify(() => stationBloc.add(any(that: isA<StationDetailRequested>()))).called(2);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('station shows the original gradient paths when power starts flowing', (tester) async {
    final states = StreamController<StationState>.broadcast();
    addTearDown(states.close);
    when(() => stationBloc.stream).thenAnswer((_) => states.stream);
    await pump(tester, const StationDetailPage(stationId: 7));
    final node = find.byKey(const ValueKey('station-energy-pv'));
    expect(node, findsOneWidget);
    states.add(StationDetailLoaded(stationId: 7, station: {
      ...station, 'pv_power': 2400.0, 'load_power': 1600.0,
      'batt_power': 1300.0, 'batt_soc': 78.0,
      'grid_power': 500.0, 'grid_updated_at': DateTime.now().toUtc().toIso8601String(),
    }, devices: [device('A'), device('B')],),);
    await tester.pump();
    final painter = tester.widgetList<CustomPaint>(find.byType(CustomPaint))
        .map((w) => w.painter)
        .firstWhere((p) => p.runtimeType.toString() == '_EnergyFlowPainter') as dynamic;
    final flows = painter.flows as List<FlowEdge>;
    expect(flows.any((flow) =>
        flow.from == NodePosition.top && flow.to == NodePosition.bottom &&
        flow.fromColor == AppColors.orange && flow.toColor == AppColors.blue,
    ), isTrue,);
    expect(flows.any((flow) =>
        flow.from == NodePosition.top && flow.to == NodePosition.left &&
        flow.fromColor == AppColors.orange &&
        flow.toColor == AppColors.successLight,
    ), isTrue,);
    await capture(tester, 'energy_restored');
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('restored energy diagram puts signed grid power in the right-hand node', (tester) async {
    for (final power in [1000.0, -600.0, 0.0]) {
      final snapshot = {...station, 'grid_power': power, 'batt_power': 1100.0,
        'grid_updated_at': DateTime.now().toUtc().toIso8601String(),};
      when(() => stationBloc.state).thenReturn(StationDetailLoaded(
        stationId: 7, station: snapshot, devices: [device('A')],),);
      await pump(tester, const StationDetailPage(stationId: 7));
      final grid = find.byKey(const ValueKey('station-energy-grid-reading'));
      final battery = find.byKey(const ValueKey('station-energy-battery'));
      final label = power > 0 ? 'Grid Input' : power < 0 ? 'Grid Output' : 'Grid';
      expect(tester.getCenter(grid).dx, greaterThan(tester.getCenter(battery).dx));
      expect(tester.getCenter(grid).dy, tester.getCenter(battery).dy);
      expect(find.descendant(of: grid, matching: find.text(label)), findsOneWidget);
      expect(
        find.descendant(
          of: grid,
          matching: find.text(power.abs().toStringAsFixed(0)),
        ),
        findsOneWidget,
      );
      final painter = tester.widgetList<CustomPaint>(find.byType(CustomPaint))
          .map((widget) => widget.painter)
          .firstWhere((painter) => painter.runtimeType.toString() == '_EnergyFlowPainter') as dynamic;
      final flows = painter.flows as List<FlowEdge>;
      expect(flows.any((flow) => flow.from.name == 'right'), power > 0);
      expect(flows.any((flow) => flow.to.name == 'right'), power < 0);
      await capture(tester, power > 0 ? 'grid_import' : power < 0 ? 'grid_export' : 'grid_zero');
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('station energy metrics fit 320px at large system text scale', (tester) async {
    await pump(tester, const StationDetailPage(stationId: 7), width: 320, scale: 1.8);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('energy diagram fits small screens in both themes with large text', (tester) async {
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(
      stationId: 7, station: {...station, 'pv_power': 2400.0,
        'load_power': 1600.0, 'batt_power': -600.0, 'batt_soc': 78.0,
        'grid_power': -800.0, 'grid_updated_at': DateTime.now().toUtc().toIso8601String(),},
      devices: [device('A')],),);
    for (final dark in [false, true]) {
      await pump(tester, const StationDetailPage(stationId: 7),
          width: 320, scale: 1.8, dark: dark,);
      await capture(tester, dark ? 'energy_320_dark' : 'energy_320_light');
      await tester.pumpWidget(const SizedBox());
    }
  });

  testWidgets('grid sample clears when it expires without a new response', (tester) async {
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(
      stationId: 7, station: {...station, 'grid_power': 800.0,
        'grid_updated_at': DateTime.now().toUtc().toIso8601String(),},
      devices: [device('A')],),);
    await pump(tester, const StationDetailPage(stationId: 7));
    final grid = find.byKey(const ValueKey('station-energy-grid-reading'));
    Finder reading(String value) => find.descendant(of: grid, matching: find.text(value));
    expect(reading('800'), findsOneWidget);
    await tester.pump(const Duration(minutes: 5, seconds: 1));
    expect(reading('800'), findsNothing);
    expect(reading('—'), findsOneWidget);
    await capture(tester, 'grid_expired');
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('aggregate batteries require explicit owner selection and history preserves owner/timezone', (tester) async {
    final router = await pump(tester, const StationDetailPage(stationId: 7));
    await tester.tap(find.byKey(const ValueKey('station-energy-battery')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    expect(router.routeInformationProvider.value.uri.path, '/source');
    expect(find.byKey(const ValueKey('storage-choice-A')), findsOneWidget);
    expect(find.byKey(const ValueKey('storage-choice-B')), findsOneWidget);
    await tester.tap(find.byKey(const ValueKey('storage-choice-B')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    expect(tester.widget<DeviceStoragePage>(find.byType(DeviceStoragePage)).sn, 'B');
    await tester.tap(find.byKey(const ValueKey('storage-history')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.text('HISTORY B Europe/Berlin'), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('selected inverter battery opens that owner without a chooser', (tester) async {
    await pump(tester, const StationDetailPage(stationId: 7));
    await tester.tap(find.text('All').last);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    await tester.tap(find.text('B').last);
    await tester.pump(const Duration(milliseconds: 600));
    await tester.tap(find.byKey(const ValueKey('station-energy-battery')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    expect(tester.widget<DeviceStoragePage>(find.byType(DeviceStoragePage)).sn, 'B');
    expect(find.byKey(const ValueKey('storage-choice-A')), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('selected inverter energy flow uses measured battery power when current is unavailable', (tester) async {
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(
      stationId: 7, station: station, devices: [device('A', hasBattery: false), device('B', hasBattery: false)],
    ),);
    when(() => realtimeService.getLatestData('A')).thenReturn(
      InverterRealtime.fromJson({
        'device_sn': 'A',
        'updated_at': DateTime.now().toUtc().toIso8601String(),
        'bat': {'data': {'battery_soc': 63, 'battery_voltage': 51.2,
          'battery_current': null, 'battery_charge_power': 600,
          'battery_discharge_power': 0,},},
      }),
    );
    await pump(tester, const StationDetailPage(stationId: 7));
    await tester.tap(find.text('All').last);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    await tester.tap(find.text('A').last);
    await tester.pump(const Duration(milliseconds: 600));
    final batteryNode = find.byKey(const ValueKey('station-energy-battery'));
    expect(find.descendant(of: batteryNode, matching: find.text('600')), findsOneWidget);
    expect(find.descendant(of: batteryNode, matching: find.text('63%')), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('station listens for selected power changes and stops its refresh on disposal', (tester) async {
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(
      stationId: 7, station: station, devices: [device('A', hasBattery: false), device('B', hasBattery: false)],
    ),);
    InverterRealtime reading(double power) => InverterRealtime.fromJson({
      'device_sn': 'A', 'updated_at': DateTime.now().toUtc().toIso8601String(),
      'bat': {'data': {'battery_soc': 63,
        'battery_voltage': 51.2, 'battery_power': power,},},
    });
    var latest = reading(600);
    when(() => realtimeService.getLatestData('A')).thenAnswer((_) => latest);
    await pump(tester, const StationDetailPage(stationId: 7));
    await tester.tap(find.text('All').last);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    await tester.tap(find.text('A').last);
    await tester.pump(const Duration(milliseconds: 600));
    latest = reading(725);
    realtimeUpdates.add(latest);
    await tester.pump();
    final batteryNode = find.byKey(const ValueKey('station-energy-battery'));
    expect(find.descendant(of: batteryNode, matching: find.text('725')), findsOneWidget);
    verify(() => realtimeService.refresh('A')).called(1);
    await tester.pump(const Duration(seconds: 61));
    verify(() => realtimeService.refresh('A')).called(1);
    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 61));
    verifyNever(() => realtimeService.refresh('A'));
  });

  testWidgets('station aggregate refreshes from server once per cycle without event request floods', (tester) async {
    await pump(tester, const StationDetailPage(stationId: 7));
    verify(() => stationBloc.add(any(that: isA<StationDetailRequested>()))).called(1);
    realtimeUpdates.add(const InverterRealtime(deviceSN: 'OTHER'));
    await tester.pump();
    verifyNever(() => stationBloc.add(any(that: isA<StationDetailRequested>())));
    realtimeUpdates.add(const InverterRealtime(deviceSN: 'A'));
    await tester.pump();
    verifyNever(() => stationBloc.add(any(that: isA<StationDetailRequested>())));
    await tester.pump(const Duration(seconds: 61));
    verify(() => stationBloc.add(any(that: isA<StationDetailRequested>()))).called(1);
    await tester.pumpWidget(const SizedBox());
  });

  for (final stale in [false, true]) {
    testWidgets('selected battery is unavailable when ${stale ? 'legacy telemetry expires' : 'its gateway is offline despite another online inverter'}', (tester) async {
      when(() => stationBloc.state).thenReturn(StationDetailLoaded(
        stationId: 7, station: station, devices: [
          {...device('A', hasBattery: false), 'status': stale ? 1 : 0},
          device('B', hasBattery: false),
        ],
      ),);
      when(() => realtimeService.getLatestData('A')).thenReturn(InverterRealtime.fromJson({
        'device_sn': 'A',
        'updated_at': DateTime.now().toUtc().subtract(Duration(minutes: stale ? 6 : 0)).toIso8601String(),
        'battery_soc': 63, 'battery_power': 600,
      },),);
      await pump(tester, const StationDetailPage(stationId: 7));
      await tester.tap(find.text('All').last);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 600));
      await tester.tap(find.text('A').last);
      await tester.pump(const Duration(milliseconds: 600));
      final batteryNode = find.byKey(const ValueKey('station-energy-battery'));
      expect(find.descendant(of: batteryNode, matching: find.text('—')), findsOneWidget);
      expect(find.descendant(of: batteryNode, matching: find.textContaining('%')), findsNothing);
      expect(find.descendant(of: batteryNode, matching: find.text('0')), findsNothing);
      await tester.pumpWidget(const SizedBox());
    });
  }

  for (final summary in [false, true]) {
    testWidgets('selected ${summary ? 'CMD08' : 'legacy'} battery expires without a new response or stream event', (tester) async {
      final snapshot = battery();
      when(() => stationBloc.state).thenReturn(StationDetailLoaded(
        stationId: 7, station: station, devices: [
          device('A', hasBattery: false), device('B', hasBattery: false),
        ],
      ),);
      when(() => realtimeService.getLatestData('A')).thenReturn(InverterRealtime.fromJson({
        'device_sn': 'A',
        'updated_at': DateTime.now().toUtc().toIso8601String(),
        if (summary) 'bms_summary': {...snapshot, 'voltage': 50, 'current': -12, 'soc': 63}
        else ...{'battery_soc': 63, 'battery_power': -600},
      },),);
      await pump(tester, const StationDetailPage(stationId: 7));
      await tester.tap(find.text('All').last);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 600));
      await tester.tap(find.text('A').last);
      await tester.pump(const Duration(milliseconds: 600));
      final batteryNode = find.byKey(const ValueKey('station-energy-battery'));
      expect(find.descendant(of: batteryNode, matching: find.text('600')), findsOneWidget);
      final flowPaint = find.byWidgetPredicate((w) => w is CustomPaint && w.painter.runtimeType.toString() == '_EnergyFlowPainter');
      expect(((tester.widget<CustomPaint>(flowPaint).painter as dynamic).flows as List<FlowEdge>), isNotEmpty);
      // Polling returns no changed sample; only the expiry transition can
      // invalidate the values captured by the energy-flow AnimatedBuilder.
      await tester.pump(Duration(seconds: summary ? 211 : 301));
      expect(find.descendant(of: batteryNode, matching: find.text('—')), findsOneWidget);
      expect(find.descendant(of: batteryNode, matching: find.textContaining('%')), findsNothing);
      expect(((tester.widget<CustomPaint>(flowPaint).painter as dynamic).flows as List<FlowEdge>), isEmpty);
      await tester.pumpWidget(const SizedBox());
    });
  }

  testWidgets('overview pull to refresh requests the selected battery source', (tester) async {
    await pump(tester, const StationDetailPage(stationId: 7));
    await tester.tap(find.text('All').last);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    await tester.tap(find.text('A').last);
    await tester.pump(const Duration(milliseconds: 600));
    verify(() => realtimeService.refresh('A')).called(1);
    await tester.widget<StyledRefreshIndicator>(find.byType(StyledRefreshIndicator).first).onRefresh();
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));
    verify(() => realtimeService.refresh('A')).called(1);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('no BMS and collector placeholders never create a battery target', (tester) async {
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(stationId: 7,
      station: station, devices: [device('A', hasBattery: false),
        {...device('C'), 'model_category': 'collector'},],),);
    final router = await pump(tester, const StationDetailPage(stationId: 7));
    await tester.tap(find.byKey(const ValueKey('station-energy-battery')));
    await tester.pump(const Duration(milliseconds: 600));
    expect(router.routeInformationProvider.value.uri.path, '/source');
    expect(find.byKey(const ValueKey('storage-choice-C')), findsNothing);
    expect(find.textContaining('No storage battery connected'), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('station inverter children deduplicate SNs and do not nest batteries under collectors', (tester) async {
    when(() => stationBloc.state).thenReturn(StationDetailLoaded(stationId: 7,
      station: station, devices: [device('A'), device('A'),
        {...device('C'), 'model_category': 'collector'},],),);
    await pump(tester, const StationDetailPage(stationId: 7, initialTab: 2));
    expect(find.byKey(const ValueKey('battery-A')), findsOneWidget);
    expect(find.byKey(const ValueKey('battery-C')), findsNothing);
    await tester.tap(find.byKey(const ValueKey('battery-A')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.byType(DeviceStoragePage), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });

  testWidgets('detail visible history is cloud only', (tester) async {
    await pump(tester, const DeviceRealtimePage(sn: 'B', type: 'inv'));
    expect(find.byKey(const ValueKey('device-detail-history')), findsOneWidget);
    await tester.tap(find.byKey(const ValueKey('device-detail-history')));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.textContaining('HISTORY B '), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
    when(() => mode.isLocal).thenReturn(true);
    await pump(tester, const DeviceRealtimePage(sn: 'B', type: 'inv'));
    expect(find.byIcon(Icons.history_rounded), findsNothing);
    expect(find.byIcon(Icons.battery_charging_full_rounded), findsNothing);
    await tester.pumpWidget(const SizedBox());
    await pump(tester, const DeviceStoragePage(sn: 'B'));
    expect(find.byKey(const ValueKey('storage-history')), findsNothing);
    await tester.pumpWidget(const SizedBox());
  });

  for (final width in [320, 390]) {
    testWidgets('real station action sheet $width large text flat aligned icons', (tester) async {
      when(() => stationBloc.state).thenReturn(StationSummaryLoaded(
        stations: [station], summary: const {},),);
      await pump(tester, const HomePage(), width: width, scale: 1.5,
        locale: const Locale('zh'),);
      await tester.longPress(find.text('Solar Station'));
      await tester.pump(const Duration(milliseconds: 600));
      final sheet = find.byType(BottomSheet);
      final iconBoxes = tester.widgetList<Container>(find.descendant(
        of: sheet, matching: find.byType(Container),),).where((container) =>
          container.constraints?.maxWidth == 44 && container.constraints?.maxHeight == 44,).toList();
      expect(iconBoxes, hasLength(5));
      for (final container in iconBoxes) {
        final decoration = container.decoration! as BoxDecoration;
        expect(decoration.gradient, isNull);
        expect(decoration.boxShadow, isNull);
      }
      expect(iconBoxes.map((c) => (c.decoration! as BoxDecoration).color).toSet().length,
        greaterThanOrEqualTo(4),);
      await capture(tester, 'station-actions-$width-large');
      await tester.pumpWidget(const SizedBox());
    });

    for (final legacy in [false, true]) {
      testWidgets('real storage $width large text ${legacy ? 'legacy' : 'summary'} navigation', (tester) async {
        if (legacy) {
          payload = {'bms_online': 1, 'bms_soc': 80.5,
          'bms_soh': 98, 'battery_voltage': 51.2, 'battery_current': -12,};
        }
        await pump(tester, const DeviceStoragePage(sn: 'B'), width: width,
          scale: 1.5, locale: const Locale('zh'),);
        for (var tab = 0; tab < 3; tab++) {
          await tester.tap(find.byKey(ValueKey('bms-tab-$tab')));
          await tester.pump(const Duration(milliseconds: 300));
          await capture(tester, 'storage-${legacy ? 'legacy' : 'summary'}-$width-large-tab$tab');
        }
        await tester.pumpWidget(const SizedBox());
      });
    }
  }
}
