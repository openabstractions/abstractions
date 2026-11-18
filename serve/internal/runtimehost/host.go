// Package runtimehost owns an installed central runtime process and its lifecycle.
package runtimehost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var ErrForced = errors.New("runtimehost: graceful shutdown expired; forced termination requested")

type Options struct {
	Executable string    // Empty selects the exact installed sibling; overrides must be absolute.
	Args       []string  // Runtime flags appended to serve runtime --supervised.
	Inherit    []uintptr // Further inheritable handles the child receives at the same values.
	// The caller owns every limit. Zero StartupTimeout leaves readiness to
	// the Start context; zero ShutdownTimeout terminates at once on Close;
	// ForceTimeout is required: the process tree's termination needs it.
	StartupTimeout, ShutdownTimeout, ForceTimeout time.Duration
	Stderr                                        *os.File
}

// ExitError is a child's nonzero exit code.
type ExitError int

func (e ExitError) Error() string { return fmt.Sprintf("runtimehost: child exit code %d", int(e)) }

// ExitCode is the child's exit code.
func (e ExitError) ExitCode() int { return int(e) }

type process interface {
	wait() error
	terminate() error
	pid() int
}
type Host struct {
	child             process
	control           *os.File
	output            *os.File
	done              chan struct{}
	shutdown, force   time.Duration
	closeOnce         sync.Once
	closeErr, exitErr error
	forced            atomic.Bool
}

func (h *Host) PID() int { return h.child.pid() }

// Wait returns the observed child result, including failures concurrent with Close.
func (h *Host) Wait() error {
	<-h.done
	if h.exitErr == nil && h.forced.Load() {
		return ErrForced
	}
	return h.exitErr
}
func (h *Host) Close() error {
	h.closeOnce.Do(func() {
		h.control.Close()
		if h.shutdown > 0 {
			select {
			case <-h.done:
				h.closeErr = h.exitErr
				return
			case <-time.After(h.shutdown):
			}
		}
		forced := limit(h.force)
		h.forced.Store(true)
		if err := h.child.terminate(); err != nil {
			h.closeErr = err
			return
		}
		select {
		case <-h.done:
			h.closeErr = errors.Join(ErrForced, h.exitErr)
		case <-forced:
			h.closeErr = fmt.Errorf("%w: exit not observed within force deadline", ErrForced)
		}
	})
	return h.closeErr
}

// limit fires after the caller's limit d; zero d never fires, so the wait
// ends on its events alone.
func limit(d time.Duration) <-chan time.Time {
	if d <= 0 {
		return nil
	}
	return time.After(d)
}

func Start(ctx context.Context, o Options) (*Host, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, p := range []*time.Duration{&o.StartupTimeout, &o.ShutdownTimeout, &o.ForceTimeout} {
		if *p < 0 {
			return nil, errors.New("runtimehost: negative timeout")
		}
	}
	if o.ForceTimeout == 0 {
		return nil, errors.New("runtimehost: the caller must set ForceTimeout")
	}
	if o.Executable == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		o.Executable = filepath.Join(filepath.Dir(self), executableName)
	}
	if !filepath.IsAbs(o.Executable) {
		return nil, errors.New("runtimehost: executable must be absolute")
	}
	for _, arg := range o.Args {
		name := strings.TrimLeft(arg, "-")
		if name == "supervised" || strings.HasPrefix(name, "supervised=") {
			return nil, errors.New("runtimehost: Args cannot override supervision")
		}
	}

	child, control, output, err := launch(ctx, o)
	if err != nil {
		return nil, err
	}
	h := &Host{child: child, control: control, output: output, done: make(chan struct{}), shutdown: o.ShutdownTimeout, force: o.ForceTimeout}
	go func() { h.exitErr = child.wait(); control.Close(); output.Close(); close(h.done) }()
	ready := make(chan error, 1)
	go func() {
		const marker = "READY 1\n"
		b := make([]byte, len(marker))
		_, err := io.ReadFull(output, b)
		if err == nil && string(b) != marker {
			err = fmt.Errorf("runtimehost: malformed readiness %q", b)
		}
		ready <- err
		if err == nil {
			io.Copy(io.Discard, output)
		}
	}()
	readiness := limit(o.StartupTimeout)
	select {
	case err = <-ready:
		if err != nil {
			h.Close()
			// A child that ended before readiness keeps its exit code, as
			// exit 7 asks its supervisor to start it again.
			select {
			case <-h.done:
				err = errors.Join(err, h.exitErr)
			default:
			}
			return nil, fmt.Errorf("runtimehost readiness: %w", err)
		}
	case <-h.done:
		return nil, fmt.Errorf("runtimehost: exited before readiness: %w", h.exitErr)
	case <-ctx.Done():
		h.Close()
		return nil, ctx.Err()
	case <-readiness:
		h.Close()
		return nil, errors.New("runtimehost: readiness deadline expired")
	}
	if err := ctx.Err(); err != nil {
		h.Close()
		return nil, err
	}
	go func() {
		select {
		case <-ctx.Done():
			h.Close()
		case <-h.done:
		}
	}()
	return h, nil
}
