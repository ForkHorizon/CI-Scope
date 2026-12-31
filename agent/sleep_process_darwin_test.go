// Tests a sleep notice with real processes: they are gone, and the job is given back, before the Mac is let go.
package agent

import (
	"context"
	"log"
	"syscall"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// noticedMac turns the state to paused at a sleep notice, as machine.Tracker does.
type noticedMac struct{ *fakeMachine }

func (m noticedMac) WillSleep()        { m.set(machine.ModePaused, machine.ReasonSleep) }
func (m noticedMac) Woke()             {}
func (m noticedMac) SetKeepAwake(bool) {}

func TestTheRealProcessesOfAJobAreGoneBeforeTheMacSleeps(t *testing.T) {
	patient(t)
	var logged lockedBuffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)
	watcher := &fakeMachine{changed: make(chan struct{})}
	watcher.set(machine.ModeWork, machine.ReasonNone)
	server := &pauseTestServer{jobs: []string{"a"}}
	pauser := NewPauser(watcher, server)
	ctx, cancel := context.WithCancel(t.Context())
	stopped, ended := make(chan struct{}), make(chan struct{})
	go func() { defer close(stopped); pauser.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	runner := treeRunner{t.TempDir(), "stubborn-gate"}
	worker := NewLocalGateWorker(server, runner)
	worker.Pause = pauser
	pauser.waitWork(ctx)
	go func() { defer close(ended); _, _ = worker.RunOnce(ctx) }()
	rows := treeRows(t, runner.dir, runner.gate)
	// The limit of the real notice is tested in fake time; a stalled test machine gets longer.
	notice, done := context.WithTimeout(ctx, treeLimit)
	defer done()
	begin := time.Now()
	pauser.beforeSleep(notice, noticedMac{watcher})
	t.Logf("allowed %d ms after the notice\n%s", time.Since(begin).Milliseconds(), logged.String())
	server.mu.Lock()
	if count(server.calls, "release a sleep") != 1 || count(server.calls, "paused sleep") != 1 {
		t.Errorf("calls before the sleep: %q", server.calls)
	}
	server.mu.Unlock()
	for i, row := range rows {
		if row.alive(t) {
			_ = syscall.Kill(row.pid, syscall.SIGKILL)
			t.Errorf("process %d of the tree still runs", i)
		}
	}
	<-ended
}
