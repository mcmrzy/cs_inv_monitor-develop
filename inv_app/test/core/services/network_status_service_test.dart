import 'dart:async';

import 'package:connectivity_plus/connectivity_plus.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/core/config/app_config.dart';
import 'package:inv_app/core/services/network_status_service.dart';
import 'package:mocktail/mocktail.dart';

class _Connectivity extends Mock implements Connectivity {}

void main() {
  testWidgets('one link-recovery event probes the active API immediately',
      (tester) async {
    final connectivity = _Connectivity();
    final changes = StreamController<List<ConnectivityResult>>();
    addTearDown(changes.close);
    var links = [ConnectivityResult.none];
    when(connectivity.checkConnectivity).thenAnswer((_) async => links);
    when(() => connectivity.onConnectivityChanged)
        .thenAnswer((_) => changes.stream);
    final probes = <Uri>[];
    final network = NetworkStatusService(
      connectivity: connectivity,
      probeApi: (uri) async {
        probes.add(uri);
        return true;
      },
    );
    await network.initialize();
    for (var i = 0; i < 3; i++) {
      await tester.pump(const Duration(seconds: 2));
    }
    expect(network.isOffline, isTrue);
    expect(probes, isEmpty);

    links = [ConnectivityResult.mobile];
    changes.add(links);
    await tester.pump();
    expect(network.isOnline, isTrue);
    expect(probes.single.toString(), '${AppConfig.apiBaseUrl}/config/public');
    network.dispose();
  });
}
