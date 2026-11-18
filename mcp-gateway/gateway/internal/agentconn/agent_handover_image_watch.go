package agentconn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// newAgentPublishedImageWatch arms a native notification for the published
// connector before the caller reads its file key. Changes can coalesce. A
// closed stream requires fresh watch custody before another wait.
func newAgentPublishedImageWatch(program string) (<-chan struct{}, func(), error) {
	if !filepath.IsAbs(program) {
		return nil, nil, errors.New("handover: the published connector path must be absolute")
	}
	program = filepath.Clean(program)
	return watch.NativeDirEvents(filepath.Dir(program), []string{program})
}

// agentPublishedImageKey reads the exact file occurrence at the published
// name. A notification carries no identity. The launcher independently
// holds and authorizes any image it starts.
func agentPublishedImageKey(ctx context.Context, program string) (string, error) {
	image, err := nativecli.OpenSource(ctx, program)
	if err != nil {
		return "", err
	}
	defer image.Close()
	return fileid.FileKeyOf(image)
}

func watchNativeAgentHandover(ctx context.Context, stdio *agentStdio, program string, read agentEnrollmentRead, ready *agentRuntimeChanges) {
	imageChanges, stopImage, err := newAgentPublishedImageWatch(program)
	if err == nil {
		defer stopImage()
	}
	// An image can be published before its enrollment commit. The directory
	// notification prompts the existing authenticated enrollment read again.
	// It reads no contents of the mark file and supplies no authority.
	var enrollmentChanges <-chan struct{}
	if state, err := modelplace.RuntimeStateFor(runtime.GOOS, os.Getenv, os.UserHomeDir); err == nil {
		folder := filepath.Join(state, "applications")
		if changes, stop, err := watch.NativeDirEvents(folder, []string{filepath.Join(folder, "self-registered.json")}); err == nil {
			enrollmentChanges = changes
			defer stop()
		}
	}
	// Each native state gets one background attempt. A failed attempt waits
	// for the next publication, enrollment or runtime change.
	type generation struct {
		image      string
		runtime    uint64
		enrollment uint64
	}
	var attempted generation
	var enrollment uint64
	for ctx.Err() == nil && !stdio.HandedOver() {
		parked, parkChange := stdio.Parked()
		var runtimeGeneration uint64
		var runtimeChange <-chan struct{}
		if ready != nil {
			runtimeGeneration, runtimeChange = ready.snapshot()
		}
		if stdio.ImageMoved() {
			candidate, candidateErr := agentPublishedImageKey(ctx, program)
			next := generation{image: candidate, runtime: runtimeGeneration, enrollment: enrollment}
			if next != attempted && parked {
				original, originalErr := agentPublishedImageKey(ctx, ownImagePath())
				if candidateErr == nil && originalErr == nil && candidate != original &&
					agentEnrollmentHolds(ctx, read, dedicatedAgentApplication(program), program) == nil {
					err := stdio.Recover(ctx)
					if !errors.Is(err, handover.ErrPublicationPending) {
						attempted = next
						if err != nil {
							//unchecked: diagnostic for a failed handover; stderr has no fallback destination
							fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: %v\n", os.Getpid(), err)
						}
					}
				}
			} else if next != attempted && stdio.Request(ctx) {
				attempted = next
			}
		}
		if stdio.HandedOver() {
			return
		}
		// The published name's own notification reports Setup moving this
		// image aside. Without it, the next tool call that reaches the moved
		// helper starts the handover itself.
		select {
		case <-ctx.Done():
		case <-parkChange:
		case <-runtimeChange:
		case _, open := <-imageChanges:
			if !open {
				imageChanges = nil
			}
		case _, open := <-enrollmentChanges:
			enrollment++
			if !open {
				enrollmentChanges = nil
			}
		}
		// A tool call waiting for the successor retries on the same change.
		stdio.NoteChange()
	}
}
