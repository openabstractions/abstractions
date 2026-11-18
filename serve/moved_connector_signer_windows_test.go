package main

import (
	"bytes"
	"context"
	"os"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A moved image decides by its own file identity and
// signer. Bytes written in place keep the file ID, so a moved image whose new
// bytes carry another signer loses the kept image's standing.
func TestMovedConnectorStandingNeedsTheKeptSigner(t *testing.T) {
	run, request := agentUpdateFixture(t)
	first := agentUpdateRound(t, run, request, ".staged")
	claude := "batch-claude"
	caller := movedCaller(t, run, first[claude], 0)
	if standing, kept := run.d.movedConnectorStanding(run.ctx, caller); !kept || standing.Program != run.d.currentAgentEnrollment(run.ctx, claude).Enrollment.Program {
		t.Fatal("the kept moved image lost its standing", standing)
	}

	// The fixture reader names the signer the bytes carry.
	enrolled := run.d.agentImage
	run.d.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := enrolled(ctx, program, binding)
		if raw, readErr := os.ReadFile(program); err == nil && readErr == nil && bytes.HasPrefix(raw, []byte("other signer")) {
			image.Publisher = asks.Publisher{Subject: "Other Publisher", Trusted: true}
		}
		return image, err
	}
	before, err := fileid.Open(run.ctx, fileid.Self, caller.Program, fileid.Options{})
	if err != nil {
		t.Fatal(err)
	}
	key := before.FileID().Key()
	before.Close()
	f, err := os.OpenFile(caller.Program, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("other signer's program"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := fileid.Open(run.ctx, fileid.Self, caller.Program, fileid.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if after.FileID().Key() != key {
		t.Fatal("an in-place write changed the file ID; the fixture proves nothing")
	}
	after.Close()
	run.d.agentImages.forget()

	if _, kept := run.d.movedConnectorStanding(run.ctx, caller); kept {
		t.Fatal("a moved image with another signer kept the standing")
	}
	if got := run.d.authorized(run.ctx, caller, ActionApplicationRead, "app:"+claude); got != wire.ApplicationOutcomeForbidden {
		t.Fatal("a moved image with another signer was authorized", got)
	}
	if got := run.d.announce(run.ctx, caller, wire.ApplicationPresence{Application: claude, LeaseMs: 30000, Contexts: []wire.ApplicationContext{{Name: "native-moved"}}}); got.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a moved image with another signer announced", got)
	}
}
