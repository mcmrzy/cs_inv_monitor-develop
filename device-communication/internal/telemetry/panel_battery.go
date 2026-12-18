package telemetry

import (
	"encoding/binary"
	"fmt"
	"time"
)

// Layout 1 mirrors panel_bms_wire_t. Its flags are vendor-specific, never
// CMD08 bit fields. The panel normalizes current to discharge positive.
func decodePanelBattery(b []byte, raw []int, age uint32, reported time.Time) (map[string]any, error) {
	u16 := func(i int) uint16 { return binary.LittleEndian.Uint16(b[i:]) }
	u32 := func(i int) uint32 { return binary.LittleEndian.Uint32(b[i:]) }
	proto, groups := b[0], b[1]
	if proto < 1 || proto > 3 || groups&1 == 0 || groups&0x30 != 0 || (groups&0xc0 != 0 && groups&4 == 0) {
		return nil, fmt.Errorf("invalid panel protocol or valid groups: %d/%02x", proto, groups)
	}
	scale, divisor := 1.0, 100.0
	if proto == 1 {
		scale = 10
	}
	if proto == 3 {
		divisor = 1000
	}
	voltage := float64(u32(4)) / divisor
	soc, soh := float64(u16(2))/scale, float64(u16(12))/scale
	if soc > 100 || soh > 100 || voltage <= 0 || voltage > 6553.5 || (proto == 3 && u32(4) >= 65535) {
		return nil, fmt.Errorf("invalid panel pack values")
	}
	reported = reported.UTC()
	s := map[string]any{
		"layout": 1, "decoder_revision": 1, "protocol": []string{"", "CSERGY", "JBD A14", "PYLON"}[proto],
		"raw_bytes": raw, "age_ms": age, "bms_online": 0, "valid_groups": groups & 15,
		"updated_at":  reported.Add(-time.Duration(age) * time.Millisecond).Format(time.RFC3339Nano),
		"reported_at": reported.Format(time.RFC3339Nano), "expires_at": reported.Add(210 * time.Second).Format(time.RFC3339Nano),
	}
	// Match the panel's acquisition freshness. A new heartbeat may contain
	// the last sample after the battery has stopped answering.
	if age >= 5000 {
		return s, nil
	}
	s["bms_online"] = 1
	s["soc"], s["soh"], s["soc_raw"], s["soh_raw"] = soc, soh, u16(2), u16(12)
	s["voltage"], s["current"] = voltage, -float64(int32(u32(8)))/100
	if groups&2 != 0 {
		s["vendor_warning"], s["vendor_protection"] = u16(14), u16(16)
	}
	if groups&4 != 0 && u16(26) > u16(28) && u16(28) > 0 {
		s["charge_limit_v"], s["discharge_limit_v"] = float64(u16(26))/10, float64(u16(28))/10
		s["charge_allowed"], s["discharge_allowed"] = groups&0x80 != 0, groups&0x40 != 0
		if groups&0x80 != 0 && u16(30) > 0 {
			s["charge_limit_a"] = float64(u16(30)) / 10
		}
		if groups&0x40 != 0 && u16(32) > 0 {
			s["discharge_limit_a"] = float64(u16(32)) / 10
		}
	}
	// Pre-0.6.58 A14 snapshots had an unused zero word and no demand block.
	// New panels use FFFF when the optional block did not arrive.
	if u16(34) != 65535 && (proto != 2 || groups&4 != 0 || u16(34) != 0) {
		s["cycle_count"] = u16(34)
	}
	if lo, hi := u16(22), u16(24); lo >= 2331 && lo <= hi && hi <= 3981 {
		s["min_cell_temp"], s["max_cell_temp"] = float64(int(lo)-2731)/10, float64(int(hi)-2731)/10
	}
	var cells [32]*float64
	var count int
	var lo, hi uint16
	if groups&8 != 0 {
		for i := range cells {
			mv := u16(36 + 2*i)
			if mv == 0 || mv > 8191 {
				continue
			}
			value := float64(mv)
			cells[i] = &value
			count = i + 1
			if lo == 0 || mv < lo {
				lo = mv
			}
			if mv > hi {
				hi = mv
			}
		}
	}
	s["cell_voltages"] = cells[:count]
	// A group may return only extrema, without identifying a single cell.
	if minMV, maxMV := u16(18), u16(20); minMV > 0 && maxMV >= minMV && maxMV <= 8191 {
		lo, hi = minMV, maxMV
	}
	if lo > 0 {
		s["min_cell_voltage"], s["max_cell_voltage"], s["cell_delta_mv"] = lo, hi, hi-lo
	}
	return s, nil
}
