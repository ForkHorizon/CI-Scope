// Tests a pause with real processes: a fake gate, a child in a session of its own that ignores SIGTERM, and its child.
package agent

import (
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

const (
	treeRole = "CI_SCOPE_TEST_TREE_ROLE"
	treeDir  = "CI_SCOPE_TEST_TREE_DIR"
	// A failing test ends after this; a correct one never waits for it. The helpers outlive it.
	treeLimit = 5 * time.Minute
	treeLife  = 30 * time.Minute
)

// TestTreeProcess is no test: the fake gate below starts this binary again to get processes with a role.
func TestTreeProcess(t *testing.T) {
	role := os.Getenv(treeRole)
	if role == "" {
		return
	}
	start := func(child string, attributes *syscall.SysProcAttr) {
		command := exec.Command(os.Args[0], "-test.run=^TestTreeProcess$")
		command.Env = append(os.Environ(), treeRole+"="+child)
		command.SysProcAttr = attributes
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
	}
	switch role {
	case "gate", "stubborn-gate":
		start("child", nil)
		start("session", &syscall.SysProcAttr{Setsid: true})
	case "session":
		start("grandchild", &syscall.SysProcAttr{Setpgid: true})
	}
	if role != "gate" && role != "child" {
		signal.Ignore(syscall.SIGTERM)
	}
	path := filepath.Join(os.Getenv(treeDir), role)
	if err := os.WriteFile(path+".new", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	time.Sleep(treeLife)
}

// patient keeps a machine that stalls for half a minute from failing a test.
func patient(t *testing.T) {
	before := pauseGiveUpAfter
	pauseGiveUpAfter = treeLimit
	t.Cleanup(func() { pauseGiveUpAfter = before })
}

// treeRows waits until the four processes run and gives their rows of the process table.
func treeRows(t *testing.T, dir, gate string) []process {
	t.Helper()
	var rows []process
	for _, role := range []string{gate, "child", "session", "grandchild"} {
		pid := 0
		for deadline := time.Now().Add(treeLimit); pid == 0; time.Sleep(10 * time.Millisecond) {
			data, _ := os.ReadFile(filepath.Join(dir, role))
			pid, _ = strconv.Atoi(string(data))
			if pid == 0 && time.Now().After(deadline) {
				t.Fatalf("the %s process did not start", role)
			}
		}
		rows = append(rows, rowOf(t, pid))
	}
	return rows
}

func rowOf(t *testing.T, pid int) process {
	t.Helper()
	table, err := processTable()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range table {
		if row.pid == pid {
			return row
		}
	}
	return process{}
}

func (p process) alive(t *testing.T) bool {
	row := rowOf(t, p.pid)
	return row.started == p.started && !row.zombie
}

type treeRunner struct{ dir, gate string }

func (r treeRunner) Run(ctx context.Context, _ LocalGateJob) (LocalGateReport, error) {
	_, err := execCommand(ctx, r.dir, "env", treeRole+"="+r.gate, treeDir+"="+r.dir, os.Args[0], "-test.run=^TestTreeProcess$")
	return LocalGateReport{Status: "failed"}, err
}

func TestAPauseEndsEveryRealProcessOfTheJob(t *testing.T) {
	patient(t)
	for _, gate := range []string{"gate", "stubborn-gate"} {
		t.Run(gate, func(t *testing.T) {
			var logged bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logged)
			defer log.SetOutput(previous)
			watcher := &fakeMachine{changed: make(chan struct{})}
			watcher.set(machine.ModeWork, machine.ReasonNone)
			server := &pauseTestServer{jobs: []string{"a"}}
			pauser := NewPauser(watcher, server)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); pauser.Run(ctx) }()
			defer func() { cancel(); <-done }()
			runner := treeRunner{t.TempDir(), gate}
			worker := NewLocalGateWorker(server, runner)
			worker.Pause = pauser
			ended := make(chan error, 1)
			if !pauser.waitWork(ctx) {
				t.Fatal("no work")
			}
			go func() { _, err := worker.RunOnce(ctx); ended <- err }()
			rows := treeRows(t, runner.dir, gate)
			defer func() {
				for _, row := range rows {
					if row.pid > 0 && row.alive(t) {
						_ = syscall.Kill(row.pid, syscall.SIGKILL)
					}
				}
			}()
			if rows[2].session != rows[2].pid || rows[3].group != rows[3].pid {
				t.Fatalf("the processes are not apart: %+v", rows)
			}
			watcher.set(machine.ModePaused, machine.ReasonLidClosed)
			select {
			case err := <-ended:
				if err != errJobReturned {
					t.Fatalf("err = %v", err)
				}
			case <-time.After(treeLimit):
				t.Fatal("the run did not end")
			}
			// The Pauser writes to the log too.
			cancel()
			<-done
			for i, row := range rows {
				if row.alive(t) {
					t.Errorf("process %d of the tree still runs: %+v", i, row)
				}
			}
			line, _, _ := strings.Cut(logged.String(), "\n")
			t.Log(line)
			if !strings.Contains(line, "job a stopped (lid-closed)") || strings.Contains(line, " 0 needed SIGKILL") || strings.Contains(line, "could not") {
				t.Errorf("log = %q", line)
			}
		})
	}
}

func TestAPauseHurriesACommandThatIsAlreadyBeingCancelled(t *testing.T) {
	patient(t)
	dir := t.TempDir()
	pauser := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModeWork})
	call, _ := pauser.beginClaim(t.Context())
	job := call.end(true, false)
	defer job.end()
	ctx, cancel := context.WithCancel(job.ctx)
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = treeRunner{dir, "stubborn-gate"}.Run(ctx, LocalGateJob{})
	}()
	rows := treeRows(t, dir, "stubborn-gate")
	cancel()
	pauser.decide(t.Context(), machine.Decision{Mode: machine.ModePaused, Reason: machine.ReasonBattery})
	select {
	case <-ended:
	case <-time.After(treeLimit):
		t.Fatal("the command did not end")
	}
	for i, row := range rows {
		if row.alive(t) {
			_ = syscall.Kill(row.pid, syscall.SIGKILL)
			t.Errorf("process %d of the tree still runs: a cancel does not reach it, the pause must", i)
		}
	}
}
