package accelerator

// Clock limits: what gpuworks_gpu_throttle_reasons (nvidia-smi
// clocks_event_reasons.active, nvmlClocksEventReasons) says holds a card
// below its maximum clock, as codes a client renders in its own words. The
// agent forwards the raw bitmask; this is the one place its bits are read.
//
// Only reasons that cost speed under load are named. An idle card (0x1), an
// administrator's application clocks (0x2), sync boost (0x10) and display
// clocks (0x100) are left out: they are the card working as configured.
const (
	// ClockLimitPowerCap: the card is at its software power limit. Normal
	// for a card under full load; it is what a lower power limit costs.
	ClockLimitPowerCap = "POWER_CAP"
	// ClockLimitHWSlowdown: the hardware slows the clocks (overheating,
	// a power supply asserting slowdown).
	ClockLimitHWSlowdown = "HW_SLOWDOWN"
	// ClockLimitSWThermal: the driver lowers the clocks to stay below the
	// card's thermal limit.
	ClockLimitSWThermal = "SW_THERMAL"
	// ClockLimitHWThermal: the hardware lowers the clocks because the card
	// is too hot.
	ClockLimitHWThermal = "HW_THERMAL"
	// ClockLimitHWPowerBrake: an external power brake (the chassis or
	// power supply) slows the card.
	ClockLimitHWPowerBrake = "HW_POWER_BRAKE"
)

// Clock limit levels: a limit at ClockLevelWarning means the card is
// degraded and should be looked at; ClockLevelInfo is worth knowing but
// normal under load. ClockLevelOK is a card nothing holds back.
const (
	ClockLevelOK      = "ok"
	ClockLevelInfo    = "info"
	ClockLevelWarning = "warning"
)

// ClockLimit is one decoded reason with its level.
type ClockLimit struct {
	Code  string
	Level string
}

var clockLimitBits = []struct {
	bit  uint64
	code string
	lvl  string
}{
	{0x20, ClockLimitSWThermal, ClockLevelWarning},
	{0x40, ClockLimitHWThermal, ClockLevelWarning},
	{0x8, ClockLimitHWSlowdown, ClockLevelWarning},
	{0x80, ClockLimitHWPowerBrake, ClockLevelWarning},
	{0x4, ClockLimitPowerCap, ClockLevelInfo},
}

// ClockLimits decodes a throttle-reasons bitmask into the limits it names,
// most severe first, and the worst level among them (ClockLevelOK for none).
func ClockLimits(mask uint64) ([]ClockLimit, string) {
	limits := []ClockLimit{}
	for _, b := range clockLimitBits {
		if mask&b.bit != 0 {
			limits = append(limits, ClockLimit{Code: b.code, Level: b.lvl})
		}
	}
	if len(limits) == 0 {
		return limits, ClockLevelOK
	}
	// clockLimitBits lists every warning before any info.
	return limits, limits[0].Level
}
