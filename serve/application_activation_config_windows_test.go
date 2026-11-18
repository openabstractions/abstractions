package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestLegacyNativeActivationRequiresAndHoldsSavedRegistryImage(t *testing.T) {
	for _, mode := range []string{"matching", "changed bytes", "missing pin", "missing file", "signed unpinned", "malformed registry"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			state := t.TempDir()
			program := filepath.Join(state, "fixture.exe")
			if mode == "signed unpinned" {
				// The inbox signed control is observed only. The test
				// never modifies it or passes it to the real launcher.
				program = filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
			} else {
				copyTestImage(t, program)
			}
			program = identity.NormalizeSubjectProgram(program)
			d := registration1459Directory(t, state)
			operator := rights.Subject{Account: "account", Program: filepath.Join(state, "operator.exe")}
			app := rights.Subject{Account: operator.Account, Program: program}
			recipe := &wire.ApplicationActivationRecipe{
				Arguments: []string{"--fixture"}, Readiness: wire.ApplicationInterface{Name: "tools", Protocol: "mcp", Contract: "example/tools@1"},
				ReadinessTimeoutMs: 5000,
			}
			descriptor := wire.ApplicationDescriptor{Name: "editor", Program: program, Title: "Editor", Activation: recipe}
			if got := d.register(ctx, operator, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(got)
			}
			if mode != "missing pin" {
				image, err := openRegistryProgramImage(ctx, fileid.Self, program)
				if err != nil {
					t.Fatal(err)
				}
				source := applicationV3Source{Program: program, FileKey: applicationV3HeldKey(image), Code: image.Code, Proof: image.Proof}
				if mode != "signed unpinned" {
					source.ImageSHA256, err = oasetup.RegistryHeldImageSHA256(ctx, image)
				}
				closeErr := image.Close()
				if err != nil || closeErr != nil {
					t.Fatal(err, closeErr)
				}
				if mode == "signed unpinned" && !source.signed() {
					t.Fatalf("the inbox control has no native bound signature: %+v", source)
				}
				saveActivationFixtureImage(t, d, source)
			}
			const malformed = "malformed Registry fixture"
			index := filepath.Join(d.v3.dir, "index.json")
			switch mode {
			case "changed bytes":
				f, err := os.OpenFile(program, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.Write([]byte{0})
				if closeErr := f.Close(); err != nil || closeErr != nil {
					t.Fatal(err, closeErr)
				}
			case "missing file":
				if err := os.Remove(program); err != nil {
					t.Fatal(err)
				}
			case "malformed registry":
				if err := os.WriteFile(index, []byte(malformed), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var launches atomic.Int32
			d.launch = func(_ context.Context, path string, args []string) error {
				launches.Add(1)
				if path != program || !reflect.DeepEqual(args, recipe.Arguments) {
					t.Errorf("launch %q %q", path, args)
				}
				if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
					_ = f.Close()
					t.Error("saved image was not held during platform launch")
				}
				presence := d.announce(ctx, app, wire.ApplicationPresence{
					Application: descriptor.Name, Interfaces: []wire.ApplicationInterface{recipe.Readiness}, LeaseMs: 1000,
				})
				if presence.Outcome != wire.ApplicationOutcomeApplied {
					t.Errorf("announce: %+v", presence)
				}
				return nil
			}
			got := d.activate(ctx, operator, descriptor.Name)
			if mode != "matching" {
				if got.Outcome != wire.ApplicationActivationOutcomeLaunchRefused || got.Reason != "program_unverified" || launches.Load() != 0 {
					t.Fatalf("activation without its saved image: %+v, launches %d", got, launches.Load())
				}
				if mode == "malformed registry" {
					raw, err := os.ReadFile(index)
					if err != nil || string(raw) != malformed {
						t.Fatalf("refused activation modified the Registry index: %q, %v", raw, err)
					}
				}
				return
			}
			if got.Outcome != wire.ApplicationActivationOutcomeReady || !got.Started || launches.Load() != 1 {
				t.Fatalf("saved image activation: %+v, launches %d", got, launches.Load())
			}
			f, err := os.OpenFile(program, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal("launch did not release its image", err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLegacyNativeActivationUsesSignedGroupedKeepDigest(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	d := run.d
	d.askKeep = nil
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	// Copy the embedded-signed Git fixture beside the test runtime, where
	// grouped review can hold it. All activation effects stay inert.
	signed := filepath.Join(os.Getenv("ProgramFiles"), "Git", "cmd", "git.exe")
	raw, err := os.ReadFile(signed)
	if err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	f, err := os.CreateTemp(filepath.Dir(self), "legacy-signed-keep-*.exe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	program := identity.NormalizeSubjectProgram(f.Name())
	image, err := openRegistryProgramImage(ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	source := applicationV3Source{Program: program, FileKey: applicationV3HeldKey(image), Code: image.Code, Proof: image.Proof}
	digest, err := oasetup.RegistryHeldImageSHA256(ctx, image)
	if err := errors.Join(err, image.Close()); err != nil || !source.signed() || source.Code.Catalog || digest == "" {
		t.Fatalf("the copied control lacks a verified signed image: %+v, %v", source, err)
	}
	candidate := registry3Candidate(t, "signed-legacy")
	candidate.Key, candidate.Spec.Program = program, program
	candidate.State, candidate.Verification, candidate.VerificationReason = registration.StatePendingApproval, registration.VerificationVerified, ""
	saved := d.publishProgramRegistration(ctx, "", true, candidate, &source, run.f.panel.Program)
	if saved.Outcome != registration.OutcomeApplied {
		t.Fatal(saved)
	}
	group := &shippedProgramReview{report: func(err error) { t.Log(err) }}
	group.snapshot(ctx, []shippedImageReviewCandidate{{program, saved.Revision, "approval:pending"}})
	group.attach(run.k)
	t.Cleanup(group.stop)
	group.mu.Lock()
	question := group.question
	group.mu.Unlock()
	if question == "" {
		t.Fatal("grouped review did not ask about the held signed image")
	}
	answer(t, run.f, question, "keep")
	eventually(t, time.Until(testWaitDeadline(t)), "grouped Keep saving the exact signed digest", func() bool {
		kept, revision, err := d.programImage(ctx, program)
		pinned := source
		pinned.ImageSHA256 = digest
		return err == nil && kept != nil && *kept == pinned && revision != saved.Revision
	})
	recipe := &wire.ApplicationActivationRecipe{
		Readiness: wire.ApplicationInterface{Name: "tools", Protocol: "mcp", Contract: "example/tools@1"}, ReadinessTimeoutMs: 2000,
	}
	descriptor := wire.ApplicationDescriptor{Name: "editor", Program: program, Title: "Editor", Activation: recipe}
	if got := d.register(ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	policy := run.f.a.rights.policy
	if err := policy.RegisterAction(ActionApplicationActivate); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(run.f.panel, ActionApplicationActivate, "app:editor", true); err != nil {
		t.Fatal(err)
	}
	var launches atomic.Int32
	d.launch = func(_ context.Context, path string, _ []string) error {
		launches.Add(1)
		if path != program {
			t.Errorf("launch %q, want %q", path, program)
		}
		// Record that the launch boundary was admitted without running a process.
		return errors.New("inert launcher")
	}
	if got := d.activate(ctx, run.f.panel, descriptor.Name); got.Outcome != wire.ApplicationActivationOutcomeLaunchRefused ||
		got.Reason != "launch" || launches.Load() != 1 {
		t.Fatalf("activation did not reach the platform with the grouped pin: %+v, launches %d", got, launches.Load())
	}
}

func TestActivationConfigurationPreservesActualLiveInbox(t *testing.T) {
	run, _ := messages1608Fixture(t)
	call, _ := messages1608Call(t)
	instance := messages1608Presence(t, run, call, "", "ctx")
	opened := run.d.openNativeInbox(run.ctx, call, instance, "ctx", "ready")
	if opened.outcome != "opened" {
		t.Fatal(opened)
	}
	row := messages1608Row(t, run.d)
	before := run.d.currentAgentEnrollment(run.ctx, "native-agent")
	descriptor, _, err := run.d.agentSnapshot(run.ctx, "native-agent")
	if err != nil {
		t.Fatal(err)
	}
	request := applications.ActivationConfiguration{Expected: descriptor, Activation: &wire.ApplicationActivationRecipe{Arguments: []string{"fixed"}, Readiness: wire.ApplicationInterface{Name: "messages", Protocol: "mcp", Contract: "abstraction.facade/messages@1"}, ReadinessTimeoutMs: 1000}}
	for _, recipe := range []*wire.ApplicationActivationRecipe{request.Activation, nil} {
		request.Activation = recipe
		if out := run.d.setActivation(run.ctx, run.f.panel, request, nil); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(out)
		}
		if after := run.d.currentAgentEnrollment(run.ctx, "native-agent"); !reflect.DeepEqual(before, after) {
			t.Fatal(before, after)
		}
		currentRow := messages1608Row(t, run.d)
		owned, ownerErr := run.d.withNativeInboxOwner(run.ctx, call, instance, "ctx", nil)
		if !owned || ownerErr != nil || currentRow == nil || currentRow.pin != row.pin || currentRow.revision != row.revision || currentRow.instance != row.instance {
			t.Fatalf("activation edit retired live inbox: owned=%v err=%v row=%v", owned, ownerErr, currentRow != nil)
		}
		if again := run.d.openNativeInbox(run.ctx, call, instance, "ctx", "ready"); again.outcome != "opened" || again.revision != opened.revision {
			t.Fatal("activation edit changed live occurrence", again)
		}
		// Ordinary renewal replaces its independent native pin. The next
		// configuration must preserve that freshly renewed occurrence.
		row = messages1608Row(t, run.d)
		request.Expected, _, err = run.d.agentSnapshot(run.ctx, "native-agent")
		if err != nil {
			t.Fatal(err)
		}
	}
}
