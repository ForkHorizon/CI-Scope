// A fake machine and a fake server for the tests of the pause. They run in the fake time of testing/synctest.
package agent

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

type fakeMachine struct {
	mu      sync.Mutex
	state   machine.State
	changed chan struct{}
}

func (m *fakeMachine) Watch() (machine.State, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, m.changed
}

func (m *fakeMachine) set(mode machine.Mode, reason machine.Reason) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = machine.State{Decided: true, Decision: machine.Decision{Mode: mode, Reason: reason}}
	close(m.changed)
	m.changed = make(chan struct{})
}

// pauseTestServer is the gate queue, the release queue and the two pause routes; it writes down every call in order.
type pauseTestServer struct {
	mu       sync.Mutex
	calls    []string
	jobs     []string
	releases []string
	// fail makes the calls of this kind fail; hold makes them wait for the channel first.
	fail   map[string]error
	hold   map[string]chan struct{}
	cancel bool
}

func (s *pauseTestServer) note(ctx context.Context, kind, text string) error {
	s.mu.Lock()
	s.calls = append(s.calls, strings.TrimSpace(kind+" "+text))
	hold, err := s.hold[kind], s.fail[kind]
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (s *pauseTestServer) take(queue *[]string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(*queue) == 0 {
		return "", false
	}
	id := (*queue)[0]
	*queue = (*queue)[1:]
	return id, true
}

func (s *pauseTestServer) Claim(ctx context.Context, _ string) (*LocalGateJob, error) {
	if err := s.note(ctx, "claim", ""); err != nil {
		return nil, err
	}
	if id, ok := s.take(&s.jobs); ok {
		return &LocalGateJob{ID: id}, nil
	}
	return nil, nil
}

func (s *pauseTestServer) Heartbeat(ctx context.Context, _, jobID, _ string, _ GateProgress) (bool, error) {
	err := s.note(ctx, "heartbeat", jobID)
	return s.cancel, err
}

func (s *pauseTestServer) Complete(ctx context.Context, jobID, _ string, report LocalGateReport) error {
	return s.note(ctx, "complete", jobID+" "+report.Status)
}

func (s *pauseTestServer) Release(ctx context.Context, jobID, _ string, reason machine.Reason) (bool, error) {
	err := s.note(ctx, "release", jobID+" "+string(reason))
	return err == nil, err
}

func (s *pauseTestServer) ReportState(ctx context.Context, paused machine.Reason) error {
	if paused == "" {
		return s.note(ctx, "ready", "")
	}
	return s.note(ctx, "paused", string(paused))
}

// releaseQueue is the same server as the release worker sees it.
type releaseQueue struct{ *pauseTestServer }

func (s releaseQueue) Claim(ctx context.Context, _ string) (*ReleaseJob, error) {
	if err := s.note(ctx, "claim-release", ""); err != nil {
		return nil, err
	}
	if id, ok := s.take(&s.releases); ok {
		return &ReleaseJob{ID: id, Repository: "ForkHorizon/Example", Tag: "v1", SHA: strings.Repeat("a", 40), Command: "build"}, nil
	}
	return nil, nil
}
func (s releaseQueue) Token(context.Context, string, string) (string, error) { return "", nil }
func (s releaseQueue) Complete(ctx context.Context, jobID, _, status, summary string) error {
	return s.note(ctx, "complete-release", jobID+" "+status+" "+summary)
}

// heldRunner runs a job until it is stopped, or until finish is closed.
type heldRunner struct {
	mu      sync.Mutex
	started []string
	stopped int
	finish  chan struct{}
}

func (r *heldRunner) Run(ctx context.Context, job LocalGateJob) (LocalGateReport, error) {
	r.mu.Lock()
	r.started = append(r.started, job.ID)
	r.mu.Unlock()
	select {
	case <-ctx.Done():
		r.mu.Lock()
		r.stopped++
		r.mu.Unlock()
		return LocalGateReport{Status: "failed"}, ctx.Err()
	case <-r.finish:
		return LocalGateReport{Status: "passed"}, nil
	}
}

// count is how many runs were stopped.
func (r *heldRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

// jobs are the jobs that were started.
func (r *heldRunner) jobs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.started)
}

type pauseFixture struct {
	*testing.T
	machine  *fakeMachine
	server   *pauseTestServer
	runner   *heldRunner
	pauser   *Pauser
	releases *ReleaseWorker
	logged   lockedBuffer
	stop     context.CancelFunc
}

// pauseTest runs body in fake time with two gate loops and, when it queued or asked for one, a release loop.
func pauseTest(t *testing.T, jobs []string, withReleases bool, body func(f *pauseFixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f := &pauseFixture{T: t, machine: &fakeMachine{changed: make(chan struct{})}, runner: &heldRunner{finish: make(chan struct{})},
			server: &pauseTestServer{jobs: jobs, fail: map[string]error{}, hold: map[string]chan struct{}{}}}
		previous := log.Writer()
		log.SetOutput(&f.logged)
		defer log.SetOutput(previous)
		f.pauser = NewPauser(f.machine, f.server)
		worker := NewLocalGateWorker(f.server, f.runner)
		worker.Pause = f.pauser
		f.releases = NewReleaseWorker(releaseQueue{f.server}, t.TempDir())
		f.releases.Pause = f.pauser
		ctx, cancel := context.WithCancel(t.Context())
		f.stop = cancel
		var loops sync.WaitGroup
		loops.Go(func() { f.pauser.Run(ctx) })
		for range 2 {
			loops.Go(func() { worker.Loop(ctx) })
		}
		if withReleases {
			loops.Go(func() { f.releases.Loop(ctx) })
		}
		defer loops.Wait()
		defer cancel()
		body(f)
	})
}

func (f *pauseFixture) set(mode machine.Mode, reason machine.Reason) {
	f.machine.set(mode, reason)
	synctest.Wait()
}

func (f *pauseFixture) work() { f.set(machine.ModeWork, machine.ReasonNone) }

func (f *pauseFixture) pause(reason machine.Reason) { f.set(machine.ModePaused, reason) }

func (f *pauseFixture) pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (f *pauseFixture) with(change func(*pauseTestServer)) {
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	change(f.server)
}

// taken gives the calls since the last time and forgets them.
func (f *pauseFixture) taken() []string {
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	calls := f.server.calls
	f.server.calls = nil
	return calls
}

// want compares the calls since the last time; those of loops running side by side have no fixed order.
func (f *pauseFixture) want(calls ...string) {
	f.Helper()
	got := f.taken()
	slices.Sort(got)
	slices.Sort(calls)
	if !slices.Equal(got, calls) {
		f.Fatalf("calls %q, want %q\nlog:\n%s", got, calls, f.logged.String())
	}
}

// wantLog wants one line for each part; lines of goroutines running side by side have no fixed order.
func (f *pauseFixture) wantLog(parts ...string) {
	f.Helper()
	lines := strings.Split(strings.TrimSpace(f.logged.String()), "\n")
	f.logged.Reset()
	if len(parts) == 0 && lines[0] == "" {
		return
	}
	if len(lines) != len(parts) {
		f.Fatalf("logged %d lines, want %d:\n%s", len(lines), len(parts), strings.Join(lines, "\n"))
	}
	for _, part := range parts {
		i := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, part) })
		if i >= 0 {
			lines = slices.Delete(lines, i, i+1)
		} else {
			f.Errorf("no line contains %q; left are %q", part, lines)
		}
	}
}

func count(calls []string, call string) int {
	n := 0
	for _, c := range calls {
		if c == call {
			n++
		}
	}
	return n
}

var errOffline = errors.New("dial tcp: lookup ci.example: no such host")

func failAll(s *pauseTestServer) {
	for _, kind := range []string{"claim", "claim-release", "heartbeat", "complete", "complete-release", "release", "paused", "ready"} {
		s.fail[kind] = errOffline
	}
}
