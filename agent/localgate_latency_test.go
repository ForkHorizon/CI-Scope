// How soon a job starts and what a checkout keeps between runs.
package agent

import (
	"strings"
	"testing"
	"time"
)

func TestRetryWaitStartsShortAndDoubles(t *testing.T) {
	var waits []time.Duration
	wait := time.Duration(0)
	for range 6 {
		wait = nextRetryWait(wait)
		waits = append(waits, wait)
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits %v, want %v", waits, want)
		}
	}
}

func TestCleanKeepsBuildCachesOnlyForTheRepositoryItself(t *testing.T) {
	own := LocalGateJob{Repository: "ForkHorizon/Kopumi", HeadRepository: "forkhorizon/kopumi"}
	if got := strings.Join(cleanArguments(own), " "); got != "clean -ffdxq -e .build -e node_modules -e .gradle -e build -e target -e .venv" {
		t.Fatalf("same repository: %s", got)
	}
	for _, head := range []string{"", "someone/Kopumi"} {
		job := LocalGateJob{Repository: "ForkHorizon/Kopumi", HeadRepository: head}
		if got := strings.Join(cleanArguments(job), " "); got != "clean -ffdxq" {
			t.Fatalf("head %q must get a full clean, got %s", head, got)
		}
	}
}
