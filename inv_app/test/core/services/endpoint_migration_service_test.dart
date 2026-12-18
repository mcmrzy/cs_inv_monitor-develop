import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:inv_app/core/config/app_config.dart';
import 'package:inv_app/core/services/endpoint_migration_service.dart';
import 'package:shared_preferences/shared_preferences.dart';

const key = '2152f8d19b791d24453242e15f2eab6cb7cffa7b6a5ed30097960e069881db12';
const payload =
    'eyJzY29wZSI6ImFwcCIsInJldmlzaW9uIjo3LCJhcGlfYmFzZV91cmwiOiJodHRwczovL2FwaS1uZXcuZXhhbXBsZS50ZXN0L2FwaS92MSJ9';
const signature =
    '2d0ba2dc3031caf3c906fb777834718a9e6dfa6392e4faade2d5f728b7c80f7435c52f9fc393c2e4ef6b7de0d786130795f6e5372c14889e855157dc2b23f40c';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  setUp(() {
    SharedPreferences.setMockInitialValues({});
    AppConfig.useVerifiedApiBaseUrl(AppConfig.defaultApiBaseUrl);
  });

  test('persists the signed route only after an unauthenticated probe succeeds',
      () async {
    final prefs = await SharedPreferences.getInstance();
    var probeStatus = 503;
    final hosts = <String>[];
    final cohorts = <String>{};
    final service = EndpointMigrationService(
      prefs,
      origin: 'https://config.example.test',
      publicKey: key,
      createClient: () => MockClient((request) async {
        hosts.add(request.url.host);
        expect(request.followRedirects, isFalse);
        expect(request.headers['authorization'], isNull);
        cohorts.add(request.headers['X-Endpoint-Cohort']!);
        expect(request.url.path, '/api/v1/config/endpoints/v1/app');
        return http.Response(
          jsonEncode({
            'code': 0,
            'data': {'payload': payload, 'signature': signature},
          }),
          request.url.host == 'config.example.test' ? 200 : probeStatus,
        );
      }),
    );
    await service.refresh();
    expect(AppConfig.apiBaseUrl, AppConfig.defaultApiBaseUrl);
    expect(prefs.getString('signed_api_endpoint_v1'), isNull);
    probeStatus = 200;
    await service.refresh();
    expect(AppConfig.apiBaseUrl, 'https://api-new.example.test/api/v1');
    expect(prefs.getString('signed_api_endpoint_v1'), contains(payload));
    expect(cohorts, {prefs.getInt('api_endpoint_cohort_v1').toString()});
    expect(hosts, [
      'config.example.test',
      'api-new.example.test',
      'config.example.test',
      'api-new.example.test',
    ]);
  });

  test('invalid signature never contacts the candidate host', () async {
    final prefs = await SharedPreferences.getInstance();
    final service = EndpointMigrationService(
      prefs,
      origin: 'https://config.example.test',
      publicKey: key,
      createClient: () => MockClient((request) async {
        expect(request.url.host, 'config.example.test');
        return http.Response(
          jsonEncode({
            'code': 0,
            'data': {
              'payload': payload,
              'signature': signature.replaceFirst('2d', '00'),
            },
          }),
          200,
        );
      }),
    );
    await service.refresh();
    expect(AppConfig.apiBaseUrl, AppConfig.defaultApiBaseUrl);
    expect(prefs.getString('signed_api_endpoint_v1'), isNull);
  });
}
