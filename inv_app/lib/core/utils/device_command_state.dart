/// Only capabilities explicitly advertised for this device enable a command.
Set<String> enabledDeviceCommands(List<dynamic> capabilities) => {
      for (final capability in capabilities)
        if (capability is Map &&
            capability['command_code'] is String &&
            (capability['command_code'] as String).isNotEmpty &&
            capability['is_enabled'] == true &&
            capability['can_execute'] != false)
          capability['command_code'] as String,
    };

bool canSendAcCommand(Set<String> commands, String command) =>
    const {'ac_on', 'ac_off'}.contains(command) && commands.contains(command);

bool? modbusAcOutputState(Object? voltage) {
  if (voltage is! num || !voltage.isFinite || voltage < 0) return null;
  if (voltage <= 5) return false;
  return voltage >= 200 && voltage <= 260 ? true : null;
}

bool? deviceAcOutputState(
  Map<String, dynamic> realtime, {
  bool modbus = false,
}) {
  final explicit = realtime['ac_output_on'] ?? realtime['ac_on'];
  if (explicit is bool) return explicit;
  final ac = realtime['ac'];
  final voltage = [
    if (ac is Map) ac['ac_output_voltage'],
    realtime['ac_output_voltage'],
    realtime['ac_voltage'],
    if (ac is Map) ac['voltage'],
    realtime['output_voltage'],
  ].whereType<num>().where((value) => value.isFinite && value >= 0).firstOrNull;
  if (modbus) return modbusAcOutputState(voltage);
  if (voltage != null) return voltage > 0;
  final power =
      (ac is Map ? ac['output_power'] : null) ?? realtime['output_power'];
  return power is num && power.isFinite && power > 0 ? true : null;
}

String deviceCommandStatus(Map<String, dynamic> record) {
  final status = record['status'];
  if (status is String && _failedStatuses.contains(status)) return status;
  if (status == 'timeout' || status == 'expired') return status as String;
  if (record['success'] == false) return 'failed';
  final data = record['data'];
  final response = record['response_data'];
  final stage = (data is Map ? data['stage'] : null) ??
      (response is Map ? response['stage'] : null) ??
      record['stage'];
  if (stage is String &&
      (_failedStatuses.contains(stage) ||
          stage == 'timeout' ||
          stage == 'expired')) {
    return stage;
  }
  if (status == 'submitted') return 'submitted';
  final value = stage is String && stage.isNotEmpty ? stage : status;
  if (value == 'success') return 'unconfirmed';
  return value is String ? value : 'pending';
}

const _failedStatuses = {'failed', 'cancelled', 'rejected'};

bool isSuccessfulDeviceCommand(String status) =>
    const {'applied', 'completed'}.contains(status);

bool isTerminalDeviceCommand(String status) =>
    isSuccessfulDeviceCommand(status) ||
    _failedStatuses.contains(status) ||
    const {'unconfirmed', 'submitted', 'expired', 'timeout'}.contains(status);

String deviceCommandStatusLabel(String status) {
  if (status == 'submitted') return 'control_submitted_unconfirmed';
  if (isSuccessfulDeviceCommand(status)) return 'control_applied';
  if (_failedStatuses.contains(status)) return 'control_execution_failed';
  if (const {'success', 'unconfirmed', 'expired', 'timeout'}.contains(status)) {
    return 'control_result_unknown';
  }
  if (status == 'acknowledged') return 'control_delivered';
  if (status == 'executing') return 'control_executing';
  return 'control_waiting_execution';
}
