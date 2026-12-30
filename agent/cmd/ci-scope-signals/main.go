// ci-scope-signals prints one JSON line per change of the Mac's signals and of what the agent decides from them, until
// it is interrupted. It only reads: no state file, no server.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/forkhorizon/ci-scope/agent/machine"
)

func main() {
	settings, err := machine.LoadSettings(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	settings.StateFile = ""
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
