// Tests the throttle of a hot Mac on a fake process table and a fake background band, in the fake time of
// testing/synctest, and the owner's rule for a hold: what runs finishes, nothing new starts.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

// fakeBand is a process table and the band its processes are in.
// A new process is in the band when its parent is.
type fakeBand struct {
	mu   sync.Mutex
	rows []process
	in   map[int]bool
	// touched are all pids that were ever moved; refused can never be.
	touched map[int]bool
	refused map[int]bool
	sets    int
	err     error

	// forks is called when a process is about to be taken out: the last moment at which its children inherit the band.
	forks func(pid int)
	// execs are processes that will be in the middle of an exec at the next call with that value, which is lost.
	execs map[int]bool
}

func (b *fakeBand) table() ([]process, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.rows), b.err
}

func (b *fakeBand) set(pid int, on bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sets++
	b.touched[pid] = true
	if b.refused[pid] || !slices.ContainsFunc(b.rows, func(p process) bool { return p.pid == pid }) {
		return syscall.ESRCH
	}
	if lost, ok := b.execs[pid]; ok && lost == on {
		delete(b.execs, pid)
		return nil
	}
	if !on && b.forks != nil {
		b.forks(pid)
	}
	if b.in[pid] = on; !on {
		delete(b.in, pid)
	}
	return nil
}

func (b *fakeBand) change(change func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	before := len(b.rows)
	change()
	b.inherit(before)
}

// born adds processes from inside of change or forks.
func (b *fakeBand) born(rows ...process) {
	before := len(b.rows)
	b.rows = append(b.rows, rows...)
	b.inherit(before)
}

// inherit puts the rows from this one on into the band of their parents.
func (b *fakeBand) inherit(from int) {
	for _, row := range b.rows[min(from, len(b.rows)):] {
		if b.in[row.parent] {
			b.in[row.pid] = true
		}
	}
}

func (b *fakeBand) add(rows ...process) { b.change(func() { b.rows = append(b.rows, rows...) }) }

func (b *fakeBand) pids(set map[int]bool) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Trim(fmt.Sprint(slices.Sorted(maps.Keys(set))), "[]")
}

// checksRunner runs four checks of 30 s for each job, as commands with the root gatePID.
type checksRunner struct {
	mu     sync.Mutex
	checks []string
	// fail is what the runs end with; nil when they pass.
	fail error
}

func (r *checksRunner) Run(ctx context.Context, job LocalGateJob) (LocalGateReport, error) {
	command, end := context.WithCancel(ctx)
	var throttle sync.WaitGroup
	throttle.Go(func() { activeJobFrom(ctx).followThrottle(command, gatePID) })
	defer throttle.Wait()
	defer end()
	for i := range 4 {
		if pass(ctx, 30*time.Second); ctx.Err() != nil {
			return LocalGateReport{Status: "failed"}, ctx.Err()
		}
		r.mu.Lock()
		r.checks = append(r.checks, fmt.Sprintf("%s-%d", job.ID, i+1))
		r.mu.Unlock()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return LocalGateReport{Status: "failed"}, r.fail
	}
	return LocalGateReport{Status: "passed"}, nil
}

func (r *checksRunner) done() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.checks, " ")
}

type hotFixture struct {
	*testing.T
	source *curveSource
	server *pauseTestServer
	runner *checksRunner
	band   *fakeBand
	pauser *Pauser
	logged lockedBuffer
	stop   context.CancelFunc
	ended  *sync.WaitGroup
}

// hotTest runs one gate loop, as the agent does by default, on a cool Mac with these jobs in the queue.
func hotTest(t *testing.T, jobs []string, body func(f *hotFixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		self := syscall.Getpid()
		f := &hotFixture{T: t, source: &curveSource{celsius: 80}, runner: &checksRunner{}, ended: &sync.WaitGroup{},
			server: &pauseTestServer{jobs: jobs, fail: map[string]error{}, hold: map[string]chan struct{}{}},
			band:   &fakeBand{in: map[int]bool{}, touched: map[int]bool{}, refused: map[int]bool{}}}
		// The agent, a neighbour, another job of the agent, and the tree: the gate, its child, and a child in a session of its own.
		f.band.rows = []process{{pid: 1, group: 1, session: 1, started: 1}, {pid: self, parent: 1, group: syscall.Getpgrp(), session: ownSession(), started: 5},
			{pid: 60, parent: 1, group: syscall.Getpgrp(), session: ownSession(), started: 6}, {pid: 200, parent: self, group: 200, session: ownSession(), started: 20},
			{pid: gatePID, parent: self, group: gatePID, session: ownSession(), started: 10}, {pid: 101, parent: gatePID, group: gatePID, session: ownSession(), started: 11},
			{pid: 102, parent: 101, group: 102, session: 102, started: 12}}
		previous := log.Writer()
		log.SetOutput(&f.logged)
		defer log.SetOutput(previous)
		tracker := machine.NewTracker(f.source, machine.Settings{BatteryMinPercent: 30})
		f.pauser = NewPauser(tracker, f.server)
		f.pauser.table, f.pauser.setBackground = f.band.table, f.band.set
		worker := NewLocalGateWorker(f.server, f.runner)
		worker.Pause, worker.Heat, worker.MayClaim = f.pauser, tracker, tracker.MayClaim
		ctx, cancel := context.WithCancel(t.Context())
		f.stop = cancel
		defer f.ended.Wait()
		defer cancel()
		f.ended.Go(func() { tracker.Run(ctx) })
		f.ended.Go(func() { f.pauser.Run(ctx) })
		f.ended.Go(func() { worker.Loop(ctx) })
		// Off the beat of the sensors and the throttle.
		time.Sleep(time.Second)
		synctest.Wait()
		body(f)
	})
}

// A sensor at tooHot for tooHotIn brings the smoothed temperature from 80 °C over the limit of 105 °C with its third read.
const (
	tooHot   = 150
	tooHotIn = 7 * time.Second
)

// at sets the temperature of the sensor, lets the time go by and gives the calls that were made.
func (f *hotFixture) at(celsius float64, d time.Duration) []string {
	f.source.set(celsius)
	time.Sleep(d)
	synctest.Wait()
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	calls := f.server.calls
	f.server.calls = nil
	return calls
}

func (f *hotFixture) wantBand(when, pids string) {
	f.Helper()
	if got := f.band.pids(f.band.in); got != pids {
		f.Errorf("%s: in the background band %q, want %q", when, got, pids)
	}
}

func TestTheRunningJobFinishesAllItsChecksAbove95AndTheTwoOtherRepositoriesWait(t *testing.T) {
	hotTest(t, []string{"repo1", "repo2", "repo3"}, func(f *hotFixture) {
		if calls := f.at(97, 10*time.Minute); count(calls, "complete repo1 passed") != 1 || count(calls, "claim") != 1 {
			f.Errorf("above the limit: %q", calls)
		}
		if got := f.runner.done(); got != "repo1-1 repo1-2 repo1-3 repo1-4" {
			f.Errorf("checks %q, want the four of the first repository", got)
		}
		if calls := f.at(94, 63*time.Second); count(calls, "claim") != 0 {
			f.Errorf("not yet 60 s below the limit: %q", calls)
		}
		if calls := f.at(94, 10*time.Minute); count(calls, "complete repo2 passed") != 1 || count(calls, "complete repo3 passed") != 1 {
			f.Errorf("cool again: %q", calls)
		}
		if f.band.sets != 0 {
			f.Error("a hold alone throttles")
		}
	})
}

func TestATooHotMacThrottlesTheWholeTreeOfTheJobAndNothingElse(t *testing.T) {
	hotTest(t, []string{"one", "two"}, func(f *hotFixture) {
		f.band.refused[101] = true
		f.wantBand("at 80 °C", "")
		f.at(tooHot, tooHotIn)
		f.wantBand("at 106 °C, one process refused", "100 102")
		f.band.change(func() { f.band.refused = map[int]bool{} })
		f.band.add(process{pid: 103, parent: 102, group: 103, session: 102, started: 13}, process{pid: 201, parent: 200, group: 200, session: ownSession(), started: 21})
		f.at(104, 5*time.Second)
		f.wantBand("with a new child", "100 101 102 103")
		// The pid of an ended child is used again by a stranger.
		f.band.change(func() {
			for i, row := range f.band.rows {
				if row.pid == 103 {
					f.band.rows[i] = process{pid: 103, parent: 1, group: 103, session: 103, started: 99}
				}
			}
			delete(f.band.in, 103)
			delete(f.band.touched, 103)
		})
		f.at(104, 5*time.Second)
		f.wantBand("after a pid was used again", "100 101 102")
		sets := f.band.sets
		if calls := f.at(94, 60*time.Second); count(calls, "claim") != 0 || f.band.sets != sets {
			f.Errorf("before 60 s are over: %q, %d moves", calls, f.band.sets-sets)
		}
		f.wantBand("before 60 s are over", "100 101 102")
		f.at(94, 30*time.Second)
		f.wantBand("after 60 s below 95 °C", "")
		if calls := f.at(94, 3*time.Minute); count(calls, "complete one passed") != 1 || count(calls, "claim") == 0 {
			f.Errorf("cool again: %q", calls)
		}
		if got := f.band.pids(f.band.touched); got != "100 101 102" {
			f.Errorf("touched %s", got)
		}
		if n := strings.Count(f.logged.String(), "job one was throttled for 100 s"); n != 1 {
			f.Errorf("%d lines on the throttled time:\n%s", n, f.logged.String())
		}
	})
}

func TestAMinuteOfThrottlingWithoutEffectStopsTheJobs(t *testing.T) {
	hotTest(t, []string{"one"}, func(f *hotFixture) {
		f.at(tooHot, tooHotIn)
		if calls := f.at(106, 56*time.Second); count(calls, "release one heat") != 0 {
			f.Errorf("too early: %q", calls)
		}
		f.wantBand("throttled", "100 101 102")
		if calls := f.at(106, 5*time.Second); count(calls, "release one heat") != 1 || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "complete") }) {
			f.Errorf("after a minute: %q", calls)
		}
		f.wantBand("stopped", "")
	})
}

func TestNothingStaysThrottledAfterTheJobOrTheAgent(t *testing.T) {
	for name, end := range map[string]func(f *hotFixture){
		"the job ends":    func(f *hotFixture) { f.at(100, 2*time.Minute) },
		"the agent stops": func(f *hotFixture) { f.stop(); f.ended.Wait() },
		"the run is ended": func(f *hotFixture) {
			f.server.mu.Lock()
			f.server.cancel = true
			f.server.mu.Unlock()
			f.at(100, time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			hotTest(t, []string{"one"}, func(f *hotFixture) {
				f.at(tooHot, tooHotIn)
				f.wantBand("throttled", "100 101 102")
				// The gate itself is gone at the end; a child of it lives on.
				f.band.change(func() {
					f.band.rows = slices.DeleteFunc(f.band.rows, func(p process) bool { return p.pid == gatePID })
					delete(f.band.in, gatePID)
				})
				end(f)
				f.wantBand(name, "")
				if f.pauser.throttle != true {
					t.Error("the Mac was not throttled any more, so this shows nothing")
				}
			})
		})
	}
}

func TestTheLiftFindsWhatWasBornAfterTheLastLook(t *testing.T) {
	hotTest(t, []string{"one"}, func(f *hotFixture) {
		f.at(tooHot, tooHotIn)
		f.wantBand("throttled", "100 101 102")
		own := ownSession()
		f.band.change(func() {
			f.band.forks = func(pid int) {
				switch pid {
				case 101:
					f.band.born(process{pid: 110, parent: 101, group: 110, session: own, started: 30})
				case 110:
					f.band.born(process{pid: 111, parent: 110, group: 110, session: own, started: 31})
				}
			}
			// Orphans in the group and in the session of the job, and one older than the job in that group.
			f.band.born(process{pid: 120, parent: 1, group: gatePID, session: own, started: 32}, process{pid: 121, parent: 1, group: 121, session: 102, started: 33},
				process{pid: 70, parent: 1, group: gatePID, session: own, started: 7})
			f.band.in[120], f.band.in[121] = true, true
		})
		f.stop()
		f.ended.Wait()
		f.wantBand("after the agent", "")
		if got := f.band.pids(f.band.touched); got != "100 101 102 110 111 120 121" {
			f.Errorf("touched %s", got)
		}
		if strings.Contains(f.logged.String(), "did not reach") {
			f.Errorf("log:\n%s", f.logged.String())
		}
	})
}

func TestACallThatIsLostInAnExecIsMadeAgain(t *testing.T) {
	hotTest(t, []string{"one"}, func(f *hotFixture) {
		f.band.change(func() { f.band.execs = map[int]bool{100: true, 102: true} })
		f.at(tooHot, tooHotIn)
		f.wantBand("throttled", "100 101 102")
		f.band.change(func() { f.band.execs = map[int]bool{100: false, 102: false} })
		f.at(94, 95*time.Second)
		f.wantBand("cool again", "")
		f.at(tooHot, tooHotIn)
		f.wantBand("too hot again", "100 101 102")
	})
}

func TestTheThrottleLeavesAProcessThatIsOlderThanTheJob(t *testing.T) {
	hotTest(t, []string{"one"}, func(f *hotFixture) {
		f.band.add(process{pid: 70, parent: 1, group: gatePID, session: ownSession(), started: 7})
		f.at(tooHot, tooHotIn)
		f.wantBand("throttled", "100 101 102")
	})
}

func TestALiftThatNeverComesToAnEndIsBoundedAndLogged(t *testing.T) {
	hotTest(t, []string{"one"}, func(f *hotFixture) {
		f.at(tooHot, tooHotIn)
		f.band.change(func() {
			next := 1000
			f.band.forks = func(int) {
				next++
				f.band.born(process{pid: next, parent: gatePID, group: gatePID, session: ownSession(), started: int64(next)})
			}
		})
		began := time.Now()
		f.stop()
		f.ended.Wait()
		if took := time.Since(began); took > time.Second || !strings.Contains(f.logged.String(), "job one: the end of the throttle did not reach every process") {
			f.Errorf("%s, log:\n%s", took, f.logged.String())
		}
	})
}

func TestTheEndOfACommandWaitsForTheLift(t *testing.T) {
	hotTest(t, nil, func(f *hotFixture) {
		call, _ := f.pauser.beginClaim(f.Context())
		job := call.end(true, false)
		defer job.end()
		command := &exec.Cmd{Process: &os.Process{Pid: gatePID}}
		started, ended := stopOnPause(job.ctx, command, nil)
		started()
		f.at(tooHot, 10*time.Second)
		f.wantBand("throttled", "100 101 102")
		ended()
		f.wantBand("when the command has ended", "")
	})
}

func TestAFailureUnderTheThrottleIsGivenBackAndNotReported(t *testing.T) {
	broken := errors.New("a test ran out of time")
	for name, row := range map[string]struct {
		hot, later   float64
		fail         error
		end, without string
		logged       string
	}{
		"throttled, failed":             {tooHot, 100, broken, "release one heat", "complete", "job one failed while throttled for 114 s: given back, not reported"},
		"throttled for a while, failed": {tooHot, 80, broken, "release one heat", "complete", "job one failed while throttled for"},
		"throttled, passed":             {tooHot, 100, nil, "complete one passed", "release", "job one was throttled for"},
		"only held, failed":             {100, 100, broken, "complete one failed", "release", ""},
		"cool, failed":                  {80, 80, broken, "complete one failed", "release", ""},
	} {
		t.Run(name, func(t *testing.T) {
			hotTest(t, []string{"one"}, func(f *hotFixture) {
				f.runner.mu.Lock()
				f.runner.fail = row.fail
				f.runner.mu.Unlock()
				calls := append(f.at(row.hot, 10*time.Second), f.at(row.later, 3*time.Minute)...)
				if count(calls, row.end) != 1 || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, row.without) }) {
					f.Errorf("calls %q, want one %q and no %s", calls, row.end, row.without)
				}
				if n := strings.Count(f.logged.String(), "throttled for"); (n == 1) != (row.logged != "") || !strings.Contains(f.logged.String(), row.logged) {
					f.Errorf("%d lines on the throttled time, want %q in:\n%s", n, row.logged, f.logged.String())
				}
			})
		})
	}
}

// returnedServer gives its jobs with the return fields of a claim reply, as JSON like the real one.
type returnedServer struct {
	*pauseTestServer
	fields string
}

func (s returnedServer) Claim(ctx context.Context, leaseID string) (*LocalGateJob, error) {
	job, err := s.pauseTestServer.Claim(ctx, leaseID)
	if job != nil {
		err = errors.Join(err, json.Unmarshal([]byte(s.fields), job))
	}
	return job, err
}

func TestAJobThatHeatGaveBackBeforeIsReportedWhenItFailsUnderTheThrottleAgain(t *testing.T) {
	for fields, reported := range map[string]bool{
		`{}`:            false,
		`{"returns":0}`: false,
		`{"returns":1,"lastReturn":{"reason":"heat","at":1}}`:       true,
		`{"returns":2,"lastReturn":{"reason":"lid-closed","at":1}}`: false,
		`{"returns":1}`: true,
	} {
		t.Run(fields, func(t *testing.T) {
			hotTest(t, nil, func(f *hotFixture) {
				f.runner.fail = errors.New("a test ran out of time")
				// A server of its own: the loop of the fixture must not take the job.
				server := &pauseTestServer{jobs: []string{"one"}, fail: map[string]error{}, hold: map[string]chan struct{}{}}
				f.pauser.server = server
				worker := NewLocalGateWorker(returnedServer{server, fields}, f.runner)
				worker.Pause = f.pauser
				ended := make(chan error, 1)
				go func() { _, err := worker.RunOnce(f.Context()); ended <- err }()
				f.at(tooHot, 10*time.Second)
				f.at(100, 3*time.Minute)
				server.mu.Lock()
				calls := slices.Clone(server.calls)
				server.mu.Unlock()
				line, completes, releases := "job one failed while throttled for 115 s: given back, not reported", 0, 1
				if reported {
					line, completes, releases = "job one failed while throttled again: reported", 1, 0
				}
				if count(calls, "complete one failed") != completes || count(calls, "release one heat") != releases || strings.Count(f.logged.String(), "job one") != 1 || !strings.Contains(f.logged.String(), line) {
					f.Errorf("calls %q, want %q in the log:\n%s", calls, line, f.logged.String())
				}
				if err := <-ended; errors.Is(err, errJobReturned) == reported {
					f.Errorf("err = %v", err)
				}
			})
		})
	}
}

func TestAThrottledReleaseBuildThatFailsIsReportedAndLogged(t *testing.T) {
	pauseTest(t, nil, true, func(f *pauseFixture) {
		f.pauser.table = func() ([]process, error) { return nil, nil }
		f.with(func(s *pauseTestServer) { s.releases = []string{"r"} })
		f.releases.run = func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
			build, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			activeJobFrom(ctx).followThrottle(build, gatePID)
			<-build.Done()
			return nil, errors.New("too slow")
		}
		f.work()
		f.taken()
		f.machine.mu.Lock()
		f.machine.state.Decision = machine.Decision{Mode: machine.ModeHold, Reason: machine.ReasonHeat, Throttle: true}
		close(f.machine.changed)
		f.machine.changed = make(chan struct{})
		f.machine.mu.Unlock()
		f.pass(2 * time.Minute)
		calls := f.taken()
		if !slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "complete-release r failed") }) || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "release ") }) {
			t.Errorf("calls %q", calls)
		}
		if !strings.Contains(f.logged.String(), "job r was throttled for 60 s") {
			t.Errorf("log:\n%s", f.logged.String())
		}
	})
}

func TestAnUnreadableProcessTableIsSurvived(t *testing.T) {
	hotTest(t, []string{"one"}, func(f *hotFixture) {
		f.band.change(func() { f.band.err = errors.New("no table") })
		f.at(tooHot, tooHotIn)
		f.wantBand("without a table", "")
		f.band.change(func() { f.band.err = nil })
		f.at(100, time.Second)
		f.wantBand("with a table again", "100 101 102")
	})
}
