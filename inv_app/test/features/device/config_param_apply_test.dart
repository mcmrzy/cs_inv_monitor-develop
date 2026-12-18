import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:inv_app/features/device/domain/services/config_param_apply.dart';

class _CaptureAdapter implements HttpClientAdapter {
  final List<RequestOptions> requests = [];
  final List<Object> bodies = [];

  @override
  void close({bool force = false}) {}

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    requests.add(options);
    bodies.add(options.data);
    return ResponseBody.fromString(
      '{"code":0,"message":"success","data":{"task_id":"task-${requests.length}"}}',
      200,
      headers: {
        Headers.contentTypeHeader: [Headers.jsonContentType],
      },
    );
  }
}

void main() {
  test('lost delivery reply polls only the original task and never resends',
      () async {
    final dio = Dio();
    final calls = <RequestOptions>[];
    dio.interceptors.add(
      InterceptorsWrapper(
        onRequest: (options, handler) {
          calls.add(options);
          if (options.method == 'POST') {
            handler.reject(
              DioException(
                requestOptions: options,
                response: Response(
                  requestOptions: options,
                  statusCode: 503,
                  data: {
                    'reject_code': 'DELIVERY_UNKNOWN',
                    'task_id': 'original',
                  },
                ),
              ),
            );
            return;
          }
          handler.resolve(
            Response(
              requestOptions: options,
              data: {
                'code': 0,
                'data': {
                  'items': [
                    {'task_id': 'other', 'status': 'failed'},
                    {
                      'task_id': 'original',
                      'device_sn': 'SN002',
                      'status': 'failed',
                    },
                    {
                      'task_id': 'original',
                      'status': 'success',
                      'response_data': {'stage': 'completed'},
                    },
                  ],
                },
              },
            ),
          );
        },
      ),
    );
    final verified = <String>[];
    await applyConfigParamWrites(
      dio: dio,
      sn: 'SN001',
      changes: {'set_buzzer': true},
      verifyReadback: true,
      onVerified: (_, id) => verified.add(id),
    );
    expect(calls.map((r) => r.method), ['POST', 'GET']);
    expect(calls.last.queryParameters, {'task_id': 'original', 'page_size': 1});
    expect(verified, ['original']);
  });

  test('transient receipt failure retries only GET and stops at bare success',
      () async {
    final dio = Dio();
    final methods = <String>[];
    dio.interceptors.add(
      InterceptorsWrapper(
        onRequest: (options, handler) {
          methods.add(options.method);
          if (methods.length == 2) {
            handler.reject(
              DioException(
                requestOptions: options,
                type: DioExceptionType.connectionError,
              ),
            );
            return;
          }
          handler.resolve(
            Response(
              requestOptions: options,
              data: {
                'code': 0,
                'data': options.method == 'POST'
                    ? {'task_id': 7}
                    : {
                        'items': [
                          {'task_id': 7, 'status': 'success'},
                        ],
                      },
              },
            ),
          );
        },
      ),
    );
    await expectLater(
      applyConfigParamWrites(
        dio: dio,
        sn: 'SN001',
        changes: {'first': 1, 'second': 2},
        verifyReadback: true,
      ),
      throwsA(
        isA<ConfigParamWriteFailure>()
            .having((e) => e.taskId, 'task ID', '7')
            .having((e) => e.outcome, 'outcome', 'unconfirmed'),
      ),
    );
    expect(methods, ['POST', 'GET', 'GET']);
  });

  for (final body in [
    {'reject_code': 'DELIVERY_UNKNOWN', 'task_id': '   '},
    {'reject_code': 'DEVICE_OFFLINE', 'task_id': 'unrelated'},
  ]) {
    test('no receipt lookup or replay for $body', () async {
      final dio = Dio();
      final methods = <String>[];
      dio.interceptors.add(
        InterceptorsWrapper(
          onRequest: (options, handler) {
            methods.add(options.method);
            handler.reject(
              DioException(
                requestOptions: options,
                response: Response(
                  requestOptions: options,
                  statusCode: 403,
                  data: body,
                ),
              ),
            );
          },
        ),
      );
      await expectLater(
        applyConfigParamWrites(
          dio: dio,
          sn: 'SN001',
          changes: {'first': 1, 'second': 2},
          verifyReadback: true,
        ),
        throwsA(
          isA<ConfigParamWriteFailure>()
              .having((e) => e.taskId, 'task ID', isNull),
        ),
      );
      expect(methods, ['POST']);
    });
  }

  test('keeps the confirmed and rejected task IDs when a batch stops',
      () async {
    final dio = Dio();
    var sent = 0;
    dio.interceptors.add(
      InterceptorsWrapper(
        onRequest: (options, handler) {
          final post = options.method == 'POST';
          if (post) sent++;
          handler.resolve(
            Response(
              requestOptions: options,
              statusCode: 200,
              data: {
                'code': 0,
                'data': post
                    ? {'task_id': 'task-$sent'}
                    : {
                        'items': [
                          {
                            'task_id': 'task-$sent',
                            'status': sent == 1 ? 'success' : 'failed',
                            'data': {'stage': sent == 1 ? 'applied' : 'failed'},
                            'result_message': 'parameter rejected',
                          },
                        ],
                      },
              },
            ),
          );
        },
      ),
    );
    final confirmed = <String, String>{};
    await expectLater(
      applyConfigParamWrites(
        dio: dio,
        sn: 'SN001',
        changes: {'first': 1, 'second': 2, 'third': 3},
        verifyReadback: true,
        onVerified: (key, taskId) => confirmed[key] = taskId,
      ),
      throwsA(
        isA<ConfigParamWriteFailure>()
            .having((error) => error.paramKey, 'parameter', 'second')
            .having((error) => error.taskId, 'task ID', 'task-2'),
      ),
    );
    expect(confirmed, {'first': 'task-1'});
    expect(sent, 2);
  });

  test('applyConfigParamWrites sends one command per param_key', () async {
    final adapter = _CaptureAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'https://api.example.com/api/v1'))
      ..httpClientAdapter = adapter;

    await applyConfigParamWrites(
      dio: dio,
      sn: 'SN001',
      changes: {
        'set_output_voltage': 230,
        'set_output_priority': 1,
      },
    );

    expect(adapter.requests, hasLength(2));
    expect(adapter.requests[0].path, '/devices/by-sn/SN001/control');
    expect(adapter.bodies[0], {
      'command': 'set_output_voltage',
      'params': {'value': 230},
    });
    expect(adapter.bodies[1], {
      'command': 'set_output_priority',
      'params': {'value': 1},
    });
  });
  for (final stage in ['applied', 'submitted']) {
    test('verified Modbus writes require applied readback, stage $stage',
        () async {
      final dio = Dio();
      var sent = 0;
      dio.interceptors.add(
        InterceptorsWrapper(
          onRequest: (options, handler) {
            if (options.method == 'POST') sent++;
            handler.resolve(
              Response(
                requestOptions: options,
                statusCode: 200,
                data: {
                  'code': 0,
                  'data': options.method == 'POST'
                      ? {'task_id': 'task-1'}
                      : {
                          'items': [
                            {
                              'task_id': 'task-1',
                              'status': stage == 'submitted'
                                  ? 'submitted'
                                  : 'success',
                              'data': {'stage': stage},
                            },
                          ],
                        },
                },
              ),
            );
          },
        ),
      );
      final write = applyConfigParamWrites(
        dio: dio,
        sn: 'SN001',
        changes: {'set_overload_restart': true},
        verifyReadback: true,
      );
      if (stage == 'submitted') {
        await expectLater(write, throwsException);
      } else {
        await write;
      }
      expect(sent, 1);
    });
  }
}
