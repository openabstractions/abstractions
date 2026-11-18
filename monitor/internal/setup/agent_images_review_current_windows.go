package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// agentImageSigner reads the trusted Authenticode publisher of the file held
// open; ok is false for a file without a trusted signature. Tests stand in
// for it.
var agentImageSigner = func(held *os.File) (subject string, ok bool) {
	code, _, err := identity.VerifyHeldFile(held, nil)
	if err != nil {
		return "", false
	}
	publisher := asks.CodePublisher(code)
	return publisher.Subject, publisher.Trusted && publisher.Subject != ""
}

// sameSignerAsSelf requires held to carry this program's trusted publisher.
func sameSignerAsSelf(held *os.File) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	self, err := os.Open(program)
	if err != nil {
		return err
	}
	want, ok := agentImageSigner(self)
	if err := self.Close(); err != nil {
		return err
	}
	if !ok {
		return errors.New("this program has no trusted signature")
	}
	if _, err := held.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if got, ok := agentImageSigner(held); !ok || got != want {
		return AgentStop(ErrAgentStopCheck, errors.New("installed integration component does not carry the installed publisher's signature"))
	}
	return nil
}

// holdSignedAgentStage opens the stage at path with read access shared for
// reading and deletion only. While it is open no handle can write its bytes,
// and the replacement can still rename it. The open checks the pinned object
// and bytes, and the signature is read through the same handle.
func holdSignedAgentStage(ctx context.Context, path string, pin agentImagePin) (*os.File, error) {
	parent, err := fileid.Open(ctx, fileid.Self, filepath.Dir(path), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	held, err := openPinnedFile(ctx, parent, filepath.Base(path), pin, windows.GENERIC_READ|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE)
	if closeErr := parent.Close(); err != nil || closeErr != nil {
		if held != nil {
			closeErr = errors.Join(closeErr, held.Close())
		}
		return nil, errors.Join(err, closeErr)
	}
	if err := sameSignerAsSelf(held); err != nil {
		return nil, errors.Join(err, held.Close())
	}
	return held, nil
}

// currentAgentImageForReview returns held when its bytes equal the installed
// gateway. Otherwise it stages a fresh copy of the installed gateway, holds
// that copy against writes, checks its signature through the held handle,
// and replaces the helper with it while still holding it. The old file stays
// beside it under a backup name and is never returned. A copy that is not
// published is removed.
func currentAgentImageForReview(ctx context.Context, root string, party AgentParty, held, source *AgentImage) (*AgentImage, error) {
	oldPin, err := pinAgentImage(ctx, held)
	if err != nil {
		return nil, errors.Join(err, held.Close())
	}
	installed, err := pinAgentImage(ctx, source)
	if err != nil {
		return nil, errors.Join(err, held.Close())
	}
	if oldPin.Hash == installed.Hash && oldPin.Bytes == installed.Bytes {
		return held, nil
	}
	target := held.Program()
	if err := held.Close(); err != nil {
		return nil, err
	}
	unlock, err := lockConnectStage(ctx, root, party)
	if err != nil {
		return nil, err
	}
	defer unlock()
	staged, stagedPin, discard, err := stageConnectCopy(ctx, root, party, source, installed)
	if err != nil {
		return nil, err
	}
	signed, err := holdSignedAgentStage(ctx, staged, stagedPin)
	if err != nil {
		discard()
		return nil, err
	}
	result, err := replaceAgentImage(ctx, target, oldPin, staged, stagedPin, nil)
	err = errors.Join(err, signed.Close())
	if !result.Published {
		discard()
	}
	if err != nil {
		if result.Backup != "" {
			return nil, fmt.Errorf("previous integration image retained at %s: %w", result.Backup, err)
		}
		return nil, err
	}
	current, err := holdAgentImageForReview(ctx, root, party)
	if err != nil {
		return nil, err
	}
	if err := sameInstalledAgentImage(ctx, current, source); err != nil {
		return nil, errors.Join(err, current.Close())
	}
	return current, nil
}
