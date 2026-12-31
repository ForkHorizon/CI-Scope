//go:build darwin && cgo

// Follows the sleep of this Mac and holds it awake through cgo.
package machine

/*
#include "power_darwin.h"
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

// The numbers of the messages are the same on both sides; this does not compile when they are not.
var _ = [1]struct{}{}[(C.POWER_CAN_SLEEP-powerCanSleep)|(C.POWER_WILL_SLEEP-powerWillSleep)|(C.POWER_WOKE-powerWoke)]

var _ Mac = macSource{}

// FollowSleep has a run loop and thread of its own, so that a slow reading of the signals never delays an answer.
func (macSource) FollowSleep(ctx context.Context, sleep func(context.Context), woke func()) error {
	done := make(chan error, 1)
	go func() {
		// Never unlocked, as in follow.
		runtime.LockOSThread()
		done <- followSleep(ctx, sleep, woke)
	}()
	return <-done
}

func followSleep(ctx context.Context, sleep func(context.Context), woke func()) error {
	var failed *C.char
	source := C.power_open(&failed)
	if source == nil {
		return fmt.Errorf("macOS refused %s", C.GoString(failed))
	}
	defer C.power_close(source)
	woken := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(woken)
		C.power_wake(source)
	})
	defer func() {
		// The source must outlive a wake that has begun.
		if !stop() {
			<-woken
		}
	}()
	for ctx.Err() == nil {
		if C.power_wait(source) < 0 {
			return errors.New("the run loop of the sleep notices ended")
		}
		var event C.power_event
		for C.power_next(source, &event) != 0 {
			answer(ctx, int(event.message), func() { C.power_allow(source, event.notification) }, sleep, woke)
		}
	}
	return nil
}

// received gives what the callback queues for a system message, 0 for nothing. For tests, which cannot use cgo.
func received(systemMessage uint32, notification int) (message, kept int) {
	var event C.power_event
	if C.power_receive(C.uint32_t(systemMessage), C.long(notification), &event) == 0 {
		return 0, 0
	}
	return int(event.message), int(event.notification)
}

func (macSource) Wake() Wake { return wakeOf(int(C.power_capabilities())) }

func (macSource) NewHold() Hold { return &assertion{} }

// assertion is one IOKit power assertion of the type PreventUserIdleSystemSleep.
type assertion struct {
	id   C.uint32_t
	held bool
}

func (a *assertion) Take() error {
	if a.held {
		return nil
	}
	name := C.CString(HoldName)
	defer C.free(unsafe.Pointer(name))
	if result := C.hold_take(name, &a.id); result != 0 {
		return fmt.Errorf("macOS refused the hold (0x%x)", uint32(result))
	}
	a.held = true
	return nil
}

func (a *assertion) Release() error {
	if !a.held {
		return nil
	}
	if result := C.hold_release(a.id); result != 0 {
		return fmt.Errorf("macOS did not release the hold (0x%x)", uint32(result))
	}
	a.held = false
	return nil
}
