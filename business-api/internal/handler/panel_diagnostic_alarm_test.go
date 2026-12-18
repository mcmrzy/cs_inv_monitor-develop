package handler

import (
	"fmt"
	"strings"
	"testing"
)

func TestPanelDiagnosticAlarmNames(t *testing.T) {
	const sn = "SN1000000000001"
	cases := []struct {
		code int
		name string
	}{
		{0x4a03, "面板告警日志初始化失败"},
		{0x4a04, "面板告警记录写入失败"},
		{0x4a05, "面板告警上报异常"},
		{0x4a06, "面板告警时间未同步"},
		{0x4a07, "市电欠压"},
		{0x4a08, "市电过压"},
		{0x4a09, "市电断电"},
		{0x4a0a, "市电欠频"},
		{0x4a0b, "市电过频"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%x", tc.code), func(t *testing.T) {
			data := alarmV1Data{Source: 2, Code: tc.code, Level: 1, State: 1}
			if name, ok := modbusPanelAlarmName(data); !ok || name != tc.name {
				t.Errorf("panel name = %q, %t; want %q, true", name, ok, tc.name)
			}
			if name := modbusPanelAlarmEventName(2, fmt.Sprint(tc.code)); name != tc.name {
				t.Errorf("event detail name = %q; want %q", name, tc.name)
			}
			kind, _, text, level := alarmV1PushCopy(sn, data)
			if kind != "device_alarm" || level != 2 || !strings.Contains(text, tc.name) {
				t.Errorf("warning push = %s, %d, %q", kind, level, text)
			}
			data.State = 0
			kind, _, text, level = alarmV1PushCopy(sn, data)
			if kind != "alarm_cleared" || level != 0 || !strings.Contains(text, tc.name+" 已恢复") {
				t.Errorf("recovery push = %s, %d, %q", kind, level, text)
			}
			for _, source := range []int{0, 1, 3} {
				data.Source = source
				if _, ok := modbusPanelAlarmName(data); ok {
					t.Errorf("wrong source %d accepted for 0x%x", source, tc.code)
				}
			}
		})
	}
}
