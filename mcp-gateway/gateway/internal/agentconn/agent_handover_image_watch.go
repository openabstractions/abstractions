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
	image, err := nativecli.OpenMovableSource(ctx, program)
	if err != nil {
		return "", err
	}
	defer image.Close()
	return fileid.FileKeyOf(image)
}

// enrollmentMarkFolder is the runtime's folder that holds the enrollment mark
// files of this account.
func enrollmentMarkFolder() (string, error) {
	state, err := modelplace.RuntimeStateFor(runtime.GOOS, os.Getenv, os.UserHomeDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(state, "applications"), nil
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
	if folder, err := enrollmentMarkFolder(); err == nil {
		if changes, stop, err := watch.NativeDirEvents(folder, []string{filepath.Join(folder, "self-registered.json")}); err == nil {
			enrollmentChanges = changes
			defer stop()
		}
	}
	// Each native state gets one background attempt. The attempt lasts until
	// the successor arrives, the successor ends or the host ends; meanwhile
	// the chat stays with this process. A failed attempt waits
	// for the next publication, enrollment or runtime change. The enrollment
	// is compared by its revision and state: a write of the mark file that
	// leaves both as they were, such as a refused successor registering
	// itself, is no change.
	application := dedicatedAgentApplication(program)
	if stdio.plug {
		application = hostedApplication()
	}
	type generation struct {
		image      string
		runtime    uint64
		enrollment string
	}
	var attempted generation
	enrollment, enrollmentRead := "", false
	readEnrollment := func() {
		enrollmentRead = true
		if read == nil {
			return
		}
		current, err := read(ctx, application)
		if err != nil || current.Enrollment == nil {
			return
		}
		enrollment = current.Enrollment.Revision + "/" + current.Enrollment.State.String()
	}
	for ctx.Err() == nil && !stdio.HandedOver() {
		parked, parkChange := stdio.Parked()
		var runtimeGeneration uint64
		var runtimeChange <-chan struct{}
		if ready != nil {
			runtimeGeneration, runtimeChange = ready.snapshot()
		}
		if stdio.ImageMoved() {
			if !enrollmentRead {
				readEnrollment()
			}
			candidate, candidateErr := agentPublishedImageKey(ctx, program)
			next := generation{image: candidate, runtime: runtimeGeneration, enrollment: enrollment}
			if next != attempted && parked {
				original, originalErr := ownImageKey(ctx)
				if candidateErr == nil && originalErr == nil && candidate != original {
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
		changed := true
		select {
		case <-ctx.Done():
		case <-parkChange:
		case <-runtimeChange:
		case _, open := <-imageChanges:
			if !open {
				imageChanges = nil
			}
		case _, open := <-enrollmentChanges:
			if !open {
				enrollmentChanges = nil
			}
			before := enrollment
			readEnrollment()
			changed = enrollment != before
		}
		// A tool call waiting for the successor retries on the same change.
		if changed {
			stdio.NoteChange()
		}
	}
}
