package service

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"inv-api-server/internal/repository"
)

func TestExplicitDirectProtocolRestrictsCapabilitiesAndAllWrites(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	ctx := context.Background()
	mr.Set("device:control:dsp_protocol:DIRECT-SN", directDSPProtocol)
	s := &DeviceService{cache: rdb, deviceSrvURL: "http://unused"}
	caps, err := s.restrictControllerCapabilities(ctx, "DIRECT-SN", []repository.CommandCapability{{CommandCode: "ac_on", IsEnabled: true}, {CommandCode: "ac_off", IsEnabled: true}, {CommandCode: "set_output_priority", IsEnabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if caps[0].IsEnabled || caps[1].IsEnabled || !caps[2].IsEnabled {
		t.Fatalf("wrong direct capabilities: %#v", caps)
	}
	for _, cmd := range []string{"ac_on", "ac_off"} {
		if _, err = s.ValidateAndPrepareCommand(ctx, 1, "DIRECT-SN", cmd, nil, true); err == nil {
			t.Fatalf("validation allowed %s", cmd)
		}
		if _, err = s.SendCommand(ctx, "DIRECT-SN", cmd, nil); err == nil {
			t.Fatalf("send bypass allowed %s", cmd)
		}
		if _, err = s.SendPreparedCommand(ctx, "DIRECT-SN", &PreparedCommand{Command: cmd}); err == nil {
			t.Fatalf("prepared bypass allowed %s", cmd)
		}
	}
	legacy, err := s.restrictControllerCapabilities(ctx, "LEGACY-SN", []repository.CommandCapability{{CommandCode: "ac_on", IsEnabled: true}})
	if err != nil || !legacy[0].IsEnabled {
		t.Fatal("missing direct evidence disabled legacy ARM capability")
	}
	if err = s.checkControllerCommand(ctx, "LEGACY-SN", "ac_on"); err != nil {
		t.Fatalf("legacy command rejected: %v", err)
	}
	mr.Close()
	if err = s.checkControllerCommand(ctx, "DIRECT-SN", "ac_on"); err == nil {
		t.Fatal("Redis outage allowed unverified AC command")
	}
	if _, err = s.restrictControllerCapabilities(ctx, "DIRECT-SN", caps); err == nil {
		t.Fatal("Redis outage advertised usable capability")
	}
}

func TestModbusSystemSettingsRequireExplicitReadbackCapability(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	s := &DeviceService{cache: rdb}
	const key = "device:control:dsp_protocol:SYSTEM-SN"
	for _, protocol := range []string{modbusBatteryProtocol, modbusSystemProtocol, modbusBatteryProtocol} {
		mr.Set(key, protocol)
		minimum := modbusBatteryMinFirmware
		caps, err := s.restrictControllerCapabilities(ctx, "SYSTEM-SN", []repository.CommandCapability{
			{CommandCode: "set_modbus_inverter_mute", IsEnabled: true},
			{CommandCode: "set_modbus_auto_frequency", IsEnabled: false},
			{CommandCode: "set_soc_cutoff", MinFirmware: &minimum, IsEnabled: true},
			{CommandCode: "ac_on", IsEnabled: true},
		})
		ready := protocol == modbusSystemProtocol
		if err != nil || caps[0].IsEnabled != ready || caps[1].IsEnabled || !caps[2].IsEnabled || !caps[3].IsEnabled {
			t.Fatalf("unexpected capabilities for %q: %#v, %v", protocol, caps, err)
		}
		if err := s.checkControllerCommand(ctx, "SYSTEM-SN", "set_modbus_inverter_mute"); (err == nil) != ready {
			t.Fatalf("unexpected dispatch decision for %q: %v", protocol, err)
		}
	}
}

func TestEnergyScheduleRequiresFreshProtocolAndMinimumFirmware(t *testing.T) {
	minimum := "0.7.0"
	capability := repository.CommandCapability{
		MinFirmware: &minimum,
		UiSchema:    []byte(`{"energy_schedule_protocol":"modbus_energy_lease_v1"}`),
	}
	for _, tc := range []struct {
		protocol, firmware string
		allowed            bool
	}{
		{"", "0.7.0", false},
		{"modbus_rtu_v1.27", "0.7.0", false},
		{"modbus_energy_lease_v1", "0.6.9", false},
		{"modbus_energy_lease_v1", "0.7.0", true},
		{"modbus_energy_lease_v1", "0.7.1", true},
	} {
		if got := energyProtocolMatches(capability, energyProtocolReport{Protocol: tc.protocol, Firmware: tc.firmware}); got != tc.allowed {
			t.Errorf("%q / %q allowed=%v, want %v", tc.protocol, tc.firmware, got, tc.allowed)
		}
	}
}

func TestSixKUBatteryCapabilitiesRequireFirmwareAndConfirmedModel(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	s := &DeviceService{cache: rdb}
	minimum := modbusSixBatteryFirmware
	for _, code := range []string{"set_modbus_battery_mode", "set_max_charge_current", "set_ac_charge_current", "set_max_discharge_current", "set_low_volt_return_utl", "set_high_volt_return_bat", "set_equalize_enable", "set_equalize_voltage", "set_equalize_time", "set_equalize_interval", "set_modbus_battery_cv_voltage", "set_modbus_battery_float_voltage", "set_modbus_battery_low_alarm_voltage"} {
		cap := repository.CommandCapability{CommandCode: code, MinFirmware: &minimum, IsEnabled: true}
		for _, tc := range []struct {
			model, fw string
			ok        bool
		}{
			{"6KU", "0.6.19-modbus-unified", true}, {"6KU", "0.6.19-modbus-full", true},
			{"6KU", "0.6.18-modbus-unified", false}, {"6KU", "0.6.15-modbus-unified", false}, {"", "0.6.19-modbus-unified", false},
			{"3KU", "0.6.19-modbus-unified", false}, {"6KU", "0.6.21-bms-gw-bench", false},
		} {
			if (commandCompatibility(cap, "6KU", tc.model, tc.fw) == "") != tc.ok {
				t.Fatalf("%s: %#v", code, tc)
			}
		}
		for _, protocol := range []string{"", modbusDSPProtocol, modbusPowerProtocol, modbusSystemProtocol} {
			mr.Set("device:control:dsp_protocol:SIX", protocol)
			caps, err := s.restrictControllerCapabilities(context.Background(), "SIX", []repository.CommandCapability{cap})
			if err != nil || caps[0].IsEnabled != (protocol == modbusSystemProtocol) {
				t.Fatalf("%s/%s: %v", code, protocol, err)
			}
		}
	}
}
