//go:build !darwin || !cgo

// Says that this build cannot read a real Mac.
package main

const realMac = false
