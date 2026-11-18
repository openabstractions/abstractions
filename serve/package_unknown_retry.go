package main

import (
	"context"
	"errors"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// whilePackageUnknown runs read again while it answers
// identity.ErrPackageUnknown and ctx's deadline leaves time. Each pause is an
// eighth of the time left, so the reads spread over the caller's own time. A
// ctx without a deadline reads once.
func whilePackageUnknown(ctx context.Context, read func() error) error {
	for {
		err := read()
		if !errors.Is(err, identity.ErrPackageUnknown) {
			return err
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			return err
		}
		pause := time.Until(deadline) / 8
		if pause <= 0 {
			return err
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}
