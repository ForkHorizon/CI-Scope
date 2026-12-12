// A gate's remembered (approximate) test total reaches the server and the agent's log line as approx.
package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

// A total that is partly remembered (not listed by the test runner) reaches the server and the check text as ≈total.
func TestJobProgressRelaysAnApproximateTotal(t *testing.T) {
	p := newJobProgress()
	p.Event(`{"plan":["project-tests"]}`)
	p.Event(`{"check":"project-tests","state":"running","step":"tests","current":120,"total":458,"approx":true,"detail":"core · cargo"}`)
	activity, checks := p.Snapshot()
	if activity != "project-tests · tests: core · cargo (120/≈458)" {
		t.Fatalf("activity = %q", activity)
	}
	body, _ := json.Marshal(checks[0])
	if !strings.Contains(string(body), `"approx":true`) {
		t.Fatalf("approx is not sent to the server: %s", body)
	}
	p.Event(`{"check":"project-tests","state":"running","step":"tests","current":3,"approx":true}`)
	if _, checks = p.Snapshot(); checks[0].Approx {
		t.Fatalf("approx without a total means nothing: %+v", checks[0])
	}
	p.Event(`{"check":"project-tests","state":"running","step":"tests","current":3,"total":9}`)
	body, _ = json.Marshal(p.checks[0])
	if strings.Contains(string(body), "approx") {
		t.Fatalf("an exact total sends no approx key (older servers refuse unknown keys): %s", body)
	}
}

// A count a test printed beyond what the server accepts (safe integers) is capped, so heartbeats keep their lease.
func TestJobProgressCapsCountsPrintedByTests(t *testing.T) {
	p := newJobProgress()
	p.Event(`{"check":"project-tests","state":"running","step":"tests","current":9007199254740993,"total":99999999999999999}`)
	if _, checks := p.Snapshot(); checks[0].Current != localGateMaxCount || checks[0].Total != localGateMaxCount {
		t.Fatalf("counts not capped: %+v", checks[0])
	}
}
