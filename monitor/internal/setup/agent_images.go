//go:build windows || darwin || linux

package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// AgentParty selects an integration image. It conveys no enrollment or rights.
type AgentParty string

// AgentImage retains a newly created integration image for this Setup lifetime.
// Close releases the hold; it leaves the image for the enrolled application.
// Existing files require their owning registration/update flow and are refused
// here, even if their bytes happen to match the installed gateway.
type AgentImage struct {
	*nativecli.Image
	file     *os.File
	previous AgentEnrollmentCapture
}

func newAgentImage(file *os.File, directory *programfiles.Hold, program, key string) *AgentImage {
	return &AgentImage{Image: nativecli.AdoptImage(file, directory, program, key), file: file}
}

func (a *AgentImage) PreviousEnrollment() AgentEnrollmentCapture { return a.previous }

// agentHelperSource holds the helper party's integration installer placed:
// the bytes every per-account helper copy is made from and updated to. It
// creates no image and starts no process; without an installed helper its
// error wraps ErrNoInstalledAgentImage.
func agentHelperSource(ctx context.Context, party AgentParty) (*AgentImage, error) {
	return HoldInstalledAgentImage(ctx, party)
}

// invalidAgentImageParty reports a party whose integration catalogue entry
// names no helper image on this platform.
func invalidAgentImageParty(party AgentParty) bool {
	return integrations.HelperOf(string(party)) == ""
}

// installedOrCopiedAgentImage holds the helper an administrator installed.
// Without one, Windows answers the missing helper and writes no per-account
// copy; macOS and Linux return neither image nor error, and the caller copies.
func installedOrCopiedAgentImage(ctx context.Context, goos string, party AgentParty) (*AgentImage, error) {
	installed, err := holdInstalledAgentImage(ctx, party)
	if err == nil {
		return installed, nil
	}
	if !errors.Is(err, ErrNoInstalledAgentImage) || goos == "windows" {
		return nil, err
	}
	return nil, nil
}

// holdInstalledAgentImage is HoldInstalledAgentImage; a test stands in for it.
var holdInstalledAgentImage = HoldInstalledAgentImage

// PrepareAgentImage copies only the helper party's integration installed. It
// performs no registration, vendor command, runtime activation or enrollment.
func PrepareAgentImage(ctx context.Context, party AgentParty) (*AgentImage, error) {
	if invalidAgentImageParty(party) {
		return nil, errors.New("unknown agent integration")
	}
	home, err := CurrentHome()
	if err != nil {
		return nil, err
	}
	if home.Isolated {
		return nil, errors.New("agent integration requires the installed runtime")
	}
	if installed, err := installedOrCopiedAgentImage(ctx, runtime.GOOS, party); installed != nil || err != nil {
		return installed, err
	}
	source, err := agentHelperSource(ctx, party)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	root := filepath.Join(home.Config, "agent-integrations")
	if err := privatedir.Ensure(root); err != nil {
		return nil, err
	}
	return copyAgentImage(ctx, source.Program(), root, party)
}

// copyAgentImage is the TEMP-fixture seam. Production supplies the installed
// component and the private Setup directory above; callers cannot select them.
func copyAgentImage(ctx context.Context, source, root string, party AgentParty) (*AgentImage, error) {
	return copyAgentImageNamed(ctx, source, root, party, agentImageName(party))
}
func copyAgentImageNamed(ctx context.Context, source, root string, party AgentParty, name string) (*AgentImage, error) {
	if invalidAgentImageParty(party) {
		return nil, errors.New("unknown agent integration")
	}
	directory, err := programfiles.HoldDirectory(root)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*AgentImage, error) { return nil, errors.Join(err, directory.Release()) }
	input, inputKey, err := openAgentImage(ctx, source)
	if err != nil {
		return fail(err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 256<<20 {
		return fail(errors.New("installed integration component is not a bounded regular image"))
	}
	admitted, err := fileid.Open(ctx, fileid.Self, source, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return fail(err)
	}
	sourceID := admitted.FileID()
	admitted.Close()
	if inputKey != sourceID.Key() {
		return fail(AgentStop(ErrAgentStopChanged, errors.New("installed integration component changed")))
	}
	if sourceID.IsDir() || sourceID.Links() != 1 {
		return fail(errors.New("installed integration component has multiple names"))
	}
	parent, err := fileid.Open(ctx, fileid.Self, root, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return fail(err)
	}
	defer parent.Close()
	output, err := fileid.CreateExclusive(parent, name)
	if err != nil {
		return fail(fmt.Errorf("agent integration target exists or cannot be created; update/restart review required: %w", err))
	}
	outputID := output.FileID()
	path, key := outputID.Path(), outputID.Key()
	// An unfinished copy is removed while its name still names it.
	discard := func(err error) (*AgentImage, error) {
		if removeErr := deleteAgentImagePinned(context.WithoutCancel(ctx), path, outputID); removeErr != nil {
			slog.Warn("unfinished {app} integration copy kept: {cause}", "component", "setup", "app", party, "cause", removeErr)
		}
		return fail(err)
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(output.File(), hash), &agentImageReader{ctx: ctx, reader: input})
	modeErr := agentImageMode(output.File())
	syncErr := output.File().Sync()
	closeErr := output.Close()
	if err := errors.Join(copyErr, modeErr, syncErr, closeErr); err != nil {
		return discard(err)
	}
	held, actualKey, err := openAgentImage(ctx, path)
	if err != nil {
		return discard(err)
	}
	bad := func(err error) (*AgentImage, error) { return discard(errors.Join(err, held.Close())) }
	if actualKey != key || key == sourceID.Key() {
		return bad(AgentStop(ErrAgentStopChanged, errors.New("agent integration image identity changed")))
	}
	actual := sha256.New()
	if _, err := io.Copy(actual, &agentImageReader{ctx: ctx, reader: held}); err != nil {
		return bad(err)
	}
	if string(actual.Sum(nil)) != string(hash.Sum(nil)) {
		return bad(AgentStop(ErrAgentStopCheck, errors.New("agent integration image bytes changed")))
	}
	result := newAgentImage(held, directory, path, key)
	if err := result.Check(ctx); err != nil {
		return bad(err)
	}
	copyAgentSignature(source, path)
	writeAgentManifest(source, root, party)
	return result, nil
}

// agentBesideFiles are the files a Linux helper carries beside its image,
// each with its bound: its detached signature, which the installed gateway
// carries, and its application manifest and Panel manifest with their own
// signatures, which the package places beside the gateway under the helper's
// name.
var agentBesideFiles = []struct {
	leaf     string
	limit    int64
	document bool
}{
	{identity.DetachedSignatureSuffix, identity.MaxDetachedSignatureBytes, false},
	{".OA_APPLICATION_MANIFEST.json", manifest.MaxApplicationManifestBytes, true},
	{".OA_APPLICATION_MANIFEST.json" + identity.DetachedSignatureSuffix, identity.MaxDetachedSignatureBytes, true},
	{".OA_PANEL_MANIFEST.json", manifest.MaxPanelManifestBytes, true},
	{".OA_PANEL_MANIFEST.json" + identity.DetachedSignatureSuffix, identity.MaxDetachedSignatureBytes, true},
}

// copyAgentSignature puts the installed gateway's detached signature,
// <source>.p7s, and the helper's documents, <gateway folder>/<helper
// name>.OA_*_MANIFEST.json with their signatures, beside the copy at path,
// so the copy keeps the helper's signed standing and declarations on Linux.
// A file the package lacks is removed beside the copy. A failed copy leaves
// that file missing, with one log line.
func copyAgentSignature(source, path string) {
	named := filepath.Join(filepath.Dir(source), filepath.Base(path))
	for _, f := range agentBesideFiles {
		from := source + f.leaf
		if f.document {
			from = named + f.leaf
		}
		raw, err := cas.ReadLimit(from, f.limit)
		if raw == nil && err == nil || errors.Is(err, os.ErrNotExist) {
			if err := os.Remove(path + f.leaf); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("the helper copy {path} keeps a stale {leaf}: {cause}", "component", "setup", "path", path, "leaf", f.leaf, "cause", err)
			}
			continue
		}
		if err == nil {
			err = cas.ReplaceLimit(path+f.leaf, f.limit, raw)
		}
		if err != nil {
			slog.Warn("the helper copy {path} has no {leaf} beside it: {cause}", "component", "setup", "path", path, "leaf", f.leaf, "cause", err)
		}
	}
}

// writeAgentManifest puts the manifest that the integration's package placed
// beside the installed helper at source beside the helper copy in root. The
// helper reads its label from it; the label grants nothing. A manifest that
// does not read, or a failed write, leaves the prior manifest, or none, with
// one log line.
func writeAgentManifest(source, root string, party AgentParty) {
	base := integrations.HelperOf(string(party))
	if base == "" {
		slog.Info("{app} is not in the integration catalogue", "component", "setup", "app", party)
		return
	}
	raw, err := integrations.InstalledManifest(source)
	if err != nil {
		slog.Warn("{app} has no readable manifest beside its installed helper: {cause}", "component", "setup", "app", party, "cause", err)
		return
	}
	target := filepath.Join(root, integrations.ManifestFile(base))
	if current, err := cas.ReadLimit(target, agentManifestLimit); err == nil && bytes.Equal(current, raw) {
		return
	}
	// cas stages a fresh file and renames it over the name, following no link.
	if err := cas.ReplaceLimit(target, agentManifestLimit, raw); err != nil {
		slog.Warn("{app} manifest not written: {cause}", "component", "setup", "app", party, "cause", err)
	}
}

// agentManifestLimit bounds a helper manifest, as the helper's read does.
const agentManifestLimit = 64 << 10

type agentImageReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *agentImageReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
