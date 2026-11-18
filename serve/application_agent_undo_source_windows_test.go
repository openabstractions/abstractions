package main

import (
	"context"
	"os"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The source an Undo records is the installer-recorded source at the
// parent's path with the parent's maker, component and channel; any other
// file there leaves the parent's source in place.
func TestUndoRecordsOnlyTheInstalledSourceOfTheSameLine(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	channel := ""
	read := run.d.agentImage
	run.d.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := read(ctx, program, binding)
		if err == nil && image.Release != nil {
			if payload, _ := os.ReadFile(program); strings.HasPrefix(string(payload), "fourth") {
				image.Release.Release[3] = 4
				if channel != "" {
					image.Release.Channel = channel
				}
			}
		}
		return image, err
	}
	pins := keepPins(t, run, request)
	intent, _, _ := interruptedMixed(t, run, request, pins)
	if err := os.WriteFile(request.SourceProgram, []byte("third installed gateway"), 0o600); err != nil {
		t.Fatal(err)
	}
	run.d.agentImages.forget()
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "updated" {
		t.Fatalf("commit: %+v", got)
	}
	parent := func() *applicationAgentUpdate {
		if !run.d.lock(run.ctx) {
			t.Fatal("lock")
		}
		defer run.d.unlock()
		var u *applicationAgentUpdate
		if err := run.d.withRegistrationReadLocked(run.ctx, func(map[string]wire.ApplicationDescriptor) error {
			marks, _, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
			u = agentUpdateIndex(marks)[intent]
			return err
		}); err != nil || u == nil {
			t.Fatalf("parent %v (%v)", u, err)
		}
		return u
	}()
	if err := os.WriteFile(request.SourceProgram, []byte("fourth installed gateway"), 0o600); err != nil {
		t.Fatal(err)
	}
	excluded := run.d.agentExcluded
	recorded := true
	run.d.agentExcluded = func(ctx context.Context, program, key string) (bool, error) {
		if !recorded {
			return false, nil
		}
		return excluded(ctx, program, key)
	}
	source := func() agentUpdateImage {
		run.d.agentImages.forget()
		s, _ := run.d.agentUndoSource(run.ctx, parent)
		return s
	}
	if got := source(); sameUpdateImage(got, parent.Source) {
		t.Fatal("the installer-recorded source of the same line was not recorded")
	}
	recorded = false
	if got := source(); !sameUpdateImage(got, parent.Source) {
		t.Fatalf("a source the installer did not record was recorded: %+v", got)
	}
	recorded, channel = true, "other"
	now, release := func() (agentUpdateImage, *agentNativeRelease) {
		run.d.agentImages.forget()
		return run.d.agentUndoSource(run.ctx, parent)
	}()
	if !sameUpdateImage(now, parent.Source) {
		t.Fatalf("a source of another channel was recorded: %+v", now)
	}
	child := *parent
	child.Request = applications.AgentUpdateRequest{UndoOf: parent.ID}
	other := *release
	other.Channel = "other"
	child.Source, child.SourceRelease = updateImageOrFail(t, request.SourceProgram), &other
	if agentUndoSourceHolds(parent, &child) {
		t.Fatal("an Undo whose source has another channel holds")
	}
}

func updateImageOrFail(t *testing.T, program string) agentUpdateImage {
	t.Helper()
	image, err := updateImage(t.Context(), program)
	if err != nil {
		t.Fatal(err)
	}
	return image
}
