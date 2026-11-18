package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"runtime"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// runtimeSetupMilestones recognizes the two records owned by the installed
// native Panel. An isolated operator image does not supply this evidence.
func runtimeSetupMilestones(r *runtimeRights, signed func(context.Context, *identity.Peer, fileid.Handle, string) bool) func(context.Context, *identity.Peer, string) bool {
	if r == nil || len(r.operators) == 0 {
		return nil
	}
	installed := filepath.Join(filepath.Dir(r.self().Program), oasetup.OaProgramFiles([]string{oasetup.OaPanelProgramStem})[0])
	return func(ctx context.Context, peer *identity.Peer, message string) bool {
		if (message != "setup step accepted" && message != "setup step ended") || boxedPeer(peer) {
			return false
		}
		subject, admission := identity.AdmitOwner(peer, listen.Program, r.owner)
		if admission != identity.OwnerAdmitted || !identity.SamePathName(subject.Program, installed) {
			return false
		}
		held, err := openPanelImage(ctx, peer, subject.Program, fileid.RefuseLinks)
		if err != nil {
			return false
		}
		defer held.Close()
		image := held.FileID()
		return currentImage(ctx, image, subject.Program, r.panels.images, r.panels.imagePaths) &&
			!r.panels.excludes(ctx, image) && signed(ctx, peer, held, r.self().Program)
	}
}

// providerLifecycleRecords are the model host's records of a model's load
// and its engine's stop and of a saved chat state's save, restore and
// discard: a few records per load.
var providerLifecycleRecords = map[string]bool{
	"model load":         true,
	"model engine stops": true,
	"prompt cache":       true,
	"prompt cache: discarded a saved chat state": true,
}

// runtimeKeptMilestones recognizes the INFO records the log keeps at every
// keep level: the installed Panel's setup milestones (setup) and the
// lifecycle records of OA's own providers. A provider is OA's own when the
// writing process is the child this runtime started for a declaration with
// product standing and still supervises. The program or message a record
// names decides nothing.
func runtimeKeptMilestones(setup func(context.Context, *identity.Peer, string) bool, providers *runtimeProviders) func(context.Context, *identity.Peer, string) bool {
	if providers == nil {
		return setup
	}
	return func(ctx context.Context, peer *identity.Peer, message string) bool {
		if providerLifecycleRecords[message] {
			return ownProviderProcess(providers.sorted(), providers.shippedProvider, peer)
		}
		return setup != nil && setup(ctx, peer, message)
	}
}

// ownProviderProcess reports whether peer is the process a supervisor in
// supervisors started and still supervises, by program, PID and start time
// as wrap@1 admits its model host, for a local declaration with product
// standing (shipped).
func ownProviderProcess(supervisors []*providerSupervisor, shipped func(providerFile) bool, peer *identity.Peer) bool {
	for _, s := range supervisors {
		d := s.file.Declaration
		if d.remote() || d.host() || s.file.Disabled || !keyWrapAdmits([]*providerSupervisor{s}, peer) {
			continue
		}
		return shipped(s.file)
	}
	return false
}

// runtimeAttributedLogWriter is only for trusted self-generated events. The
// raw provider remains the receiving service's sink and retention consumer.
func runtimeAttributedLogWriter(out logstore.Sink) (logstore.Sink, error) {
	self, _, err := runtimeLogWriters(out)
	return self, err
}

// runtimeCallerLogWriter carries the runtime's successful owned-writer
// construction to inference, which unwraps it before asking for a stamp.
type runtimeCallerLogWriter struct{ logstore.Sink }

func runtimeLogWriters(out logstore.Sink) (self, caller logstore.Sink, err error) {
	provider, ok := out.(*logstore.FileSink)
	if !ok || provider == nil || !provider.ApplicationHistoryAvailable() {
		return out, out, nil
	}
	emitter, err := runtimeLogEmitter()
	if err != nil {
		return nil, nil, err
	}
	self, err = logstore.WithEmitter(provider, emitter)
	if err != nil {
		return nil, nil, err
	}
	return self, runtimeCallerLogWriter{self}, nil
}

func runtimeLogEmitter() (logstore.Emitter, error) {
	image, err := os.Executable()
	if err != nil {
		return logstore.Emitter{}, err
	}
	return programLogEmitter(image)
}

// programLogEmitter is the emitter of a program this runtime runs as or
// launched, under this runtime's account.
func programLogEmitter(image string) (logstore.Emitter, error) {
	principal, err := identity.Self()
	if err != nil {
		return logstore.Emitter{}, err
	}
	account, err := principal.Account()
	if err != nil {
		return logstore.Emitter{}, errors.New("runtime: native self log account unavailable")
	}
	resource, err := logstore.PrepareApplicationResource(image)
	if err != nil {
		return logstore.Emitter{}, err
	}
	return logstore.Emitter{Version: 1, Account: account, Program: resource.Program, Key: resource.CapturedFileKey}, nil
}

// runtimeLogTargets lists the runtime's own program, which emitter names, as
// the one target the person's own log viewer reads through reader@2 Read and
// observer@2 Observe (logging LOG-P11). It is the program the runtime's own
// records name and its services' bindings name as Server.Program. Without it
// the viewer reads no target this way, and the runtime log says why.
func runtimeLogTargets(emitter func() (logstore.Emitter, error), report func(error)) func(context.Context) []logwire.ApplicationLogResource {
	own, err := emitter()
	if err != nil {
		report(fmt.Errorf("runtime log viewer target: %w", err))
		return nil
	}
	targets := []logwire.ApplicationLogResource{own.Resource()}
	return func(context.Context) []logwire.ApplicationLogResource { return targets }
}

// runtimeServingProcess recognizes the serving runtime process: the bound
// peer's process id and creation time equal this process's own. Every other
// process of the runtime's image is an ordinary program for log reads
// (logging LOG-P11 and LOG-P12; ruling 2026-11-27). When this process cannot
// read its own identity, nobody is recognized and the runtime log says why.
func runtimeServingProcess(report func(error)) func(*identity.Peer) bool {
	self, err := identity.SelfProcess()
	if err != nil {
		report(fmt.Errorf("runtime serving process: %w", err))
		return nil
	}
	return logservice.ServingProcess(self)
}

// composeServingLog gives the logging service the serving runtime process
// and its program: the runtime's own records are matched by the serving
// process, and another process of its image reads as an ordinary program
// (logging LOG-P11 and LOG-P12; ruling 2026-11-27).
func composeServingLog(options *host.Options, report func(error)) error {
	program, err := runtimeServingProgram()
	if err != nil {
		return err
	}
	serving := runtimeServingProcess(report)
	options.LogApplicationHistoryPolicy.ServingProgram = program
	options.LogApplicationHistoryPolicy.Serving = serving
	options.LogApplicationHistoryPolicy.SameImage = runtimeSameImage(report)
	options.LogHistoryPolicy = servingHistory(options.LogHistoryPolicy, program, serving)
	return nil
}

// runtimeServingProgram is the runtime's own program, the one whose records
// only the serving process reads as its own. The runtime does not start
// without it: an empty program would leave the file-identity match in place.
func runtimeServingProgram() (string, error) {
	image, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("runtime serving program: %w", err)
	}
	program := identity.NormalizeSubjectProgram(image)
	if program == "" {
		return "", errors.New("runtime serving program: this process's image has no program name")
	}
	return program, nil
}

// errNotServing refuses a whole-history read to a process of the runtime's
// image other than the serving runtime.
var errNotServing = errors.New("runtime: another process of the runtime's image reads the log as an ordinary program")

// servingHistory narrows the reader@1 and observer@1 whole-history policy:
// the installation rule names the runtime's program and its twin image, and
// a process of either image other than the serving runtime holds it only as
// an ordinary program
// (ruling 2026-11-27). Every other caller is decided by history unchanged.
func servingHistory(history func(context.Context, *identity.Peer) error, program string, serving func(*identity.Peer) bool) func(context.Context, *identity.Peer) error {
	if history == nil {
		return nil
	}
	return func(ctx context.Context, peer *identity.Peer) error {
		if peer != nil {
			if path, proof := peer.Path.Get(); proof > identity.ProofNone && runtimeImageOf(ctx, program, path) && (serving == nil || !serving(peer)) {
				return errNotServing
			}
		}
		// The decision names the reading process: a rule the runtime wrote
		// for its own program admits only the serving process
		// (runtime_serving.go).
		return history(withCallerPeer(ctx, peer), peer)
	}
}

// errRuntimeLogSharedGateway refuses the installed shared gateway image as a
// reader of the runtime's records: that image serves every agent host, so a
// rule on it would admit them all.
var errRuntimeLogSharedGateway = fmt.Errorf("%w: the shared gateway image reads as no agent", logservice.ErrRuntimeLogRefused)

// runtimeLogReads decides reading the runtime's records for a peer. A peer the agent
// enrollment admits reads as its enrolled agent, whose kept image key the
// admission matched. Any other peer reads as its own program, and the
// installed shared gateway image is refused. A box is refused.
func runtimeLogReads(directory *applicationDirectory, decide func(context.Context, rwire.Subject) error) func(context.Context, *identity.Peer) error {
	if decide == nil {
		return nil
	}
	return func(ctx context.Context, peer *identity.Peer) error {
		if peer == nil || boxedPeer(peer) {
			return errRuntimeLogBoxed
		}
		subject, err := enforce.SubjectFromPeer(peer)
		if err != nil {
			return errors.Join(logservice.ErrHistoryPolicyUnavailable, err)
		}
		if directory != nil {
			// A peer the enrollment cannot admit reads as its own program.
			admission, admitted, err := directory.captureApplicationAgent(ctx, peer, "")
			if err == nil && admitted {
				subject.Program = admission.Enrollment.Program
				return decide(ctx, subject)
			}
			if directory.agentExcluded == nil {
				return errRuntimeLogSharedGateway
			}
			held, err := fileid.Open(ctx, fileid.Self, subject.Program, fileid.Options{Links: fileid.RefuseLinks})
			if err != nil {
				return errors.Join(logservice.ErrHistoryPolicyUnavailable, err)
			}
			key := held.FileID().Key()
			held.Close()
			excluded, err := directory.agentExcluded(ctx, subject.Program, key)
			if err != nil {
				return errors.Join(logservice.ErrHistoryPolicyUnavailable, err)
			}
			if excluded {
				return errRuntimeLogSharedGateway
			}
		}
		return decide(ctx, subject)
	}
}

// runtimeSameImage recognizes a process of the runtime's own held image:
// the image file this process runs, by file identity and digest. On Linux
// the file identity is the device and inode of /proc/<pid>/exe; when it
// cannot be read, the same root-only path and digest stand for it. The account's own CLI of one
// installation is such a process. When this process cannot read its own
// image, nobody is recognized and the runtime log says why. A peer whose
// verified code signature names the runtime's own signer (runtimeOwnSigner)
// is recognized by that signature.
func runtimeSameImage(report func(error)) func(*identity.Peer) bool {
	signer := runtimeOwnSigner(report)
	key, digest, err := runtimeImage()
	if err != nil {
		report(fmt.Errorf("runtime image: %w", err))
		return nil
	}
	program, err := runtimeServingProgram()
	if err != nil {
		report(fmt.Errorf("runtime image: %w", err))
		return nil
	}
	rootOnly := runtime.GOOS == "linux" && trustedpath.CheckExecutable(program, trustedpath.MachineOwners()) == nil
	ownCDHash := runtimeOwnCDHash(report)
	return func(peer *identity.Peer) bool {
		if peer != nil {
			code, err := peer.Code.AtLeast(identity.ProofBound)
			if err == nil && runtimeSameSigner(code, signer) {
				return true
			}
		}
		if peerCDHash, ok := peer.ImageCDHash(); ok {
			return runtimeSameCDHash(peer, peerCDHash, ownCDHash, program)
		}
		peerDigest, _, ok := peer.ImageDigest()
		if !ok || peerDigest != digest {
			return false
		}
		if peerKey, ok := peer.ImageFileKey(); ok {
			return peerKey == key
		}
		if !rootOnly {
			return false
		}
		path, err := peer.Path.AtLeast(identity.ProofBound)
		return err == nil && identity.SameSubjectProgram(path, program)
	}
}

// runtimeSameCDHash recognizes a macOS peer whose running code carries
// the runtime's own cdhash from the runtime's own program path. own is ""
// where the runtime's own cdhash could not be proven, and then no peer
// matches.
func runtimeSameCDHash(peer *identity.Peer, peerCDHash, own, program string) bool {
	if own == "" || peerCDHash != own {
		return false
	}
	path, err := peer.Path.AtLeast(identity.ProofBound)
	return err == nil && identity.SameSubjectProgram(path, program)
}

// codeSigner is a Developer ID Application signer: its Team ID and
// signing identifier.
type codeSigner struct {
	team, identifier string
}

// runtimeSameSigner reports a verified code signature anchored to Apple
// with the runtime's own Team ID and signing identifier. Other programs of
// the same team match no row. own is zero where the runtime carries no such
// signature, and then no signature matches.
func runtimeSameSigner(code identity.Code, own codeSigner) bool {
	return own.team != "" && own.identifier != "" && code.Trusted && code.TeamAnchored &&
		code.TeamID == own.team && code.Product == own.identifier
}

func runtimeImage() (key, digest string, err error) {
	image, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	f, err := os.Open(image)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	if key, err = fileid.FileKeyOf(f); err != nil {
		return "", "", err
	}
	sum := sha256.New()
	if _, err = io.Copy(sum, f); err != nil {
		return "", "", err
	}
	return key, hex.EncodeToString(sum.Sum(nil)), nil
}

var errRuntimeLogBoxed = fmt.Errorf("%w: a box reads no runtime records", logservice.ErrRuntimeLogRefused)
