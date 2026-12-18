package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/redis/go-redis/v9"
	"inv-api-server/internal/repository"
)

const (
	directDSPProtocol        = "direct_uart_03_04_25"
	modbusDSPProtocol        = "modbus_rtu_v1.27"
	modbusPowerProtocol      = modbusDSPProtocol + ":ac_power"
	modbusPowerMinFirmware   = "0.4.47-modbus-full"
	modbusBatteryProtocol    = modbusPowerProtocol + ":battery_settings"
	modbusBatteryMinFirmware = "0.4.53-modbus-full"
	modbusSixBatteryFirmware = "0.6.19-modbus-full"
	modbusSystemProtocol     = modbusBatteryProtocol + ":system_settings"
	modbusInputAlarm         = "set_modbus_input_change_alarm"
)

func isACOutputCommand(command string) bool {
	return command == "ac_on" || command == "ac_off"
}

func supportsModbusPower(protocol string) bool {
	return protocol == modbusPowerProtocol || supportsModbusBattery(protocol)
}

func supportsModbusBattery(protocol string) bool {
	return protocol == modbusBatteryProtocol || protocol == modbusSystemProtocol
}

func isModbusSystemCommand(command string) bool {
	switch command {
	case "set_modbus_power_saving", "set_modbus_auto_frequency",
		"set_modbus_battery_open_alarm", "set_modbus_inverter_mute":
		return true
	default:
		return false
	}
}

func isBatterySettingCommand(command string) bool {
	switch command {
	case "set_modbus_battery_mode", "set_modbus_battery_cv_voltage", "set_modbus_battery_float_voltage",
		"set_modbus_battery_low_alarm_voltage", "set_max_charge_current", "set_ac_charge_current",
		"set_max_discharge_current", "set_low_volt_return_utl", "set_high_volt_return_bat",
		"set_soc_cutoff", "set_soc_back_utl", "set_soc_back_bat",
		"set_equalize_enable", "set_equalize_voltage", "set_equalize_time",
		"set_equalize_timeout", "set_equalize_interval":
		return true
	default:
		return false
	}
}

func requiresModbusBatterySettings(cap repository.CommandCapability) bool {
	return cap.MinFirmware != nil && isBatterySettingCommand(cap.CommandCode) &&
		(*cap.MinFirmware == modbusBatteryMinFirmware || *cap.MinFirmware == modbusSixBatteryFirmware)
}

func (s *DeviceService) controllerProtocol(ctx context.Context, sn string) (string, error) {
	if s.cache == nil {
		return "", nil
	}
	protocol, err := s.cache.Get(ctx, "device:control:dsp_protocol:"+sn).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	} // No evidence yet; retain legacy compatibility.
	if err != nil {
		return "", fmt.Errorf("查询设备控制协议失败: %w", err)
	}
	return strings.TrimSpace(protocol), nil
}

func (s *DeviceService) checkControllerCommand(ctx context.Context, sn, command string) error {
	switch command {
	case scheduledCommand(energyACOn), scheduledCommand(energyACOff), scheduledCommand(energyCharge), scheduledCommand(energyDischarge):
		if s.modelRepo == nil {
			return NewCommandError(ErrUnsupportedCommand, "设备定时控制目录不可用", 503)
		}
		cap, err := s.getCommandCapability(ctx, sn, command)
		if err != nil || !cap.IsEnabled {
			return NewCommandError(ErrUnsupportedCommand, "设备型号尚未启用该定时动作", 400)
		}
		protocol, err := s.energyControllerProtocol(ctx, sn)
		if err != nil {
			return NewCommandError(ErrUnsupportedCommand, "设备控制协议暂不可用", 503)
		}
		if !energyProtocolMatches(*cap, protocol) {
			return NewCommandError(ErrUnsupportedCommand, "设备未上报已验证的定时控制协议", 400)
		}
		return nil
	}
	if isBatterySettingCommand(command) && s.modelRepo != nil {
		cap, err := s.getCommandCapability(ctx, sn, command)
		if err != nil {
			return NewCommandError(ErrUnsupportedCommand, "当前设备型号未启用此电池设置", 400)
		}
		if requiresModbusBatterySettings(*cap) {
			if *cap.MinFirmware == modbusSixBatteryFirmware {
				assigned, reported, firmware, identityErr := s.modelRepo.ControlIdentity(ctx, sn)
				if identityErr != nil || !cap.IsEnabled || commandCompatibility(*cap, assigned, reported, firmware) != "" {
					return NewCommandError(ErrUnsupportedCommand, "需确认 6KU 机型并升级至支持远程设置的面板固件", 400)
				}
			}
			protocol, err := s.controllerProtocol(ctx, sn)
			if err != nil {
				return NewCommandError(ErrUnsupportedCommand, "设备控制协议暂不可用", 503)
			}
			if !supportsModbusBattery(protocol) {
				return NewCommandError(ErrUnsupportedCommand, "当前通讯板未报告电池设置回读能力", 400)
			}
		}
	}
	systemCommand := isModbusSystemCommand(command)
	if !isACOutputCommand(command) && command != modbusInputAlarm && !systemCommand {
		return nil
	}
	protocol, err := s.controllerProtocol(ctx, sn)
	if err != nil {
		return NewCommandError(ErrUnsupportedCommand, "设备控制协议暂不可用", 503)
	}
	if systemCommand {
		if protocol != modbusSystemProtocol {
			return NewCommandError(ErrUnsupportedCommand, "当前通讯板未报告系统设置回读能力", 400)
		}
		return nil
	}
	if command == modbusInputAlarm {
		if !supportsModbusPower(protocol) {
			return NewCommandError(ErrUnsupportedCommand, "当前通讯板尚未支持主输入变化告警设置", 400)
		}
		return nil
	}
	if protocol == directDSPProtocol {
		return NewCommandError(ErrUnsupportedCommand, "当前控制器尚未支持交流输出开关", 400)
	}
	if protocol == modbusDSPProtocol {
		return NewCommandError(ErrUnsupportedCommand, "当前 Modbus 通讯板未报告云端开关机能力", 400)
	}
	if s.modelRepo != nil {
		capability, err := s.getCommandCapability(ctx, sn, command)
		if supportsModbusPower(protocol) && (err != nil || !capability.IsEnabled) {
			return NewCommandError(ErrUnsupportedCommand, "当前设备型号未启用开关机命令", 400)
		}
		if err == nil && requiresModbusPower(*capability) && !supportsModbusPower(protocol) {
			return NewCommandError(ErrUnsupportedCommand, "当前 Modbus 通讯板未报告云端开关机能力", 400)
		}
	}
	return nil
}

type energyProtocolReport struct {
	Protocol string `json:"protocol"`
	Firmware string `json:"firmware"`
}

func (s *DeviceService) energyControllerProtocol(ctx context.Context, sn string) (energyProtocolReport, error) {
	var report energyProtocolReport
	if s.cache == nil {
		return report, nil
	}
	payload, err := s.cache.Get(ctx, "device:control:energy_schedule_protocol:"+sn).Bytes()
	if errors.Is(err, redis.Nil) {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	err = json.Unmarshal(payload, &report)
	return report, err
}

func energyProtocolMatches(cap repository.CommandCapability, reported energyProtocolReport) bool {
	var spec struct {
		Protocol string `json:"energy_schedule_protocol"`
	}
	return reported.Protocol != "" && reported.Firmware != "" && cap.MinFirmware != nil && *cap.MinFirmware != "" &&
		json.Unmarshal(cap.UiSchema, &spec) == nil && spec.Protocol == reported.Protocol &&
		CompareModuleVersion(reported.Firmware, *cap.MinFirmware) >= 0
}

func requiresModbusPower(cap repository.CommandCapability) bool {
	return isACOutputCommand(cap.CommandCode) && cap.MinFirmware != nil && *cap.MinFirmware == modbusPowerMinFirmware
}

func (s *DeviceService) restrictControllerCapabilities(ctx context.Context, sn string, caps []repository.CommandCapability) ([]repository.CommandCapability, error) {
	protocol, err := s.controllerProtocol(ctx, sn)
	if err != nil {
		return nil, err
	}
	for i := range caps {
		capability := caps[i]
		if (isACOutputCommand(capability.CommandCode) &&
			(protocol == directDSPProtocol || protocol == modbusDSPProtocol ||
				(requiresModbusPower(capability) && !supportsModbusPower(protocol)))) ||
			(capability.CommandCode == modbusInputAlarm && !supportsModbusPower(protocol)) ||
			(requiresModbusBatterySettings(capability) && !supportsModbusBattery(protocol)) ||
			(isModbusSystemCommand(capability.CommandCode) && protocol != modbusSystemProtocol) {
			if caps[i].IsEnabled {
				caps[i].DisabledReason = "protocol_unsupported"
			}
			caps[i].IsEnabled = false
		}
	}
	return caps, nil
}
