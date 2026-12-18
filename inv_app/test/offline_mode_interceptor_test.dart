import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mocktail/mocktail.dart';
import 'package:inv_app/core/network/offline_mode_interceptor.dart';
import 'package:inv_app/core/services/api_service.dart';
import 'package:inv_app/core/services/storage_service.dart';

class MockStorage extends Mock implements StorageService {}

void main() {
  test('offline mode blocks cloud transport and disabling it restores requests',
      () async {
    final storage = MockStorage();
    var offline = true;
    when(() => storage.getIsOfflineMode()).thenAnswer((_) async => offline);
    final dio = Dio(BaseOptions(baseUrl: 'https://example.test'));
    var transmitted = 0;
    dio.interceptors.add(OfflineModeInterceptor(storage));
    dio.interceptors.add(InterceptorsWrapper(onRequest: (options, handler) {
      transmitted++;
      handler.resolve(
          Response(requestOptions: options, statusCode: 200, data: 'ok'),);
    },),);
    await expectLater(
        dio.get<String>('/devices'),
        throwsA(isA<DioException>()
            .having((e) => e.error, 'reason', 'OFFLINE_MODE'),),);
    expect(transmitted, 0);
    final blocked = await ApiService(dio).get<String>(
      '/devices',
      fromJson: (data) => data as String,
    );
    expect(blocked.match((failure) => failure.message, (_) => null),
        'Offline mode is active',);
    offline = false;
    expect((await dio.get<String>('/devices')).data, 'ok');
    expect(transmitted, 1);
    dio.close();
  });
}
