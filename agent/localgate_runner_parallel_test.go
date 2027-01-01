// Tests that jobs running at once never share the ci-gates checkout or one repository's checkout.
package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunnerKeepsParallelJobsOffSharedCheckouts(t *testing.T) {
	var mu sync.Mutex
	active := map[string]int{}
	overlaps := []string{}
	runner := NewGateScriptRunner(t.TempDir(), scriptedGates(t), gatePin)
	runner.now = func() time.Time { return time.UnixMilli(42) }
	runner.run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if isGatesProgram(name) && !toldToGo(ctx) { // until then it does not use the checkout
			return nil, errors.New("exit status 2")
		}
		mu.Lock()
		active[dir]++
		if active[dir] > 1 {
			overlaps = append(overlaps, dir)
		}
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		mu.Lock()
		active[dir]--
		mu.Unlock()
		switch line := name + " " + strings.Join(args, " "); {
		case line == "git rev-parse HEAD":
			return []byte(gatePin + "\n"), nil
		case isGatesProgram(name):
			return []byte(passingOutput), nil
		}
		return nil, nil
	}
	var jobs sync.WaitGroup
	for i, repository := range []string{"ForkHorizon/Example", "ForkHorizon/Example", "ForkHorizon/Other", "ForkHorizon/Other"} {
		job := gateJob()
		job.ID, job.Repository = "job-"+string(rune('a'+i)), repository
		jobs.Go(func() {
			if report, err := runner.Run(context.Background(), job); err != nil || report.Status != "passed" {
				t.Errorf("%s: %v %+v", job.ID, err, report)
			}
		})
	}
	jobs.Wait()
	if len(overlaps) > 0 {
		t.Fatalf("parallel jobs used one checkout at the same time: %v", overlaps)
	}
}
