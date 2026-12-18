import 'package:dio/dio.dart';
import 'package:inv_app/core/utils/api_response.dart';
import 'package:inv_app/core/utils/device_command_state.dart';

typedef CommandDispatch = ({String taskId, bool uncertain, String? status});

String? _taskId(Object? value) {
  if (value is num && value.isFinite) return value.toString();
  if (value is String && value.trim().isNotEmpty) return value.trim();
  return null;
}

/// Only a receipt for this task can confirm execution. Retry transient reads,
/// never the original action. Return null if the caller leaves the page.
Future<({String status, String? message})?> waitForCommandReceipt(
  Dio dio,
  String sn,
  String taskId, {
  bool Function()? isActive,
}) async {
  final timer = Stopwatch()..start();
  for (var i = 0; i < 35 && timer.elapsed < const Duration(seconds: 35); i++) {
    if (isActive?.call() == false) return null;
    Map<String, dynamic>? record;
    try {
      record = await fetchCommandReceipt(dio, sn, taskId);
    } on DioException catch (error) {
      final code = error.response?.statusCode;
      if (CancelToken.isCancel(error) || (code != null && code < 500)) rethrow;
    }
    if (isActive?.call() == false) return null;
    if (record != null) {
      final status = deviceCommandStatus(record);
      if (isTerminalDeviceCommand(status)) {
        return (status: status, message: record['result_message']?.toString());
      }
    }
    await Future<void>.delayed(const Duration(seconds: 1));
  }
  return (status: 'timeout', message: null);
}

/// Send exactly once. A lost transport acknowledgement may still leave a
/// live task. Only the server's explicit DELIVERY_UNKNOWN permits recovery.
Future<CommandDispatch> dispatchDeviceCommand(
  Dio dio,
  String sn,
  String command,
  Map<String, dynamic> params,
) async {
  dynamic body;
  try {
    final response = await dio.post(
      '/devices/by-sn/${Uri.encodeComponent(sn)}/control',
      data: {'command': command, 'params': params},
    );
    body = response.data;
  } on DioException catch (error) {
    body = error.response?.data;
    if (body is! Map || body['reject_code'] != 'DELIVERY_UNKNOWN') rethrow;
  }
  if (body is Map && body['reject_code'] == 'DELIVERY_UNKNOWN') {
    final id = _taskId(body['task_id']);
    if (id == null) throw const FormatException('Missing command task ID');
    return (taskId: id, uncertain: true, status: null);
  }
  final data = unwrapApiResponse<Map<String, dynamic>>(
    body,
    validate: (value) =>
        value is Map<String, dynamic> && _taskId(value['task_id']) != null,
    expected: 'an object containing task_id',
  );
  return (
    taskId: _taskId(data['task_id'])!,
    uncertain: false,
    status: deviceCommandStatus(data),
  );
}

Future<Map<String, dynamic>?> fetchCommandReceipt(
  Dio dio,
  String sn,
  String taskId,
) async {
  final response = await dio.get(
    '/devices/by-sn/${Uri.encodeComponent(sn)}/commands',
    queryParameters: {'task_id': taskId, 'page_size': 1},
  );
  final page = unwrapApiResponse<Map<String, dynamic>>(
    response.data,
    validate: (value) =>
        value is Map<String, dynamic> && value['items'] is List,
    expected: 'command history',
  );
  for (final item
      in (page['items'] as List).whereType<Map<String, dynamic>>()) {
    if (_taskId(item['task_id']) == taskId &&
        (item['device_sn'] == null || item['device_sn'] == sn)) {
      return item;
    }
  }
  return null;
}
