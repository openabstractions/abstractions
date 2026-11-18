package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The installed Panel registers a host program it found, as its OpenCode
// connection does, over applications@2. The name waits for the person, the
// Panel's call ends, and after Allow the held registration applies. The Panel
// then lists the entry: the apply gives it the same read and activate rows a
// fresh Panel registration gets. Without Allow, or from an operator that is
// not the Panel, it gets none.
func TestPanelRegistrationHeldForNameIsListedToThePanelAfterAllow(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("the local transport cannot prove the fixture program")
	}
	if exe, err := os.Executable(); err == nil {
		if held, err := fileid.Open(t.Context(), fileid.Self, identity.NormalizeSubjectProgram(exe), fileid.Options{Links: fileid.RefuseLinks}); err == nil {
			durable := held.FileID().Durability() == fileid.Persistent
			held.Close()
			if !durable {
				t.Skip("the test binary is on a volume without persistent file identities")
			}
		}
	}
	for _, mode := range []string{"allow", "deny", "operator without Panel proof"} {
		t.Run(mode, func(t *testing.T) {
			allow, rows := mode != "deny", mode == "allow"
			ctx := t.Context()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			panel := rwire.Subject{Account: r.owner, Program: identity.NormalizeSubjectProgram(exe)}
			r.panels.close()
			if mode != "operator without Panel proof" {
				image, err := openPanelImage(ctx, fileid.Self, panel.Program, fileid.RefuseLinks)
				if err != nil {
					t.Fatal(err)
				}
				r.panels = panelRoster{images: []fileid.Handle{image}, imagePaths: []string{panel.Program}}
			}
			r.operators = []string{filepath.Join(t.TempDir(), "runtime.exe"), panel.Program}
			if err := r.install([]string{ActionApplicationManage, ActionApplicationRead, ActionApplicationActivate}, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(panel, ActionApplicationManage, "account", true); err != nil {
				t.Fatal(err)
			}
			d, err := openTestApplications(t.TempDir(), r.owner, func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
				return r.decide(ctx, subject, action, resource).Outcome == rwire.DecisionOutcomePermitted, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			host := filepath.Join(t.TempDir(), "OpenCode.exe")
			d.legacyPin = func(_ context.Context, program string) (applicationLegacyPin, error) {
				return applicationLegacyPin{Program: program, Proof: identity.ProofUnsigned, Image: strings.Repeat("a", 64), ImageSize: 1}, nil
			}
			// The person's name answer: pending until answered, then the
			// standing the answer wrote.
			answered := make(chan bool, 1)
			var decided bool
			d.receiveGrant = func(context.Context, rwire.Subject, func() asks.Publisher, string, identity.Code, identity.Proof) string {
				return ""
			}
			d.receiveGrantAsked = func(_ context.Context, s rwire.Subject, _ func() asks.Publisher, name string, _ identity.Code, _ identity.Proof) (string, string) {
				if !identity.SameSubjectProgram(s.Program, host) || name != "opencode" {
					t.Errorf("the name question names %s for %q", s.Program, name)
				}
				if decided {
					return "", ""
				}
				return receiveNamePending, "question-1"
			}
			d.receiveAwait = func(ctx context.Context, _ rwire.Subject, question string) bool {
				select {
				case ok := <-answered:
					decided = ok
					return ok
				case <-ctx.Done():
					return false
				}
			}
			d.pendingLife = ctx
			d.heldPanelRegistered = r.heldPanelRegistered(func(err error) { t.Error(err) })
			endpoint := fullEndpoint(t, "panel-held-"+d.epoch[:12])
			skipWithoutProgramProof(t, endpoint)
			h, err := listenApplications(endpoint, d, r.owner, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			h.registrationRights = r
			served, stop := context.WithCancel(ctx)
			finished := make(chan error, 1)
			go func() { finished <- h.Serve(served) }()
			t.Cleanup(func() {
				stop()
				if err := h.Close(); err != nil {
					t.Error(err)
				}
				<-finished
			})
			expect := runtimeExpectation(t)
			c := wire.NewApplicationsClient(listen.FrameClient{Endpoint: endpoint, Server: &expect, MaxFrame: 1 << 20}.WithContext(ctx))
			entry := wire.ApplicationDescriptor{Name: "opencode", Title: "OpenCode with OA", Program: host, StartGuidance: "Open OpenCode"}
			if got, err := c.Register(entry); err != nil || got.Outcome != wire.ApplicationOutcomeForbidden || got.Reason != receiveNamePending {
				t.Fatal(got, err)
			}
			held := d.pending.get(host, "opencode")
			if held == nil {
				t.Fatal("the Panel's registration was not held for the name")
			}
			answered <- allow
			select {
			case <-held.done:
			case <-ctx.Done():
				t.Fatal("the held registration was not settled")
			}
			resource := "app:opencode"
			for _, action := range []string{ActionApplicationRead, ActionApplicationActivate} {
				got := r.policy.ReadRule(panel, action, resource)
				if rows != (got.Record != nil && got.Record.Rule.Permit && got.Record.Why == registeredPanelWhy) {
					t.Fatalf("%s: the Panel's %s row reads %+v", mode, action, got.Record)
				}
			}
			page, err := c.Observe("", 0)
			if err != nil || page.Outcome != wire.ApplicationOutcomePage {
				t.Fatal(page, err)
			}
			if listed := len(page.Applications) == 1 && page.Applications[0].Descriptor.Name == "opencode"; listed != rows {
				t.Fatalf("%s: the Panel lists %+v", mode, page.Applications)
			}
		})
	}
}
