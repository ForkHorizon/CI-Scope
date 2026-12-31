// Starts the local gate worker when its settings are present.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"

	"github.com/forkhorizon/ci-scope/agent"
	"github.com/forkhorizon/ci-scope/agent/machine"
)

const (
	envGatesRoot     = "CI_SCOPE_GATES_ROOT"
	envGatesSHA      = "CI_SCOPE_GATES_SHA"
	envGateWorkspace = "CI_SCOPE_GATE_WORKSPACE"
	// How many pull requests this device checks at once (default 1). Jobs of one repository never run together.
	envGateParallel = "CI_SCOPE_GATE_PARALLEL"
	maxGateParallel = 8
)

// startLocalGateWorker runs pull request checks from the server queue on this device. It stays off unless
// all three settings are present, so installing the agent never starts checking pull requests by itself.
func startLocalGateWorker(ctx context.Context, server *agent.SchedulerServerClient) (func(), error) {
	root, sha, workspace := os.Getenv(envGatesRoot), os.Getenv(envGatesSHA), os.Getenv(envGateWorkspace)
	if root == "" && sha == "" && workspace == "" {
		return func() {}, nil
	}
	if root == "" || sha == "" || workspace == "" {
		return nil, errors.New(envGatesRoot + ", " + envGatesSHA + " and " + envGateWorkspace + " must be set together")
	}
	client, err := agent.NewLocalGateClient(server)
	if err != nil {
		return nil, err
	}
	releases, err := agent.NewReleaseClient(server)
	if err != nil {
		return nil, err
	}
	parallel, err := gateParallel(os.Getenv(envGateParallel))
	if err != nil {
		return nil, err
	}
	// Checked here so that a wrong setting stops the agent at its start.
	if _, err := machine.Load(os.Getenv); err != nil {
		return nil, err
	}
	machineTracker, machinePause = nil, nil
	sweepJobTemp()
	// One runner for all loops: it holds the locks that keep parallel jobs off each other's checkouts.
	worker, releaseWorker := newWorkers(client, releases, agent.NewGateScriptRunner(workspace, root, sha), workspace)
	worker.Capabilities = detectCapabilities(lookPathOnSystem)
	loopContext, cancel := context.WithCancel(ctx)
	var loops sync.WaitGroup
	if tracker := machineTracker; tracker != nil {
		pause := agent.NewPauser(tracker, client)
		machinePause, worker.Pause, releaseWorker.Pause = pause, pause, pause
		worker.Heat = tracker
		loops.Go(func() { tracker.Run(loopContext) })
		loops.Go(func() { pause.Run(loopContext) })
		if mac := tracker.Mac(); mac != nil {
			loops.Go(func() { pause.FollowMac(loopContext, mac, tracker) })
		}
	}
	for range parallel {
		loops.Go(func() { worker.Loop(loopContext) })
	}
	// Pushed v* tags of projects with a release command are built and published here too, one at a time.
	loops.Go(func() { releaseWorker.Loop(loopContext) })
	return func() {
		cancel()
		loops.Wait()
	}, nil
}

// Replaced in tests, which must not read the real machine or clean the real /tmp.
var (
	newLidCheck  = newMachineCheck
	newSource    = machine.NewSource
	sweepJobTemp = agent.SweepJobTemp
)

// machineTracker is the tracker behind the workers' check; startLocalGateWorker runs it. It stays nil when a test
// replaces newLidCheck.
var machineTracker *machine.Tracker

// machinePause stops and holds back work by the state of machineTracker; it is nil whenever that is.
var machinePause *agent.Pauser

// newMachineCheck makes the tracker of lid, power, display and heat and gives its MayClaim.
func newMachineCheck() func(ctx context.Context) (bool, string) {
	settings, err := machine.Load(os.Getenv)
	if err != nil {
		return func(context.Context) (bool, string) { return false, err.Error() }
	}
	machineTracker = machine.NewTracker(newSource(), settings)
	return machineTracker.MayClaim
}

// newWorkers builds the two workers that claim jobs. They share one check, so both see the same state of the machine.
func newWorkers(client *agent.LocalGateClient, releases *agent.ReleaseClient, runner agent.LocalGateRunner, workspace string) (*agent.LocalGateWorker, *agent.ReleaseWorker) {
	gateWorker, releaseWorker := agent.NewLocalGateWorker(client, runner), agent.NewReleaseWorker(releases, workspace)
	mayClaim := newLidCheck()
	gateWorker.MayClaim, releaseWorker.MayClaim = mayClaim, mayClaim
	return gateWorker, releaseWorker
}

func gateParallel(value string) (int, error) {
	if value == "" {
		return 1, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > maxGateParallel {
		return 0, fmt.Errorf("%s must be a number from 1 to %d", envGateParallel, maxGateParallel)
	}
	return n, nil
}
