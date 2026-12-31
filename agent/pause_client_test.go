// Tests the calls of a pause on the wire, and an older server that does not know them.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/forkhorizon/ci-scope/agent/controlplane"
	"github.com/forkhorizon/ci-scope/agent/machine"
	"github.com/forkhorizon/ci-scope/agent/protocol"
)

func TestPausePayloadsHaveExactlyTheFieldsOfTheContract(t *testing.T) {
	plane := &schedulerEnvelopeTestPlane{response: protocol.ServerResponseEnvelope{Outcome: "completed", Payload: mustJSON(map[string]any{"released": true})}}
	client := newLocalGateTestClient(t, plane)
	released, err := client.Release(context.Background(), "job-1", "lease-1", machine.ReasonHeat)
	if err != nil || !released || plane.request.RequestID != "local-gate-release.lease-1" {
		t.Fatalf("released %v, err %v, request %q", released, err, plane.request.RequestID)
	}
	wantPayload(t, plane, map[string]string{"type": "local-gates.release", "jobId": "job-1", "leaseId": "lease-1", "reason": "heat"})
	for reason, want := range map[machine.Reason]map[string]string{
		machine.ReasonNone:      {"type": "local-gates.state", "state": "ready"},
		machine.ReasonLidClosed: {"type": "local-gates.state", "state": "paused", "reason": "lid-closed"},
	} {
		if err := client.ReportState(context.Background(), reason); err != nil {
			t.Fatal(err)
		}
		wantPayload(t, plane, want)
	}
}

func wantPayload(t *testing.T, plane *schedulerEnvelopeTestPlane, want map[string]string) {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal(plane.request.Payload, &got); err != nil || !maps.Equal(got, want) {
		t.Fatalf("payload %s, want %v (%v)", plane.request.Payload, want, err)
	}
}

func TestAReleaseThatIsNotOursIsNoError(t *testing.T) {
	plane := &schedulerEnvelopeTestPlane{response: protocol.ServerResponseEnvelope{Outcome: "completed", Payload: mustJSON(map[string]any{"released": false, "job": nil})}}
	if released, err := newLocalGateTestClient(t, plane).Release(context.Background(), "j", "l", machine.ReasonHeat); released || err != nil {
		t.Fatalf("released %v, err %v", released, err)
	}
}

// cannedAnswer is a server that gives every request the same reply.
type cannedAnswer struct {
	mu     sync.Mutex
	status int
	body   string
	calls  map[string]int
}

func (a *cannedAnswer) RoundTrip(request *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls[request.URL.Path]++
	return &http.Response{StatusCode: a.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(a.body)), Request: request}, nil
}

func (a *cannedAnswer) asked(path string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[path]
}

func answeringClient(t *testing.T, a *cannedAnswer) *LocalGateClient {
	t.Helper()
	a.calls = map[string]int{}
	plane, err := controlplane.NewHTTPControlPlane("https://ci.example", &http.Client{Transport: a}, "")
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewSchedulerServerClient(plane, protocol.ServerMachineIdentity{MachineID: "m", BootID: "b", AgentInstanceID: "a", SessionID: "s"},
		protocol.ServerFencingFields{SessionEpoch: 1, FenceToken: "f"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewLocalGateClient(server)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestOnlyAnUnknownRouteCountsAsAnOlderServer(t *testing.T) {
	for name, row := range map[string]struct {
		status  int
		body    string
		missing bool
	}{
		"unknown route, admin answer": {401, "Unauthorized", true},
		"unknown route":               {404, "Not found", true},
		"stale session":               {409, `{"error":"stale_session"}`, false},
		"bad request":                 {400, `{"error":"invalid_request"}`, false},
		"server down":                 {502, "Bad gateway", false},
	} {
		t.Run(name, func(t *testing.T) {
			client := answeringClient(t, &cannedAnswer{status: row.status, body: row.body})
			_, released := client.Release(context.Background(), "j", "l", machine.ReasonHeat)
			reported := client.ReportState(context.Background(), machine.ReasonHeat)
			for _, err := range []error{released, reported} {
				if err == nil || errors.Is(err, errRouteMissing) != row.missing {
					t.Errorf("err = %v, want route missing %v", err, row.missing)
				}
			}
		})
	}
}

// olderServer is a queue without the two routes of a pause.
type olderServer struct {
	*pauseTestServer
	client *LocalGateClient
}

func (s olderServer) Release(ctx context.Context, jobID, leaseID string, reason machine.Reason) (bool, error) {
	return s.client.Release(ctx, jobID, leaseID, reason)
}

func (s olderServer) ReportState(ctx context.Context, paused machine.Reason) error {
	return s.client.ReportState(ctx, paused)
}

func TestAnOlderServerIsAskedOnceInTenMinutesAndJobsStillStop(t *testing.T) {
	pauseTest(t, []string{"a", "b", "c", "d"}, false, func(f *pauseFixture) {
		old := &cannedAnswer{status: 401, body: "Unauthorized"}
		f.pauser.server = olderServer{f.server, answeringClient(t, old)}
		f.work()
		f.pause(machine.ReasonBattery)
		f.wantLog("the server has no "+LocalGateStatePath+": needs CI-Scope-Web task 043", "the server has no "+LocalGateReleasePath+": needs CI-Scope-Web task 042",
			"job a stopped (battery)", "job b stopped (battery)")
		f.work()
		f.pass(localGateIdleWait)
		f.pause(machine.ReasonBattery)
		f.pass(routeMissingWait / 2)
		f.wantLog("job c stopped (battery)", "job d stopped (battery)")
		// Two jobs were stopped at the same moment, so both may have asked before either had its answer.
		if n := old.asked(LocalGateReleasePath); f.runner.count() != 4 || n < 1 || n > 2 || old.asked(LocalGateStatePath) != 1 {
			t.Fatalf("stopped %d, %d releases asked", f.runner.count(), n)
		}
		for _, call := range f.taken() {
			if call != "claim" {
				t.Errorf("call %q; a stopped job must be left to its lease", call)
			}
		}
		f.pass(routeMissingWait)
		f.wantLog()
		if n := old.asked(LocalGateStatePath); n != 2 {
			t.Fatalf("the state route was asked %d times, want again after %v", n, routeMissingWait)
		}
	})
}

func TestARetryAfterAMissingRouteFindsANewerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewPauser(&fakeMachine{changed: make(chan struct{})}, nil)
		calls := 0
		call := func(result error) error {
			return p.callRoute("/route", "task 0", func() error { calls++; return result })
		}
		if err := call(errRouteMissing); !errors.Is(err, errRouteMissing) {
			t.Fatal(err)
		}
		time.Sleep(routeMissingWait - time.Second)
		if err := call(nil); !errors.Is(err, errRouteMissing) || calls != 1 {
			t.Fatalf("err = %v after %d calls", err, calls)
		}
		time.Sleep(time.Second)
		if err := call(nil); err != nil || calls != 2 {
			t.Fatalf("err = %v after %d calls", err, calls)
		}
	})
}
