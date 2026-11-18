package main

import (
	"context"
	"sync"
	"time"
)

// resumeProbe is how often the macOS runtime compares the wall clock with
// the monotonic clock, and resumeJump the gap that reads as a resume.
const (
	resumeProbe = 30 * time.Second
	resumeJump  = 2 * time.Second
)

// followResume calls resumed after each resume from sleep until ctx ends or
// the returned function stops the watch and waits for it. Go's timers follow a
// clock that stands still while a Mac sleeps, and macOS reports sleep only
// to a run loop. The watch reads the wall clock and the monotonic clock
// every resumeProbe: a wall clock that moved more than resumeJump past the
// monotonic one slept in between.
func followResume(ctx context.Context, resumed func()) func() {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTimer(resumeProbe)
		defer timer.Stop()
		last := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			now := time.Now()
			if now.Round(0).Sub(last.Round(0))-now.Sub(last) > resumeJump {
				resumed()
			}
			last = now
			timer.Reset(resumeProbe)
		}
	}()
	return func() { cancel(); wg.Wait() }
}
