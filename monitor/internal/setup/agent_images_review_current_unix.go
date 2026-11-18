//go:build darwin || linux

package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// currentAgentImageForReview returns held when its bytes equal the installed
// gateway. Otherwise it replaces the helper with a fresh copy of the installed
// gateway and keeps the old file beside it under a ".oa-helper-old-" name.
//
// The copy needs no signature check here, also when this user can write the
// installed gateway's folder, as on Mac. The runtime admits a helper only when
// its bytes match that same installed gateway. Anyone able to change the
// installed gateway already decides what the runtime admits, and copying it
// gives them nothing more.
//
// The target name always names a whole helper: the old file gains the backup
// name before the copy is renamed over the target. A copy that is not
// published is removed, and the old bytes are never returned.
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
	oldInfo, err := held.file.Stat()
	if err != nil {
		return nil, errors.Join(err, held.Close())
	}
	if err := held.Close(); err != nil {
		return nil, err
	}
	unlock, err := lockConnectStage(ctx, root, party)
	if err != nil {
		return nil, err
	}
	defer unlock()
	staged, _, discard, err := stageConnectCopy(ctx, root, party, source, installed)
	if err != nil {
		return nil, err
	}
	backup, err := linkAgentImageBackup(root, target, oldInfo)
	if err != nil {
		discard()
		return nil, err
	}
	if err := os.Rename(staged, target); err != nil {
		discard()
		return nil, errors.Join(fmt.Errorf("integration image not replaced: %w", err), removeSameFile(backup, oldInfo))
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

// linkAgentImageBackup gives the file at target, which must still be old, a
// second name ".oa-helper-old-<digits>" beside it. A link never replaces an
// existing name.
func linkAgentImageBackup(root, target string, old os.FileInfo) (string, error) {
	if info, err := os.Lstat(target); err != nil || !os.SameFile(info, old) {
		return "", errors.Join(err, AgentStop(ErrAgentStopChanged, errors.New("integration image changed before replacement")))
	}
	reservation, err := os.CreateTemp(root, ".oa-helper-old-*")
	if err != nil {
		return "", err
	}
	backup := reservation.Name()
	if err := errors.Join(reservation.Close(), os.Remove(backup)); err != nil {
		return "", err
	}
	if err := os.Link(target, backup); err != nil {
		return "", err
	}
	if info, err := os.Lstat(backup); err != nil || !os.SameFile(info, old) {
		return "", errors.Join(err, AgentStop(ErrAgentStopChanged, errors.New("integration image changed during replacement")))
	}
	return backup, nil
}

// removeSameFile removes the name path only while it still names want.
func removeSameFile(path string, want os.FileInfo) error {
	if want == nil {
		return nil
	}
	if info, err := os.Lstat(path); err != nil || !os.SameFile(info, want) {
		return nil
	}
	return os.Remove(path)
}
