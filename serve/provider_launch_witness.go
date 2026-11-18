package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

const providerLaunchEvent = "providers.saved_image.start"

// Diagnostic evidence of an unsigned provider program starting from the image
// its Keep saved. The launch uses its normal authority, and log availability
// never determines its outcome.
type providerLaunchWitness struct {
	Registration string                   `json:"registration"`
	Revision     string                   `json:"revision"`
	Epoch        string                   `json:"epoch"`
	Keep         ownRegistrationKeep      `json:"keep"`
	Program      string                   `json:"program"`
	FileKey      string                   `json:"file_key"`
	Image        string                   `json:"sha256"`
	Runtime      supervision.StartProcess `json:"runtime"`
	Child        supervision.StartProcess `json:"child"`
	BeforeStart  string                   `json:"before_start"`
	AfterStart   string                   `json:"after_start"`
	Released     string                   `json:"released"`
	emitter      logstore.Emitter
}

func providerLaunchFiletime() string { return processFiletime(time.Now()) }

func (s *providerSupervisor) observeSavedProviderStart(proof heldProviderImage) bool {
	source := proof.saved.source
	return source.Proof == identity.ProofUnsigned &&
		!source.MachineCore && source.ImageSHA256 != ""
}

// The existing launch fence holds the registration lock for this read. The
// diagnostic reads the receipt the grouped Keep already committed.
func (s *providerSupervisor) beginHeldProviderStart(proof heldProviderImage) *providerLaunchWitness {
	directory := proof.directory.v3
	key := s.file.RegistrationKey
	row, found := directory.programRecord(key)
	approval := directory.programApprovals[key]
	keep := approval.OwnKeep
	if !found || keep.RequestedRevision == "" || keep.CommittedRevision != proof.saved.revision ||
		keep.Question != approval.Question || !validProgramQuestionID(keep.Question) || approval.KeptGeneration != row.Epoch {
		return nil
	}
	return &providerLaunchWitness{Registration: key, Revision: row.Revision, Epoch: row.Epoch, Keep: keep,
		Program: proof.saved.source.Program, FileKey: proof.saved.source.FileKey, Image: proof.saved.source.ImageSHA256,
		BeforeStart: providerLaunchFiletime()}
}

// The provider and registration locks are released here. The exact image
// remains held until this readback ends and the caller closes its handle.
func (w *providerLaunchWitness) observeChild(ctx context.Context, proof heldProviderImage, child providerChild) bool {
	held, heldOK := proof.image.(*oasetup.HeldApplicationManifest)
	started, childOK := child.(*supervision.Process)
	if !heldOK || !childOK || started.PID() <= 0 || started.StartTime().IsZero() {
		return false
	}
	name, err := registryHeldImageToolsRelative(ctx, held)
	if err != nil || !identity.SamePathName(filepath.Base(name), filepath.Base(proof.saved.source.Program)) || applicationV3HeldKey(held) != proof.saved.source.FileKey {
		return false
	}
	inside, err := started.Contains(started.PID(), started.StartTime())
	if err != nil || !inside || held.Recheck(ctx) != nil {
		return false
	}
	self, err := identity.SelfProcess()
	if err != nil || self.PID <= 0 || self.StartTime.IsZero() {
		return false
	}
	diagnostics := runtimeDiag.Load()
	if diagnostics == nil {
		return false
	}
	// openSavedImage already matched the bytes of this same write-excluding
	// hold to the saved source, by reading them or by the retained
	// verification of this unchanged image (recaptureKeptImage).
	w.Runtime = supervision.StartProcess{PID: self.PID, Created: processFiletime(self.StartTime)}
	w.Child = supervision.StartProcess{PID: started.PID(), Created: processFiletime(started.StartTime())}
	w.AfterStart, w.emitter = providerLaunchFiletime(), diagnostics.emitter
	return true
}

func (w *providerLaunchWitness) recordRelease() {
	w.Released = providerLaunchFiletime()
	raw, err := json.Marshal(w)
	if err != nil {
		return
	}
	const message = "Held provider image through child start"
	// This native record enters the owned store directly. A logging IPC
	// submission always acquires a further peer hop from the receiver.
	chain := logstore.Identity{logstore.Claim(w.emitter.Program), {
		By: "runtime/self-process", Hop: 1, Verified: true, Exe: w.emitter.Program,
		User: w.emitter.Account, PID: w.Runtime.PID, UID: logstore.Unknown, GID: logstore.Unknown,
	}}
	runtimeRecordTo(os.Stderr, logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()),
		Level: logstore.LevelInfo, Msg: message, Identity: chain,
		Attrs: map[string]string{"oa_event": providerLaunchEvent, "provider_start.private": string(raw)}}, message)
}
