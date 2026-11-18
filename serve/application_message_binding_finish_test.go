package main

import (
	"context"
	"errors"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestLegacyRegisterReportsOnlyTheCallCreatingTheEntry(t *testing.T) {
	for _, mode := range []string{"plain", "message", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			program := identityProgram(t, "bound.exe")
			panel := rights.Subject{Account: "account", Program: identityProgram(t, "panel.exe")}
			images := map[string]applicationLegacyPin{program: unsignedPin(program, "a")}
			state := t.TempDir()
			d := identityDirectory(t, state, images)
			entry := wire.ApplicationDescriptor{Name: "bound", Program: program, Title: "Bound", Activation: startedWith("--serve")}
			if mode == "interrupted" {
				d.messageBlock = func(context.Context, string) error { return errors.New("publication interrupted") }
				if change, created := d.registerWithCreation(t.Context(), panel, asks.Publisher{}, entry); change.Outcome != wire.ApplicationOutcomeUnavailable || created {
					t.Fatalf("interrupted publication: %v created=%t", change, created)
				}
				d = identityDirectory(t, state, images)
			}
			if mode != "plain" {
				d.messageBlock = func(context.Context, string) error { return nil }
			}
			type registration struct {
				change  wire.ApplicationChange
				created bool
			}
			calls := make(chan registration, 2)
			start := make(chan struct{})
			for range cap(calls) {
				go func() {
					<-start
					change, created := d.registerWithCreation(t.Context(), panel, asks.Publisher{}, entry)
					calls <- registration{change, created}
				}()
			}
			close(start)
			var creations int
			for range cap(calls) {
				result := <-calls
				if result.change.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatalf("concurrent registration: %+v", result)
				}
				if result.created {
					creations++
				}
			}
			if creations != 1 {
				t.Fatalf("reported creations: %d", creations)
			}
			entry.Title = "Updated"
			change, created := d.registerWithCreation(t.Context(), panel, asks.Publisher{}, entry)
			if change.Outcome != wire.ApplicationOutcomeApplied || created || d.descriptors[entry.Name].Title != entry.Title {
				t.Fatalf("same-program update: %v created=%t", change, created)
			}
		})
	}
}

// A caller who leaves once a message-bound Register or Remove has made its
// first write still gets the whole change: the publication releases its
// reservation, and the removal drops the descriptor, its mark and its pin.
func TestApplicationsMessageBindingFinishesAfterCallerLeaves(t *testing.T) {
	program := identityProgram(t, "bound.exe")
	images := map[string]applicationLegacyPin{program: unsignedPin(program, "a")}
	d := identityDirectory(t, t.TempDir(), images)
	// The caller leaves while its change retires the name's message
	// permissions, after the change's first write.
	leaving := func() context.Context {
		caller, leave := context.WithCancel(t.Context())
		t.Cleanup(leave)
		d.messageBlock = func(context.Context, string) error {
			leave()
			return nil
		}
		return caller
	}
	entry := wire.ApplicationDescriptor{Name: "bound", Program: program, Title: "Bound", Activation: startedWith("--serve")}
	caller := leaving()
	if r := d.register(caller, identityOperator, entry); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("the publication was cut", r)
	}
	if caller.Err() == nil {
		t.Fatal("the caller did not leave during the publication")
	}
	if mark, marked := d.unconfirmed["bound"]; marked && mark.Removing {
		t.Fatal("the publication kept its reservation", mark)
	}
	caller = leaving()
	if r := d.remove(caller, identityOperator, "bound"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("the removal was cut", r)
	}
	if caller.Err() == nil {
		t.Fatal("the caller did not leave during the removal")
	}
	_, described := d.descriptors["bound"]
	_, marked := d.unconfirmed["bound"]
	_, pinned := d.pins["bound"]
	if described || marked || pinned {
		t.Fatal("the removal left records behind", described, marked, pinned)
	}
}
