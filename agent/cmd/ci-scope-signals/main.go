// ci-scope-signals prints one JSON line per change of the Mac's signals and of what the agent decides from them, until
// it is interrupted. It only reads: no state file, no server. With -hold-for it keeps the Mac from idle sleep for that
// long, by the same hold as the agent, and prints when it is taken and released.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

func main() {
	hold := flag.Duration("hold-for", 0, "keep the Mac from idle sleep for this long, then end")
	flag.Parse()
	settings, err := machine.LoadSettings(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	settings.StateFile = ""
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *hold > 0 {
		if err := holdFor(ctx, *hold, os.Stdout); err != nil {
			log.Print(err)
		}
		return
	}
	tracker := machine.NewTracker(machine.NewSource(), settings)
	tracker.OnUpdate = func(state machine.State) {
		line, err := state.Encode(settings.BatteryMinPercent, time.Now())
		if err != nil {
			log.Print(err)
			return
		}
		fmt.Println(string(line))
	}
	tracker.Run(ctx)
}

// holdFor takes the hold for this long, or until ctx ends.
func holdFor(ctx context.Context, long time.Duration, out io.Writer) error {
	mac, ok := machine.NewSource().(machine.Mac)
	if !ok {
		return errors.New("this build cannot keep the Mac awake (it needs macOS and cgo)")
	}
	hold := mac.NewHold()
	if err := hold.Take(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s taken: %s\n", time.Now().Format(time.TimeOnly), machine.HoldName)
	select {
	case <-ctx.Done():
	case <-time.After(long):
	}
	if err := hold.Release(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s released\n", time.Now().Format(time.TimeOnly))
	return nil
}
