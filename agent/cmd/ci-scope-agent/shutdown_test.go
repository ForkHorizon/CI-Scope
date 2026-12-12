// Tests for the agent's shutdown order: gate worker first (capped), then the session.
package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStopWithinWaitsForAFastStop(t *testing.T) {
	stopped := false
	stopWithin(func() { stopped = true }, time.Second)
	if !stopped {
		t.Fatal("stopWithin returned before stop finished")
	}
}

func TestStopWithinGivesUpOnAStuckStop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	stopWithin(func() { <-release }, 50*time.Millisecond)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stopWithin waited %s for a stuck stop", elapsed)
	}
}

func TestShutdownStopsGatesBeforeClosingTheSession(t *testing.T) {
	var order []string
	err := shutdown(func() { order = append(order, "gates") }, time.Second, func() error {
		order = append(order, "close")
		return nil
	})
	if err != nil || len(order) != 2 || order[0] != "gates" || order[1] != "close" {
		t.Fatalf("order = %v, err = %v; want gates then close", order, err)
	}
}

func TestShutdownClosesTheSessionEvenWhenGatesAreStuck(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	closed := false
	if err := shutdown(func() { <-release }, 50*time.Millisecond, func() error { closed = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Fatal("a stuck gate stop kept the session open")
	}
}

func TestShutdownReturnsACloseFailureButNotACancellation(t *testing.T) {
	failure := errors.New("close failed")
	if err := shutdown(func() {}, time.Second, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("err = %v, want the close failure", err)
	}
	if err := shutdown(func() {}, time.Second, func() error { return context.Canceled }); err != nil {
		t.Fatalf("err = %v, want a cancelled close to count as clean", err)
	}
}

func TestGateStopGraceLeavesTimeForAReportAndForClose(t *testing.T) {
	if gateStopGrace < time.Second || gateStopGrace+10*time.Second > 20*time.Second {
		t.Fatalf("gateStopGrace = %s; it must wait for a report yet leave Close room in launchd's 20 s", gateStopGrace)
	}
}
