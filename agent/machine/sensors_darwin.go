//go:build darwin && cgo

// Reads the temperature sensors of this Mac.
package machine

/*
#include "sensors_darwin.h"
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"unsafe"
)

// maxSensors is far above the 46 of a MacBook with an M5.
const maxSensors = 512

var _ Thermometer = macSource{}

// Sensors reads every temperature sensor once.
func (macSource) Sensors() ([]Sensor, error) { return readSensors("") }

func readSensors(suffix string) ([]Sensor, error) {
	text := C.CString(suffix)
	defer C.free(unsafe.Pointer(text))
	values := make([]C.sensor_value, maxSensors)
	count := C.sensors_read(text, &values[0], maxSensors)
	switch count {
	case C.SENSORS_NO_FUNCTION:
		return nil, errors.New("this macOS lacks a function that reads the sensors")
	case C.SENSORS_NO_CLIENT:
		return nil, errors.New("macOS gives no access to the sensors")
	case C.SENSORS_NO_LIST:
		return nil, errors.New("macOS gives no list of sensors")
	}
	sensors := make([]Sensor, count)
	for i := range sensors {
		sensors[i] = Sensor{Name: C.GoString(&values[i].name[0]), Celsius: float64(values[i].celsius)}
	}
	return sensors, nil
}
