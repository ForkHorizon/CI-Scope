// Package machine reads the Mac's lid, power, display and heat signals and decides whether the agent may work.
package machine

// Lid is the position of the lid.
type Lid string

// Power is where the Mac draws its power from.
type Power string

// Display says whether an external display is connected.
type Display string

// Thermal is the system's thermal level, named as in NSProcessInfo.thermalState.
type Thermal string

const (
	LidOpen    Lid = "open"
	LidClosed  Lid = "closed"
	LidUnknown Lid = "unknown"

	PowerAC      Power = "ac"
	PowerBattery Power = "battery"
	PowerUnknown Power = "unknown"

	DisplayYes     Display = "yes"
	DisplayNo      Display = "no"
	DisplayUnknown Display = "unknown"

	ThermalNominal  Thermal = "nominal"
	ThermalFair     Thermal = "fair"
	ThermalSerious  Thermal = "serious"
	ThermalCritical Thermal = "critical"
	ThermalUnknown  Thermal = "unknown"

	// PercentUnknown is the battery percent that could not be read.
	PercentUnknown = -1
)

// Signals is one reading of the machine. Any other value than the constants above counts as unknown.
type Signals struct {
	Lid             Lid
	Power           Power
	BatteryPercent  int
	ExternalDisplay Display
	Thermal         Thermal
	// At is when the reading began.
	At Moment
}

// Unknown is a reading in which nothing could be read.
func Unknown() Signals {
	return Signals{Lid: LidUnknown, Power: PowerUnknown, BatteryPercent: PercentUnknown, ExternalDisplay: DisplayUnknown, Thermal: ThermalUnknown}
}
