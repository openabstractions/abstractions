package main

import (
	"context"
	"sync"
	"testing"
	"time"
)

// runtimeTestContext keeps a retained fixture alive for the invoking test.
// Protocol, authorization and operation deadlines remain with their owners.
func runtimeTestContext(t *testing.T, parent context.Context) (context.Context, context.CancelFunc) {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		return context.WithDeadline(parent, deadline)
	}
	return context.WithCancel(parent)
}

// runtimeTestBudgetMillis keeps fixture operation bounds within both the
// invoking test's remaining lifetime and the operation's existing contract cap.
func runtimeTestBudgetMillis(t *testing.T, maximum time.Duration) int64 {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		maximum = min(maximum, time.Until(deadline))
	}
	if maximum < time.Second {
		t.Fatal("fixture caller has less than one second remaining")
	}
	return maximum.Milliseconds()
}

// armedDeadline is a context whose deadline passes when expire is called, so
// a case reaches its deadline at one exact step however slowly it runs. It
// also ends with its parent.
type armedDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
	err  error
}

func newArmedDeadline(parent context.Context) *armedDeadline {
	d := &armedDeadline{Context: parent, done: make(chan struct{})}
	context.AfterFunc(parent, func() { d.end(parent.Err()) })
	return d
}

func (d *armedDeadline) expire() { d.end(context.DeadlineExceeded) }

func (d *armedDeadline) end(err error) {
	d.once.Do(func() {
		d.err = err
		close(d.done)
	})
}

func (d *armedDeadline) Done() <-chan struct{} { return d.done }

func (d *armedDeadline) Err() error {
	select {
	case <-d.done:
		return d.err
	default:
		return nil
	}
}
