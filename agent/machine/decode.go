// Turns the raw values that macOS gives into signals.
package machine

// raw is what the C side fetched. A negative value could not be read.
type raw struct {
	lidClosed int
	onAC      int
	// The charge and the capacity in the same unit.
	charge, capacity int
	// What the window server shows. It also counts virtual displays, Sidecar and AirPlay.
	online, builtIn int
	// The screens at the ends of the Mac's own display pipes, from the kernel's registry.
	external, unreadable int
	thermalPressure      int
}

// stamped takes the time before it fetches: a reading during which the Mac slept must look older than the sleep.
func stamped(clock func() Moment, fetch func() raw) (raw, Moment) {
	at := clock()
	return fetch(), at
}

func decode(r raw, at Moment) Signals {
	s := Unknown()
	s.At = at
	switch r.lidClosed {
	case 0:
		s.Lid = LidOpen
	case 1:
		s.Lid = LidClosed
	}
	switch r.onAC {
	case 0:
		s.Power = PowerBattery
	case 1:
		s.Power = PowerAC
	}
	if r.charge >= 0 && r.capacity > 0 && r.charge <= r.capacity {
		s.BatteryPercent = r.charge * 100 / r.capacity
	}
	s.ExternalDisplay = displayOf(r)
	s.Thermal = thermalOf(r.thermalPressure)
	return s
}

// displayOf says yes only when the window server shows a display that is not built in and the kernel has a real
// external screen. When the two disagree (a virtual display, or one that is just coming up) the answer is unknown.
func displayOf(r raw) Display {
	if r.online < 0 || r.builtIn < 0 || r.external < 0 || r.unreadable < 0 {
		return DisplayUnknown
	}
	shown, connected := r.online > r.builtIn, r.external > 0
	switch {
	case shown && connected:
		return DisplayYes
	case shown || connected || r.unreadable > 0:
		return DisplayUnknown
	}
	return DisplayNo
}

// thermalOf maps the five levels of com.apple.system.thermalpressurelevel to the four of NSProcessInfo.thermalState
// exactly as Foundation does: nominal, moderate, heavy, trapping, sleeping. Heavy is still fair there: a Mac under full
// load reaches it all day.
func thermalOf(pressure int) Thermal {
	switch pressure {
	case 0:
		return ThermalNominal
	case 1, 2:
		return ThermalFair
	case 3:
		return ThermalSerious
	case 4:
		return ThermalCritical
	}
	return ThermalUnknown
}
