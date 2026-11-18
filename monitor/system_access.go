package main

import (
	"errors"
	"log/slog"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/protected"
)

// launchSystemAccess starts the installed protected-operation helper beside
// the Panel through the platform's administrator prompt (facade FAC-H3). It
// returns once the person answered the prompt and records the outcome, the
// machine's UAC policy and, later, the helper's exit. A layout with no
// trusted helper launches nothing; the ticket then expires unclaimed.
func launchSystemAccess(owner uintptr, operation, ticket string) {
	image, err := protected.OwnImage()
	if err != nil {
		slog.Warn("system access failed", "component", "system access", "access", ticket, "cause", err)
		return
	}
	helper, err := protected.TrustedHelper(image)
	if err != nil {
		slog.Warn("no administrator prompt raised: {cause}", "component", "system access", "access", ticket, "cause", err)
		return
	}
	policy := protected.ReadUACPolicy()
	wait, err := protected.Launch(owner, helper, operation, ticket)
	switch {
	case errors.Is(err, protected.ErrCancelled):
		slog.Warn("the administrator prompt was refused; {policy}", "component", "system access", "access", ticket, "policy", policy)
		return
	case err != nil:
		slog.Warn("the helper did not start: {cause}; {policy}", "component", "system access", "access", ticket, "cause", err, "policy", policy)
		return
	}
	slog.Info("the administrator prompt was approved; {policy}", "component", "system access", "access", ticket, "policy", policy)
	go func() {
		code, err := wait(protected.HelperDeadline + 15*time.Second)
		slog.Warn("helper exit {code} {cause}", "component", "system access", "access", ticket, "code", code, "cause", err)
	}()
}
