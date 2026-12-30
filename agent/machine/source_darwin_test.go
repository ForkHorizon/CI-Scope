//go:build darwin && cgo

// Runs the real macOS source; whatever the lid, the power and the displays are at that moment is fine.
package machine

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Generous: a loaded machine can stall a process for 45 s. The speed is checked by hand with ci-scope-signals.
const sourceLimit = 5 * time.Minute

func output(ctx context.Context, t *testing.T, name string, arguments ...string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, name, arguments...).Output()
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(out)
}

// registry is what ioreg shows of the lid and of external screens.
func registry(ctx context.Context, t *testing.T) (Lid, bool) {
	t.Helper()
	root := output(ctx, t, "/usr/sbin/ioreg", "-r", "-c", "IOPMrootDomain", "-d", "1")
	if !strings.Contains(root, "IOPMrootDomain") {
		t.Fatal("ioreg shows no IOPMrootDomain")
	}
	lid := LidUnknown
	if strings.Contains(root, `"AppleClamshellState" = Yes`) {
		lid = LidClosed
	} else if strings.Contains(root, `"AppleClamshellState" = No`) {
		lid = LidOpen
	}
	return lid, strings.Contains(output(ctx, t, "/usr/sbin/ioreg", "-r", "-c", "DCPAVServiceProxy", "-d", "1"), `"Location" = "External"`)
}

func TestTheRealSignalsAreRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), sourceLimit)
	defer cancel()
	for {
		lid, screen := registry(ctx, t)
		var got []Signals
		screens := -1
		// Cancelled inside deliver, before the source waits: the stop must not be lost.
		runCtx, stop := context.WithCancel(ctx)
		err := macSource{reread: rereadEvery, notices: systemNotices()}.follow(runCtx, func(r raw, at Moment) {
			got, screens = append(got, decode(r, at)), r.external
			stop()
		})
		stop()
		if err != nil || len(got) != 1 {
			t.Fatalf("%d readings, err = %v, %v", len(got), err, ctx.Err())
		}
		if lidAfter, screenAfter := registry(ctx, t); lidAfter != lid || screenAfter != screen {
			continue // changed while it was read
		}
		s := got[0]
		if s.Lid != lid {
			t.Errorf("lid = %s, ioreg says %s", s.Lid, lid)
		}
		if (screens > 0) != screen || screens < 0 {
			t.Errorf("%d external screens, ioreg shows one: %v", screens, screen)
		}
		if s.Power == PowerUnknown || s.Thermal == ThermalUnknown || s.At == (Moment{}) {
			t.Errorf("power, heat or time not read: %+v", s)
		}
		t.Logf("%+v", s)
		return
	}
}

func TestTheRealSourceStopsWhileItWaitsAndCanStartAgain(t *testing.T) {
	limit := time.After(sourceLimit)
	for range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		read, done := make(chan struct{}, 1), make(chan error, 1)
		go func() {
			// Without a wake this source would sit in its wait far beyond the limit.
			done <- macSource{reread: 24 * time.Hour}.Run(ctx, func(Signals) {
				select {
				case read <- struct{}{}:
				default:
				}
			})
		}()
		select {
		case <-read:
		case <-limit:
			t.Fatal("no reading")
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-limit:
			t.Fatal("the source does not stop")
		}
	}
}

func TestNoScreenServiceAtAllMeansNoScreen(t *testing.T) {
	if external, unreadable := screensOf("CIScopeNoSuchService"); external != 0 || unreadable != 0 {
		t.Fatalf("%d external and %d unreadable screens, want none", external, unreadable)
	}
	// Every Mac has this service, and it has no Location.
	if external, unreadable := screensOf("IOPMrootDomain"); external != 0 || unreadable != 1 {
		t.Fatalf("%d external and %d unreadable screens, want one unreadable", external, unreadable)
	}
}

func TestTheSourceListensForHeatPowerAndCharge(t *testing.T) {
	source, ok := NewSource().(macSource)
	if !ok || source.reread != rereadEvery {
		t.Fatalf("source = %+v", source)
	}
	for _, name := range []string{"com.apple.system.thermalpressurelevel", "com.apple.system.powersources.source", "com.apple.system.powersources.timeremaining"} {
		if !slices.Contains(source.notices, name) {
			t.Errorf("does not listen to %s", name)
		}
	}
}

// readings runs the source until it has given enough readings, and calls each after every one but the last.
func readings(t *testing.T, source macSource, enough int, each func(n int)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), sourceLimit)
	defer cancel()
	n := 0
	err := source.follow(ctx, func(raw, Moment) {
		n++
		if n >= enough {
			cancel()
			return
		}
		each(n)
	})
	if err != nil || n < enough {
		t.Fatalf("%d readings, want %d; err = %v", n, enough, err)
	}
}

func TestEveryNoticeBringsANewReading(t *testing.T) {
	// The last of several names, made for this test. The Mac sends notices of its own, each good for at most
	// 1+settleReads readings; only the posted ones can bring this many.
	name := "com.forkhorizon.ci-scope.test." + strconv.Itoa(os.Getpid())
	source := macSource{reread: 24 * time.Hour, notices: append(systemNotices(), name)}
	readings(t, source, 30, func(int) { output(t.Context(), t, "/usr/bin/notifyutil", "-p", name) })
}

func TestTheSourceReadsAgainWithoutANotice(t *testing.T) {
	// At the usual interval these readings would take twice the limit.
	readings(t, macSource{reread: time.Millisecond}, 20, func(int) {})
}

func machPorts(ctx context.Context, t *testing.T) int {
	t.Helper()
	out := output(ctx, t, "/usr/bin/top", "-l", "1", "-pid", strconv.Itoa(os.Getpid()), "-stats", "pid,ports")
	found := regexp.MustCompile(`(?m)^` + strconv.Itoa(os.Getpid()) + `\s+(\d+)`).FindStringSubmatch(out)
	if found == nil {
		t.Fatalf("top shows no ports:\n%s", out)
	}
	n, err := strconv.Atoi(found[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStartingTheSourceAgainLosesNoPorts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), sourceLimit)
	defer cancel()
	const cycles = 40
	cycle := func() {
		runCtx, stop := context.WithCancel(ctx)
		defer stop()
		if err := NewSource().Run(runCtx, func(Signals) { stop() }); err != nil {
			t.Fatal(err)
		}
	}
	cycle()
	before := machPorts(ctx, t)
	for range cycles {
		cycle()
	}
	if after := machPorts(ctx, t); after-before > cycles/2 {
		t.Fatalf("%d ports before, %d after %d starts", before, after, cycles)
	}
}
