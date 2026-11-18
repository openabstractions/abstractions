package main

import (
	"context"
	"errors"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// followResume calls resumed after each resume from sleep until ctx ends or
// the returned function stops the watch and waits for it. Go's timers follow the
// monotonic clock, which stands still while the machine sleeps. A
// CLOCK_REALTIME timer armed far ahead with TFD_TIMER_CANCEL_ON_SET reads
// ECANCELED when the wall clock jumps, which the kernel reports at each
// resume and each clock set. A machine whose kernel refuses the timer
// follows no resume.
func followResume(ctx context.Context, resumed func()) func() {
	fd, err := unix.TimerfdCreate(unix.CLOCK_REALTIME, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		runtimeWarning("runtime: resume from sleep is not followed: " + err.Error())
		return func() {}
	}
	timer := os.NewFile(uintptr(fd), "resume-timer")
	arm := func() error {
		var now unix.Timespec
		if err := unix.ClockGettime(unix.CLOCK_REALTIME, &now); err != nil {
			return err
		}
		// A year ahead: the timer never fires; its cancellation is the event.
		at := unix.ItimerSpec{Value: unix.Timespec{Sec: now.Sec + 365*24*3600}}
		return unix.TimerfdSettime(fd, unix.TFD_TIMER_ABSTIME|unix.TFD_TIMER_CANCEL_ON_SET, &at, nil)
	}
	if err := arm(); err != nil {
		timer.Close()
		runtimeWarning("runtime: resume from sleep is not followed: " + err.Error())
		return func() {}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 8)
		for {
			_, err := timer.Read(buf)
			if ctx.Err() != nil || errors.Is(err, os.ErrClosed) {
				return
			}
			if err != nil && !errors.Is(err, unix.ECANCELED) {
				runtimeWarning("runtime: resume from sleep is no longer followed: " + err.Error())
				return
			}
			// A cancelled timer is a resume or a clock set; a timer that
			// fired after its year is neither, and is armed again.
			if err != nil {
				resumed()
			}
			if err := arm(); err != nil {
				runtimeWarning("runtime: resume from sleep is no longer followed: " + err.Error())
				return
			}
		}
	}()
	stop := context.AfterFunc(ctx, func() { timer.Close() })
	return func() {
		stop()
		timer.Close()
		wg.Wait()
	}
}
