// Tests the meaning of every raw value; the C side only fetches them.
package machine

import "testing"

func TestRawValuesAreDecoded(t *testing.T) {
	at := Moment{Continuous: 2, Awake: 1}
	good := raw{lidClosed: 0, onAC: 1, charge: 90, capacity: 100, online: 1, builtIn: 1}
	for name, row := range map[string]struct {
		change func(*raw)
		want   Signals
	}{
		"open at home":     {func(*raw) {}, Signals{LidOpen, PowerAC, 90, DisplayNo, ThermalNominal, at}},
		"closed in bag":    {func(r *raw) { r.lidClosed, r.onAC, r.online, r.builtIn = 1, 0, 0, 0 }, Signals{LidClosed, PowerBattery, 90, DisplayNo, ThermalNominal, at}},
		"closed at a desk": {func(r *raw) { r.lidClosed, r.builtIn, r.external = 1, 0, 1 }, Signals{LidClosed, PowerAC, 90, DisplayYes, ThermalNominal, at}},
		"nothing read":     {func(r *raw) { *r = raw{-1, -1, -1, -1, -1, -1, -1, -1, -1} }, Signals{LidUnknown, PowerUnknown, PercentUnknown, DisplayUnknown, ThermalUnknown, at}},
		"other values":     {func(r *raw) { r.lidClosed, r.onAC, r.thermalPressure = 2, 2, 9 }, Signals{LidUnknown, PowerUnknown, 90, DisplayNo, ThermalUnknown, at}},
		"half charge":      {func(r *raw) { r.charge, r.capacity = 2500, 5001 }, Signals{LidOpen, PowerAC, 49, DisplayNo, ThermalNominal, at}},
		"empty":            {func(r *raw) { r.charge = 0 }, Signals{LidOpen, PowerAC, 0, DisplayNo, ThermalNominal, at}},
		"no capacity":      {func(r *raw) { r.capacity = 0 }, Signals{LidOpen, PowerAC, PercentUnknown, DisplayNo, ThermalNominal, at}},
		"overfull":         {func(r *raw) { r.charge = 101 }, Signals{LidOpen, PowerAC, PercentUnknown, DisplayNo, ThermalNominal, at}},
	} {
		t.Run(name, func(t *testing.T) {
			r := good
			row.change(&r)
			if got := decode(r, at); got != row.want {
				t.Fatalf("%+v: got %+v, want %+v", r, got, row.want)
			}
		})
	}
}

func TestOnlyARealScreenShownByTheWindowServerIsAnExternalDisplay(t *testing.T) {
	for name, row := range map[string]struct {
		online, builtIn, external, unreadable int
		want                                  Display
	}{
		"built in only":                         {1, 1, 0, 0, DisplayNo},
		"none, lid closed":                      {0, 0, 0, 0, DisplayNo},
		"a monitor":                             {2, 1, 1, 0, DisplayYes},
		"a monitor, lid closed":                 {1, 0, 1, 0, DisplayYes},
		"a monitor and a virtual display":       {2, 0, 1, 0, DisplayYes},
		"a monitor beside an unreadable screen": {1, 0, 1, 1, DisplayYes},
		"virtual display, lid closed":           {1, 0, 0, 0, DisplayUnknown},
		"Sidecar beside the built-in display":   {2, 1, 0, 0, DisplayUnknown},
		"screen connected but not shown":        {1, 1, 1, 0, DisplayUnknown},
		"screen of unreadable location":         {1, 1, 0, 1, DisplayUnknown},
		"shown, location unreadable":            {1, 0, 0, 1, DisplayUnknown},
		"window server unreadable":              {-1, -1, 1, 0, DisplayUnknown},
		"registry unreadable":                   {1, 0, -1, -1, DisplayUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			r := raw{online: row.online, builtIn: row.builtIn, external: row.external, unreadable: row.unreadable}
			if got := displayOf(r); got != row.want {
				t.Fatalf("got %s, want %s", got, row.want)
			}
		})
	}
}

func TestThermalLevelsAreNamedAsInProcessInfo(t *testing.T) {
	want := map[int]Thermal{-1: ThermalUnknown, 0: ThermalNominal, 1: ThermalFair, 2: ThermalFair, 3: ThermalSerious, 4: ThermalCritical, 5: ThermalUnknown}
	for pressure, level := range want {
		if got := thermalOf(pressure); got != level {
			t.Errorf("pressure %d: got %s, want %s", pressure, got, level)
		}
	}
}

func TestAReadingIsStampedBeforeItIsTaken(t *testing.T) {
	now := Moment{Continuous: 10, Awake: 10}
	r, at := stamped(func() Moment { return now }, func() raw {
		now.Continuous += 100 // the Mac sleeps in the middle of the reading
		return raw{charge: 7}
	})
	if at.Continuous != 10 || r.charge != 7 {
		t.Fatalf("stamped %+v, read %+v", at, r)
	}
}
