// Starts the pinned ci-gates program at once and lets it judge the checkout only when that is ready.
package agent

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// commandInput is what one command gets beyond its arguments. It travels in the ctx of execCommand.
type commandInput struct {
	stdin       io.Reader // nil: no input
	environment []string  // added to gateEnvironment
	// held is closed when the command may use its folder. Until then other commands write there, each with a disk guard
	// of its own, and the guard of this one must not clean up under them. nil: it may from the start.
	held <-chan struct{}
}

type commandInputKey struct{}

func withCommandInput(ctx context.Context, input commandInput) context.Context {
	return context.WithValue(ctx, commandInputKey{}, input)
}

func commandInputFrom(ctx context.Context) commandInput {
	input, _ := ctx.Value(commandInputKey{}).(commandInput)
	return input
}

// gatesStopLimit is how long the gates program may take to end once it is told that there will be no checkout. A
// variable so that tests can shrink it.
var gatesStopLimit = 30 * time.Second

// gatesBinary gives the program of the pinned commit. `ci-scope upgrade` puts it beside the ci-gates checkout.
func (r *GateScriptRunner) gatesBinary() (string, error) {
	path := filepath.Join(filepath.Dir(filepath.Clean(r.GatesRoot)), "bin", r.GatesSHA, "ci-scope")
	if _, err := exec.LookPath(path); err != nil {
		return "", &environmentError{"gates binary for " + shortSHA(r.GatesSHA) + " is missing: run ci-scope upgrade in ~/.ci-scope/gates"}
	}
	return path, nil
}

// runGates runs the gates program on the checkout of job in dir. The program asks the server while the checkout is made,
// and touches dir only after the line "go", which it gets when both the checkout and the pinned gates are good. err is
// why there was nothing to judge; runErr is how the program ended.
func (r *GateScriptRunner) runGates(ctx context.Context, job LocalGateJob, dir, binary string) (output []byte, runErr, err error) {
	// This process keeps the reading end too, so writing to a program that has ended neither fails nor blocks.
	stdin, start, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = stdin.Close() }()
	ready, ended := make(chan struct{}), make(chan struct{})
	running, stop := context.WithCancel(withCommandInput(ctx, commandInput{stdin: stdin, environment: gatesEnvironment(), held: ready}))
	defer stop()
	go func() {
		defer close(ended)
		output, runErr = r.run(running, dir, binary, gatesArguments(job, dir)...)
	}()
	if err = r.prepare(ctx, job, dir); err == nil {
		reportActivity(ctx, "Starting the checks")
		close(ready)
		_, err = start.WriteString("go\n")
	}
	_ = start.Close()
	if err != nil {
		defer time.AfterFunc(gatesStopLimit, stop).Stop()
	}
	<-ended
	if err != nil {
		return nil, nil, err
	}
	if left, _ := stdin.Read(make([]byte, 1)); left > 0 && runErr == nil {
		return nil, nil, &environmentError{"the gates program ended without waiting for the checkout, so its result does not count"}
	}
	return output, runErr, nil
}

// prepare verifies the pinned gates and makes the checkout at the same time. Both have ended when it returns.
func (r *GateScriptRunner) prepare(ctx context.Context, job LocalGateJob, dir string) error {
	var gatesErr error
	var verifying sync.WaitGroup
	verifying.Go(func() {
		r.gatesMu.Lock()
		defer r.gatesMu.Unlock()
		gatesErr = r.verifyGates(ctx)
	})
	reportActivity(ctx, "Checking out "+shortSHA(job.HeadSHA)+" of "+job.Repository)
	err := r.checkout(ctx, job, dir)
	reportActivity(ctx, "Verifying the pinned ci-gates checkout")
	verifying.Wait()
	if gatesErr != nil {
		return gatesErr
	}
	return err
}

func gatesArguments(job LocalGateJob, dir string) []string {
	arguments := []string{"check", "--event", "pull_request", "--tier", localGateTier,
		"--base", job.BaseSHA, "--head", job.HeadSHA, "--repository", job.Repository, "--root", dir, "--json", "--start-on-stdin"}
	if job.ConfigVersion > 0 {
		// Judge the pull request by the config version fixed when it was queued, not by whatever it is now.
		arguments = append(arguments, "--config-version", strconv.Itoa(job.ConfigVersion))
	}
	return arguments
}

// gatesEnvironment is what only the gates program gets, no other command.
func gatesEnvironment() []string {
	// Nobody works in the agent's checkouts: a test step that failed on an overloaded Mac may be run again on a clean one.
	environment := []string{"CI_SCOPE_DISPOSABLE_CHECKOUT=1"}
	if root := os.Getenv("CI_SCOPE_STATE_ROOT"); root != "" {
		// Where machine-state.json is: the gates hold heavy commands back while the Mac is hot.
		environment = append(environment, "CI_SCOPE_STATE_ROOT="+root)
	}
	return environment
}

// notSaved is what the gates program may write to stderr after its results: a local file of its own it could not write.
// The verdict line does not fit it: a dash follows its state.
var notSaved = regexp.MustCompile(`^CI Scope: [a-z ]+ not saved: `)

// resultsLine gives the line of output with the JSON of the results: the last one, apart from notSaved lines. Nothing
// else is skipped. A program that ends early leaves another last line, and any JSON above that is not its results but,
// say, output of the project. It is nil when that line is the first one, where the verdict stands.
func resultsLine(output []byte) []byte {
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	last := len(lines) - 1
	for last > 0 && notSaved.MatchString(lines[last]) {
		last--
	}
	if last == 0 {
		return nil
	}
	return []byte(lines[last])
}
