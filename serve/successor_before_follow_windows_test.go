//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"sync"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// An update's registration follows the app's enrollment to the new
// registration while a helper's successor is being admitted: the first read
// sees the enrollment before the follow, the final read after it. The
// admission decides again from the followed enrollment and admits the
// successor. A plain refusal there is what a helper of .48 or 0.9.0 reads as
// final: it ends the handover and the open chat stays away.
func TestAdmissionDuringAFollowDecidesAgain(t *testing.T) {
	run, _ := messages1608Fixture(t)
	call, _ := messages1608Call(t)
	d := run.d
	peer, err := call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	mark := d.unconfirmed["native-agent"]
	d.mu.Unlock()
	image, err := os.ReadFile(mark.Program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(image)
	accepted := hex.EncodeToString(sum[:])
	var once sync.Once
	d.admissions.mu.Lock()
	d.admissions.answerRead = func() {
		once.Do(func() {
			// The update's registration edit: a new registration of the same
			// program, and the follow of the enrollment in the same edit.
			if !d.lock(run.ctx) {
				t.Error("no directory lock for the follow")
				return
			}
			defer d.unlock()
			err := d.withRegistrationLegacyEditLocked(run.ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
				before := d.movedAgentEntryLocked(legacy, "native-agent")
				v := legacy["native-agent"]
				v.Title = "Fixture agent, updated"
				legacy["native-agent"] = v
				_, err := d.followUpdatedApp(run.ctx, legacy, "native-agent", before, mark.Program, mark.ProgramKey, accepted)
				return err
			}, nil, false, true)
			if err != nil {
				t.Error("the follow:", err)
			}
		})
	}
	d.admissions.mu.Unlock()
	_, ok, err := d.captureApplicationAgent(run.ctx, peer, "native-agent")
	if err != nil || !ok {
		t.Fatalf("the admission across the follow: allowed %v, %v", ok, err)
	}
	d.mu.Lock()
	followed := d.unconfirmed["native-agent"]
	d.mu.Unlock()
	if followed.Agent == nil || followed.Agent.Binding == mark.Agent.Binding {
		t.Fatal("the follow did not move the enrollment's binding")
	}
}
