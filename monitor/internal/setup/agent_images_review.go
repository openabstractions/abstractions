//go:build windows || darwin || linux

package setup

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

// HoldAgentImageForReview holds the fixed existing candidate for the native
// operator's permission review. It creates no image, changes no file, and
// proves no enrollment, installed bytes, or execution authority. Execution
// requires a fresh HoldEnrolledAgentImage with this exact FileKey after the
// person's answer.
func HoldAgentImageForReview(ctx context.Context, party AgentParty) (*AgentImage, error) {
	root, err := agentReviewRoot(ctx)
	if err != nil {
		return nil, err
	}
	return holdAgentImageForReview(ctx, root, party)
}

// HoldCurrentAgentImageForReview is HoldAgentImageForReview for the person's
// Connect action. A helper whose bytes differ from the installed helper is
// replaced by a fresh copy of that helper when this platform can vouch for
// the installed copy; the old file is kept beside it under a backup name and
// is never returned.
func HoldCurrentAgentImageForReview(ctx context.Context, party AgentParty) (*AgentImage, error) {
	root, err := agentReviewRoot(ctx)
	if err != nil {
		return nil, err
	}
	held, err := holdAgentImageForReview(ctx, root, party)
	if err != nil {
		return nil, err
	}
	source, err := agentHelperSource(ctx, party)
	if err != nil {
		return nil, errors.Join(err, held.Close())
	}
	defer source.Close()
	return currentAgentImageForReview(ctx, root, party, held, source)
}

func agentReviewRoot(ctx context.Context) (string, error) {
	home, err := CurrentHome()
	if err != nil {
		return "", err
	}
	if home.Isolated {
		return "", errors.New("integration review requires the installed runtime")
	}
	if _, err := bootstrap.SelectInstalled(ctx); err != nil {
		return "", err
	}
	return filepath.Join(home.Config, "agent-integrations"), nil
}

func holdAgentImageForReview(ctx context.Context, root string, party AgentParty) (*AgentImage, error) {
	if invalidAgentImageParty(party) {
		return nil, errors.New("unknown integration review target")
	}
	return holdAgentImageNamedForReview(ctx, root, agentImageName(party))
}

func holdAgentImageNamedForReview(ctx context.Context, root, name string) (*AgentImage, error) {
	if err := fileid.SafeName(name); err != nil {
		return nil, err
	}
	if err := privatedir.CheckDir(root); err != nil {
		return nil, err
	}
	directory, err := programfiles.HoldDirectory(root)
	if err != nil {
		return nil, err
	}
	program := filepath.Join(root, name)
	file, key, err := openAgentImage(ctx, program)
	if err != nil {
		return nil, errors.Join(err, directory.Release())
	}
	image := newAgentImage(file, directory, program, key)
	if err := image.Check(ctx); err != nil {
		return nil, errors.Join(err, image.Close())
	}
	return image, nil
}

// lockConnectStage holds party's Connect lock beside its helper until the
// returned release. One Connect at a time stages, publishes or discards a
// copy for party. A file at the stage name while the lock is held was left
// by a Connect that has ended.
func lockConnectStage(ctx context.Context, root string, party AgentParty) (func(), error) {
	return cas.LockContext(ctx, filepath.Join(root, agentImageName(party)+".connect"), false)
}

// stageConnectCopy copies the installed gateway beside party's helper under
// the Connect stage name for the installed bytes. A file an interrupted
// Connect left at that name is removed first. The caller holds
// lockConnectStage from this call until the copy is published or
// discarded. The copy must hold the
// installed bytes. discard removes the stage while its name still names this
// copy; every failure here has already called it.
func stageConnectCopy(ctx context.Context, root string, party AgentParty, source *AgentImage, installed agentImagePin) (path string, pin agentImagePin, discard func(), err error) {
	name := agentImageName(party) + ".connect-" + hex.EncodeToString(installed.Hash[:8]) + ".tmp"
	links := fileid.Options{Links: fileid.RefuseLinks}
	if left, err := fileid.Resolve(ctx, fileid.Self, filepath.Join(root, name), links); err == nil && !left.IsDir() {
		if err := deleteAgentImagePinned(ctx, filepath.Join(root, name), left); err != nil {
			slog.Warn("earlier {app} Connect copy kept: {cause}", "component", "setup", "app", party, "cause", err)
		}
	}
	staged, err := copyAgentImageNamed(ctx, source.Program(), root, party, name)
	if err != nil {
		return "", pin, nil, err
	}
	path = staged.Program()
	id, idErr := fileid.Resolve(ctx, fileid.Self, path, links)
	pin, pinErr := pinAgentImage(ctx, staged)
	closeErr := staged.Close()
	discard = func() {
		if idErr != nil || id.Key() != staged.FileKey() {
			slog.Warn("{app} Connect copy kept: its name no longer names it", "component", "setup", "app", party)
			return
		}
		if err := deleteAgentImagePinned(context.WithoutCancel(ctx), path, id); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("{app} Connect copy kept: {cause}", "component", "setup", "app", party, "cause", err)
		}
	}
	if err := errors.Join(idErr, pinErr, closeErr); err != nil {
		discard()
		return "", pin, nil, err
	}
	if pin.Hash != installed.Hash || pin.Bytes != installed.Bytes {
		discard()
		return "", pin, nil, AgentStop(ErrAgentStopChanged, errors.New("installed integration component changed during copy"))
	}
	return path, pin, discard, nil
}
