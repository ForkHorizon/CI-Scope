//go:build !darwin

// Stands in for the clocks of macOS: a build for another system has no signals whose age could matter.
package machine

// Now gives no moment, which never allows work.
func Now() Moment { return Moment{} }
