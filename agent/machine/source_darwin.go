//go:build darwin && cgo

// Reads the signals of this Mac through cgo, on one OS thread with a run loop.
package machine

/*
#cgo LDFLAGS: -framework CoreFoundation -framework IOKit -framework CoreGraphics
#include "source_darwin.h"
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"
	"unsafe"
)

const (
	// The system finishes some changes after its notice (a display needs seconds to come up), so a notice is followed
	// by a few more readings.
	settleEvery = time.Second
	settleReads = 5
)

type macSource struct {
	// reread is the longest time between two readings.
	reread time.Duration
	// notices are the notify(3) names that announce a change.
	notices []string
}

// NewSource gives the source that reads this Mac.
func NewSource() Source { return macSource{reread: rereadEvery, notices: systemNotices()} }

// systemNotices names the changes of the thermal level, the power source and the charge. For the last two
// IOPSNotificationCreateRunLoopSource would do as well, but it loses a Mach port at every use.
func systemNotices() []string {
	return []string{"com.apple.system.thermalpressurelevel", "com.apple.system.powersources.source", "com.apple.system.powersources.timeremaining"}
}

func (m macSource) Run(ctx context.Context, deliver func(Signals)) error {
	return m.follow(ctx, func(r raw, at Moment) { deliver(decode(r, at)) })
}

// follow keeps one OS thread for the run loop on which macOS delivers its notices.
func (m macSource) follow(ctx context.Context, deliver func(raw, Moment)) error {
	// Never unlocked: the thread, and its run loop with it, ends with this goroutine.
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		done <- m.watch(ctx, deliver)
	}()
	return <-done
}

func (m macSource) watch(ctx context.Context, deliver func(raw, Moment)) error {
	var failed *C.char
	source := C.signals_open(&failed)
	if source == nil {
		return fmt.Errorf("macOS refused %s", C.GoString(failed))
	}
	defer C.signals_close(source)
	woken := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(woken)
		C.signals_wake(source)
	})
	defer func() {
		// The source must outlive a wake that has begun.
		if !stop() {
			<-woken
		}
	}()
	for _, name := range m.notices {
		if !listen(source, name) {
			return fmt.Errorf("macOS refused the notice %s", name)
		}
	}
	settle := 0
	for ctx.Err() == nil {
		deliver(stamped(Now, func() raw { return fetch(source) }))
		wait := m.reread
		if settle > 0 {
			settle--
			wait = settleEvery
		}
		switch C.signals_wait(source, C.double(wait.Seconds())) {
		case 1:
			settle = settleReads
		case -1:
			return errors.New("the run loop of the notices ended")
		}
	}
	return nil
}

func listen(source *C.signals_source, name string) bool {
	text := C.CString(name)
	defer C.free(unsafe.Pointer(text))
	return C.signals_listen(source, text) != 0
}

// screensOf counts the screens that are registered as services of this class.
func screensOf(class string) (external, unreadable int) {
	text := C.CString(class)
	defer C.free(unsafe.Pointer(text))
	var out, unknown C.int
	C.signals_screens(text, &out, &unknown)
	return int(out), int(unknown)
}

func fetch(source *C.signals_source) raw {
	r := C.signals_read(source)
	external, unreadable := screensOf(C.SCREEN_CLASS)
	return raw{
		lidClosed: int(r.lid_closed), onAC: int(r.on_ac), charge: int(r.charge), capacity: int(r.capacity),
		online: int(r.displays_online), builtIn: int(r.displays_built_in),
		external: external, unreadable: unreadable, thermalPressure: int(r.thermal_pressure),
	}
}
