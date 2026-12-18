import 'package:bloc_test/bloc_test.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/services/connection_mode_service.dart';
import 'package:inv_app/core/services/service_locator.dart';
import 'package:inv_app/core/theme/csergy_assets.dart';
import 'package:inv_app/features/dashboard/domain/entities/dashboard_data.dart';
import 'package:inv_app/features/dashboard/presentation/bloc/dashboard_bloc.dart';
import 'package:inv_app/features/dashboard/presentation/pages/dashboard_overview_page.dart';
import 'package:inv_app/features/dashboard/presentation/widgets/device_distribution_chart.dart';
import 'package:inv_app/features/dashboard/presentation/widgets/hero_energy_card.dart';
import 'package:inv_app/l10n/app_localizations.dart';
import 'package:mocktail/mocktail.dart';

import '../../../../helpers/pump_app.dart';

class _MockDashboardBloc extends MockBloc<DashboardEvent, DashboardState>
    implements DashboardBloc {}

class _MockConnectionModeService extends Mock
    implements ConnectionModeService {}

void main() {
  late _MockDashboardBloc dashboardBloc;
  late _MockConnectionModeService connectionModeService;

  const cachedState = DashboardLoaded(
    data: DashboardData(
      todayEnergy: 0,
      totalEnergy: 0,
      deviceTotal: 0,
      onlineCount: 0,
      offlineCount: 0,
      faultCount: 0,
      trendData: [],
      stationRanking: [],
      recentAlarms: [],
      isFromCache: true,
    ),
    isSSEConnected: true,
  );

  setUp(() async {
    await getIt.reset();
    dashboardBloc = _MockDashboardBloc();
    connectionModeService = _MockConnectionModeService();
    when(() => connectionModeService.isGuestLocalMode).thenReturn(false);
    getIt.registerSingleton<ConnectionModeService>(connectionModeService);
    whenListen(
      dashboardBloc,
      const Stream<DashboardState>.empty(),
      initialState: cachedState,
    );
  });

  tearDown(() async {
    await getIt.reset();
  });

  testWidgets(
    'cached-data retry is an accessible button with a 48px touch target',
    (tester) async {
      final semantics = tester.ensureSemantics();
      final l10n =
          await AppLocalizations.delegate.load(const Locale('en', 'US'));

      await pumpApp(
        tester,
        const DashboardOverviewPage(),
        dashboardBloc: dashboardBloc,
        locale: const Locale('en', 'US'),
      );

      final retryButton = find.widgetWithText(TextButton, l10n.retry);
      expect(retryButton, findsOneWidget);

      final retrySemantics = tester.getSemantics(retryButton);
      expect(retrySemantics.label, l10n.retry);
      expect(retrySemantics.flagsCollection.isButton, isTrue);

      final size = tester.getSize(retryButton);
      expect(size.width, greaterThanOrEqualTo(48));
      expect(size.height, greaterThanOrEqualTo(48));

      semantics.dispose();
    },
  );

  testWidgets('network-unavailable error uses the dedicated retry panel',
      (tester) async {
    whenListen(
      dashboardBloc,
      const Stream<DashboardState>.empty(),
      initialState: const DashboardError(
        message: 'Failed to load, please check network',
        kind: DashboardErrorKind.networkUnavailable,
      ),
    );

    await pumpApp(
      tester,
      const DashboardOverviewPage(),
      dashboardBloc: dashboardBloc,
      locale: const Locale('zh', 'CN'),
    );

    expect(find.byKey(const Key('network-failure-panel')), findsOneWidget);
    expect(
      find.byKey(const Key('network-connection-failed-illustration')),
      findsOneWidget,
    );
    final illustration = tester.widget<Image>(
      find.byKey(const Key('network-connection-failed-illustration')),
    );
    expect(
      (illustration.image as AssetImage).assetName,
      CsergyAssets.xiaoshuoOffline,
    );
    expect(find.byKey(const Key('dashboard-generic-error')), findsNothing);
  });

  testWidgets('unavailable energy never displays a zero-generation card',
      (tester) async {
    final l10n = await AppLocalizations.delegate.load(const Locale('en', 'US'));
    whenListen(
      dashboardBloc,
      const Stream<DashboardState>.empty(),
      initialState: cachedState.copyWith(
        data: cachedState.data.copyWith(isFromCache: false),
        failedSections: {DashboardSection.statistics, DashboardSection.alarms},
      ),
    );

    await pumpApp(
      tester,
      const DashboardOverviewPage(),
      dashboardBloc: dashboardBloc,
      locale: const Locale('en', 'US'),
    );

    expect(find.widgetWithText(ListTile, l10n.todayGeneration), findsOneWidget);
    expect(find.byType(HeroEnergyCard), findsNothing);
    expect(find.byType(DeviceDistributionChart), findsOneWidget);
  });

  testWidgets('online request failure remains a generic error', (tester) async {
    whenListen(
      dashboardBloc,
      const Stream<DashboardState>.empty(),
      initialState: const DashboardError(
        message: 'Failed to load',
        kind: DashboardErrorKind.requestFailed,
      ),
    );

    await pumpApp(
      tester,
      const DashboardOverviewPage(),
      dashboardBloc: dashboardBloc,
    );

    expect(find.byKey(const Key('dashboard-generic-error')), findsOneWidget);
    expect(find.byKey(const Key('network-failure-panel')), findsNothing);
  });
}
