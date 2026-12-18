import 'package:dio/dio.dart';
import 'package:inv_app/core/utils/api_response.dart';
import 'package:inv_app/core/utils/device_command_state.dart';
import 'device_command_receipt.dart';

class ConfigParamWriteFailure extends ApiBusinessException {
  final String paramKey;
  final String? taskId;
  final String? outcome;

  const ConfigParamWriteFailure(
    this.paramKey,
    this.taskId,
    String message, {
    this.outcome,
  }) : super(1, message);
}

/// 远程设置写回：按 config-schema 的 param_key 逐条下发独立命令。
///
/// Web 管理端约定：
///   POST /devices/by-sn/{sn}/control
///   `{"command": "<param_key>", "params": {"value": <工程单位值>}}`
///
/// 旧实现把多个改动塞进 `set_params` + params 映射，在 L10 等型号上
/// 会因「命令不在允许列表 / 空 args schema 拒绝未知参数」失败。
Future<void> applyConfigParamWrites({
  required Dio dio,
  required String sn,
  required Map<String, dynamic> changes,
  bool verifyReadback = false,
  bool Function()? isActive,
  void Function(String taskId)? onDeliveryUnknown,
  void Function(String paramKey, String taskId)? onVerified,
}) async {
  if (changes.isEmpty) return;
  for (final entry in changes.entries) {
    if (isActive?.call() == false) return;
    String? taskId;
    try {
      final dispatch = await dispatchDeviceCommand(
        dio,
        sn,
        entry.key,
        {'value': entry.value},
      );
      taskId = dispatch.taskId;
      if (dispatch.uncertain && isActive?.call() != false) {
        onDeliveryUnknown?.call(taskId);
      }
      if (verifyReadback || dispatch.uncertain) {
        final receipt = await waitForCommandReceipt(
          dio,
          sn,
          taskId,
          isActive: isActive,
        );
        if (receipt == null || isActive?.call() == false) return;
        if (!isSuccessfulDeviceCommand(receipt.status)) {
          throw ConfigParamWriteFailure(
            entry.key,
            taskId,
            receipt.message ?? 'Command status: ${receipt.status}',
            outcome: receipt.status,
          );
        }
        onVerified?.call(entry.key, taskId);
      }
    } catch (error) {
      if (!verifyReadback || error is ConfigParamWriteFailure) rethrow;
      final body = error is DioException ? error.response?.data : null;
      final detail =
          body is Map ? body['reject_detail'] ?? body['message'] : null;
      final unknown = taskId != null ||
          error is FormatException ||
          (error is DioException && error.response == null);
      throw ConfigParamWriteFailure(
        entry.key,
        taskId,
        detail is String ? detail : error.toString(),
        outcome: unknown ? 'unconfirmed' : null,
      );
    }
  }
}
