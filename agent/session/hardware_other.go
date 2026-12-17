//go:build !darwin

package session

import "runtime"

func probeHardware() HardwareFacts {
	return HardwareFacts{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUCores: runtime.NumCPU()}
}
