package accelerator

import (
	"reflect"
	"testing"
)

func TestClockLimits(t *testing.T) {
	cases := []struct {
		mask   uint64
		limits []ClockLimit
		level  string
	}{
		{0x0, []ClockLimit{}, ClockLevelOK},
		// Idle, application clocks, sync boost and display clocks are the
		// card working as configured.
		{0x1 | 0x2 | 0x10 | 0x100, []ClockLimit{}, ClockLevelOK},
		{0x4, []ClockLimit{{ClockLimitPowerCap, ClockLevelInfo}}, ClockLevelInfo},
		{0x4 | 0x20, []ClockLimit{{ClockLimitSWThermal, ClockLevelWarning}, {ClockLimitPowerCap, ClockLevelInfo}}, ClockLevelWarning},
		{0x8 | 0x40 | 0x80, []ClockLimit{{ClockLimitHWThermal, ClockLevelWarning}, {ClockLimitHWSlowdown, ClockLevelWarning}, {ClockLimitHWPowerBrake, ClockLevelWarning}}, ClockLevelWarning},
	}
	for _, c := range cases {
		limits, level := ClockLimits(c.mask)
		if !reflect.DeepEqual(limits, c.limits) || level != c.level {
			t.Errorf("ClockLimits(%#x) = %v, %q; want %v, %q", c.mask, limits, level, c.limits, c.level)
		}
	}
}
