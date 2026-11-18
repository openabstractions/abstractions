//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"unsafe"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// This is the installer-owned McpGatewayFiles component location, relative to
// InstallLocation. The layout consistency test binds it to the packaging owner.
const applicationSharedGatewayComponent = "tools/openabstractions-mcp.exe"

// verifyAgentPublisher is the publisher check of a held agent image; tests
// replace it.
var verifyAgentPublisher = identity.VerifyHeldFileSigner

// verifyAgentSignerIgnoringRevocation reads the signer of a held agent
// image with revocation faults ignored; tests replace it.
var verifyAgentSignerIgnoringRevocation = identity.VerifyHeldFileSignerIgnoringRevocation

// verifyAgentCachedRevocation is the publisher check of a held agent image
// with revocation read from the machine's cache; tests replace it.
var verifyAgentCachedRevocation = identity.VerifyHeldFileSignerCachedRevocation

// statusRevoked is Code.Status for a signer whose certificate is revoked.
const statusRevoked = "signed by a revoked certificate"

// agentPublisherVerdict verifies the held image f's publisher, with
// revocation when revocation is set. Revocation is read from the machine's
// URL cache only, so it costs no network wait. When no revocation answer is
// cached, the verdict is the signature's own and unknown is true: the helper
// stays connected on a PC without a network, and the background check
// fetches its signer's answer. A signer that answer found revoked is judged
// as unsigned, as is one the cache knows as revoked.
func agentPublisherVerdict(f *os.File, program, fileKey string, revocation bool, onRevoked func()) (code identity.Code, proof identity.Proof, publisherKey string, unknown bool, err error) {
	if !revocation {
		code, proof, keys, err := verifyAgentPublisher(f, nil)
		return code, proof, keys.Publisher, false, err
	}
	code, proof, keys, uncached, err := verifyAgentCachedRevocation(f)
	if err != nil || !uncached || !code.Trusted {
		return code, proof, keys.Publisher, false, err
	}
	switch signerRevocationChecks.state(keys) {
	case revocationRevoked:
		return identity.Code{Status: statusRevoked}, identity.ProofInvalid, "", false, nil
	case revocationUnknown:
		if signerRevocationChecks.unknown(program, fileKey, keys, onRevoked) {
			slog.Info("agent enrollment: revocation of a helper's signer is not cached; its signature decides and it is checked in the background", "program", program)
		}
	}
	return code, proof, keys.Publisher, true, nil
}

// fetchSignerRevocation reads program's revocation online, through a hold
// whose file key must equal fileKey.
func fetchSignerRevocation(ctx context.Context, program, fileKey string) (revocationAnswer, error) {
	held, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return revocationAnswer{}, err
	}
	defer held.Close()
	if held.FileID().Key() != fileKey {
		return revocationAnswer{}, errors.New("identity: the image changed before its revocation was fetched")
	}
	keys, state, err := fetchHeldRevocation(held.File())
	if err != nil {
		return revocationAnswer{}, err
	}
	switch state {
	case identity.RevocationGood:
		return revocationAnswer{keys: keys, state: revocationGood}, nil
	case identity.RevocationRevoked:
		return revocationAnswer{keys: keys, state: revocationRevoked}, nil
	}
	return revocationAnswer{keys: keys}, nil
}

// unreadRevocationSigner reads the signer of the held image f when code says
// its revocation could not be answered. The signature is verified again
// with revocation faults ignored, also where the machine's policy forces a
// revocation check, and subject is the signer it names; it is empty when
// that verification does not accept the signature.
func unreadRevocationSigner(f *os.File, code identity.Code) (subject string, revocation bool) {
	if code.Status != identity.StatusRevocationUnknown {
		return "", false
	}
	signer, proof, _, err := verifyAgentSignerIgnoringRevocation(f)
	if err != nil || !signer.Trusted || proof != identity.ProofBound {
		return "", true
	}
	return signer.Subject, true
}

// fetchHeldRevocation is the online revocation read of a held image, which
// names the signer by its leaf's keys for a revoked answer too; tests
// replace it.
var fetchHeldRevocation = identity.FetchHeldFileRevocation

func readApplicationAgentImage(ctx context.Context, program, binding string) (applicationAgentImage, error) {
	admitted, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return applicationAgentImage{}, err
	}
	defer admitted.Close()
	if admitted.FileID().IsDir() || admitted.FileID().Links() != 1 {
		return applicationAgentImage{}, errors.New("agent enrollment: ordinary native image required")
	}
	program = admitted.FileID().Path()
	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		return applicationAgentImage{}, err
	}
	fd, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return applicationAgentImage{}, err
	}
	f := os.NewFile(uintptr(fd), program)
	defer f.Close()
	key, err := fileid.FileKeyOf(f)
	if err != nil || key != admitted.FileID().Key() {
		return applicationAgentImage{}, errors.Join(errors.New("agent enrollment: image changed"), err)
	}
	// The strict hold closes with the deferred Close above.
	ownedShared := false
	if shared := oasetup.ShareHeldImageDeletion(f, program, key); shared != nil {
		f, ownedShared = shared, true
		defer f.Close()
	}
	// Agent subjects follow RIGHTS-A3/A5 program/file identity. Signing is
	// publisher provenance and existing shared-interpreter evidence here;
	// it creates no content-version subject or new signature requirement.
	stat, err := f.Stat()
	if err != nil {
		return applicationAgentImage{}, err
	}
	before, beforeErr := oasetup.ReadApplicationNamedResource(f, stat.Size(), agentReleaseResourceName)
	// Standing maintenance reads revocation for a released helper. Legacy
	// images retain the ordinary enrollment verification policy.
	code, proof, publisherKey, revocationUnknown, verifyErr := agentPublisherVerdict(f, program, key, beforeErr == nil, nil)
	if verifyErr != nil {
		return applicationAgentImage{}, verifyErr
	}
	code, proof = oasetup.PublisherVerdict(code, proof)
	if identity.ScriptHostProgram(program, code) {
		return applicationAgentImage{}, errors.New("agent enrollment: shared interpreter is not an agent subject")
	}
	named, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return applicationAgentImage{}, err
	}
	defer named.Close()
	if named.FileID().Key() != key {
		return applicationAgentImage{}, errors.New("agent enrollment: image replaced")
	}
	// The verification handle still excludes writers and replacement.
	h := sha256.New()
	if n, err := io.Copy(h, io.NewSectionReader(f, 0, stat.Size())); err != nil || n != stat.Size() {
		return applicationAgentImage{}, errors.New("agent enrollment: incomplete image")
	}
	unreadSubject, revocationNotRead := unreadRevocationSigner(f, code)
	image := applicationAgentImage{revocationNotRead: revocationNotRead, unreadSubject: unreadSubject, revocationUnknown: revocationUnknown, publisherNotRead: !code.Trusted && oasetup.VerdictNotRead(code), Hash: hex.EncodeToString(h.Sum(nil)), imageSize: stat.Size(), Program: identity.NormalizeSubjectProgram(program), Key: key, Binding: binding, Proof: proof, Publisher: asks.Publisher{Subject: code.Subject, Trusted: code.Trusted, Description: code.Description, OriginalName: code.OriginalName}}
	// The protected-name trust is read through this same hold, which still
	// excludes writers, from the signature and bytes verified above.
	held := &oasetup.HeldApplicationManifest{File: f, OwnedShared: ownedShared, Program: program, Key: key, Code: code, Proof: proof, PublisherKey: publisherKey, ImageSHA256: image.Hash, ImageSize: stat.Size()}
	held.Signed = oasetup.HeldSigned(held)
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &held.Stamp); err != nil {
		return applicationAgentImage{}, err
	}
	image.heldTrust, image.trustRead = protectedNameTrust(ctx, held), true
	if beforeErr == nil && code.Trusted && proof == identity.ProofBound && !code.Catalog && publisherKey != "" {
		after, readErr := oasetup.ReadApplicationNamedResource(f, stat.Size(), agentReleaseResourceName)
		if readErr == nil && bytes.Equal(before, after) {
			document, snapshot, parseErr := agentReleaseSnapshot(after)
			pin, pinErr := updateImage(ctx, program)
			if parseErr == nil && pinErr == nil && pin.Key == key {
				image.Release = &agentNativeRelease{Component: document.Component, PublisherKey: publisherKey, Channel: document.Channel, Release: document.Release, Declaration: snapshot, ImageKey: key, ImageHash: pin.Hash, ImageBytes: pin.Bytes, Authenticated: true}
			}
		}
	}
	return image, ctx.Err()
}

// applicationAgentBasicInfo is FILE_BASIC_INFO, which x/sys/windows does not
// declare.
type applicationAgentBasicInfo struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	FileAttributes                                          uint32
	_                                                       uint32
}

// readApplicationAgentStamp opens program's final name itself, without
// following a link there and without reading data, and lets other openers
// read, write, rename and delete it meanwhile.
func readApplicationAgentStamp(program string) (applicationAgentStamp, error) {
	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		return applicationAgentStamp{}, err
	}
	fd, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return applicationAgentStamp{}, err
	}
	f := os.NewFile(uintptr(fd), program)
	defer f.Close()
	key, err := fileid.FileKeyOf(f)
	if err != nil {
		return applicationAgentStamp{}, err
	}
	var info windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(fd, &info); err != nil {
		return applicationAgentStamp{}, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return applicationAgentStamp{}, errors.New("agent enrollment: ordinary native image required")
	}
	var basic applicationAgentBasicInfo
	if err = windows.GetFileInformationByHandleEx(fd, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return applicationAgentStamp{}, err
	}
	return applicationAgentStamp{Key: key, Links: uint64(info.NumberOfLinks), Size: int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow), Written: info.LastWriteTime.Nanoseconds(), Changed: basic.ChangeTime, Journal: applicationAgentUSN(fd)}, nil
}

// applicationAgentUSN is the update sequence number of the file's last change
// in its volume's change journal. Every write moves it, including one whose
// writer suppresses or restores the file's times. A volume without a change
// journal reads 0, and the stamp's other fields remain.
func applicationAgentUSN(fd windows.Handle) int64 {
	usn, err := fileid.FileUSN(fd)
	if err != nil {
		return 0
	}
	return int64(usn)
}

// No caller spelling chooses the shared gateway. Selection reads the actual MSI
// installation, proves it is this runtime, then resolves its declared component.
func applicationAgentGatewayExclusion(ctx context.Context, program, key string) (bool, error) {
	g, err := installedApplicationAgentGateway(ctx)
	if err != nil || g == nil {
		return false, err
	}
	defer g.Close()
	return key == g.FileID().Key(), ctx.Err()
}

func installedApplicationAgentSource(ctx context.Context) (agentUpdateImage, error) {
	g, err := installedApplicationAgentGateway(ctx)
	if err != nil {
		return agentUpdateImage{}, err
	}
	if g == nil {
		return agentUpdateImage{}, errors.New("installed agent component absent")
	}
	defer g.Close()
	pin, err := updateImage(ctx, g.FileID().Path())
	if err != nil || pin.Key != g.FileID().Key() {
		return agentUpdateImage{}, errors.Join(errors.New("installed agent source changed"), err)
	}
	return pin, nil
}

func installedApplicationAgentGateway(ctx context.Context) (*fileid.Handle, error) {
	selected, err := bootstrap.SelectInstalled(ctx)
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	held, err := fileid.Open(ctx, fileid.Self, self, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	defer held.Close()
	expected, err := fileid.Open(ctx, fileid.Self, selected.Server.Program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	defer expected.Close()
	if !held.FileID().Equal(expected.FileID()) {
		return nil, errors.New("agent enrollment: installed runtime does not name this runtime")
	}
	return openSharedGatewayBeside(ctx, expected.FileID().Path())
}

// installedSharedGatewayKey reads the installed shared gateway image's file
// key through the MSI installation's registration, whichever runtime asks.
// found is false only when no runtime is installed or the optional gateway
// component is absent.
func installedSharedGatewayKey(ctx context.Context) (string, bool, error) {
	selected, err := bootstrap.SelectInstalled(ctx)
	if installedRuntimeAbsent(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	expected, err := fileid.Open(ctx, fileid.Self, selected.Server.Program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return "", false, err
	}
	defer expected.Close()
	g, err := openSharedGatewayBeside(ctx, expected.FileID().Path())
	if err != nil || g == nil {
		return "", false, err
	}
	defer g.Close()
	return g.FileID().Key(), true, ctx.Err()
}

// openSharedGatewayBeside opens the shared gateway component of the
// installation whose runtime is runtimePath; nil when the component is absent.
func openSharedGatewayBeside(ctx context.Context, runtimePath string) (*fileid.Handle, error) {
	gateway := filepath.Join(filepath.Dir(filepath.Dir(runtimePath)), filepath.FromSlash(applicationSharedGatewayComponent))
	g, err := fileid.Open(ctx, fileid.Self, gateway, fileid.Options{Links: fileid.RefuseLinks})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} // Known absent optional MSI feature.
	if err != nil {
		return nil, err
	}
	if g.FileID().IsDir() || g.FileID().Links() != 1 {
		return nil, errors.Join(errors.New("agent enrollment: shared gateway component is ambiguous"), g.Close())
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, g.Close())
	}
	return &g, nil
}

// The p-1 ruling (2026-12-05) requires the bytes check on macOS and Linux.
// Windows enrollment records no bytes.
const applicationAgentBytesChecked = false
