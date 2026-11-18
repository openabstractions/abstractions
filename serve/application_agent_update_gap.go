package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"path/filepath"
	"sync"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// agentReplacementGap is what a member's missing program means for its
// update.
type agentReplacementGap int

const (
	// agentGapGone: the program and its staged copy are both gone or
	// unproven; the member counts as having no image.
	agentGapGone agentReplacementGap = iota
	// agentGapWait: the staged copy still holds the staged bytes; the update
	// waits.
	agentGapWait
	// agentGapSettled: an interrupted replacement was finished; the program
	// holds an image again and is read anew.
	agentGapSettled
)

// settleAgentReplacementGap answers for a member whose program is missing.
// The helper publisher moves the old image to m.Backup and then the staged
// copy onto the program name; a stop between the two leaves the name empty.
// Only commit calls it. Holding the publisher's batch lock, it finishes that
// replacement when the staged copy holds m.Staged's bytes and either the
// backup holds m.Old's bytes or the person answered the update; it puts the
// backup back when the staged copy is gone and the backup holds m.Old's
// bytes. The member counts as gone only when neither file can hold its
// image: each is missing, no image, or other bytes. A file that cannot be
// read now, or a staged copy kept without a backup of an unanswered update,
// makes the member wait.
func settleAgentReplacementGap(ctx context.Context, id string, m agentUpdateCapture, program string, answered bool) agentReplacementGap {
	if !agentGapInPlace(m, program) {
		return agentGapGone
	}
	release, ok := lockAgentReplacement(id, m, program)
	if !ok {
		return agentGapWait
	}
	defer release()
	if _, err := updateImage(ctx, program); !errors.Is(err, fs.ErrNotExist) {
		return agentGapSettled
	}
	staged, stagedErr := agentGapCopy(ctx, m.Staged, m.Staged.Program)
	backup, backupErr := agentGapCopy(ctx, m.Old, m.Backup)
	if stagedErr != nil || backupErr != nil {
		logAgentUpdateWait("applications: connection update %s: %s waits: its kept images could not be read now (%v)", id, m.Application, errors.Join(stagedErr, backupErr))
		return agentGapWait
	}
	switch {
	case staged && (backup || answered):
		if err := renameAgentImageNoReplace(m.Staged.Program, program); err != nil {
			logAgentUpdateWait("applications: connection update %s: %s waits: its staged image could not be placed (%v)", id, m.Application, err)
			return agentGapWait
		}
		log.Printf("applications: connection update %s: %s: finished an interrupted replacement with its staged image", id, m.Application)
		return agentGapSettled
	case staged:
		logAgentUpdateWait("applications: connection update %s: %s waits: its program %s is missing while its staged image is kept", id, m.Application, program)
		return agentGapWait
	case backup:
		if !putAgentBackupBack(id, m, program) {
			return agentGapWait
		}
		return agentGapSettled
	}
	return agentGapGone
}

// agentGapCopy reports whether file holds exactly want. A missing file, a
// file that is no image and an image with other bytes answer false; any
// other read error is returned.
func agentGapCopy(ctx context.Context, want agentUpdateImage, file string) (bool, error) {
	now, err := updateImage(ctx, file)
	if agentUpdateNotThisImage(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sameUpdateImage(want, now), nil
}

// agentGapInPlace reports whether m's backup and staged copy sit beside
// program, where the helper publisher places them.
func agentGapInPlace(m agentUpdateCapture, program string) bool {
	if m.Backup == "" || program == "" {
		return false
	}
	root := filepath.Dir(program)
	return filepath.Dir(m.Backup) == root && filepath.Dir(m.Staged.Program) == root
}

// lockAgentReplacement takes the publisher's batch lock and program's lock
// without waiting. The publisher may be the caller of this commit; a held
// lock answers that the update waits.
func lockAgentReplacement(id string, m agentUpdateCapture, program string) (func(), bool) {
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, lock := range []string{filepath.Join(filepath.Dir(program), ".oa-agent-update-batch"), program} {
		r, acquired, err := cas.TryLock(lock, false)
		if err != nil || !acquired {
			release()
			logAgentUpdateWait("applications: connection update %s: %s waits: its helper replacement is in progress (%v)", id, m.Application, err)
			return nil, false
		}
		releases = append(releases, r)
	}
	return release, true
}

// putAgentBackupBack moves m's backup onto the empty program name without
// replacing anything there and reports whether it did. The caller holds
// lockAgentReplacement.
func putAgentBackupBack(id string, m agentUpdateCapture, program string) bool {
	if err := renameAgentImageNoReplace(m.Backup, program); err != nil {
		logAgentUpdateWait("applications: connection update %s: %s waits: its previous image could not be put back (%v)", id, m.Application, err)
		return false
	}
	log.Printf("applications: connection update %s: %s: put its previous image back after an interrupted replacement", id, m.Application)
	return true
}

// restoreAgentGapBeforeRetire puts m's backup back on program when program
// is missing and the backup holds m.Old's bytes, so an update retired before
// its commit leaves its helper at its old image. It reports whether program
// may be left as it is; a backup that cannot be read answers false.
func restoreAgentGapBeforeRetire(ctx context.Context, id string, m agentUpdateCapture, program string) bool {
	if program == "" {
		return true
	}
	if _, err := updateImage(ctx, program); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if !agentGapInPlace(m, program) {
		return true
	}
	// A backup that cannot be read now may still hold m.Old: the Undo stays.
	backup, err := agentGapCopy(ctx, m.Old, m.Backup)
	if err != nil {
		logAgentUpdateWait("applications: connection update %s: %s waits: its previous image could not be read (%v)", id, m.Application, err)
		return false
	}
	if !backup {
		return true
	}
	release, ok := lockAgentReplacement(id, m, program)
	if !ok {
		return false
	}
	defer release()
	if _, err := updateImage(ctx, program); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return putAgentBackupBack(id, m, program)
}

var agentUpdateWaitLines sync.Map

// logAgentUpdateWait writes a waiting update's line once per update, member
// and cause. args start with the update's ID and, when the line names one,
// the member.
func logAgentUpdateWait(format string, args ...any) {
	key := format
	for i := 0; i < len(args) && i < 2; i++ {
		if s, ok := args[i].(string); ok {
			key += "\x00" + s
		}
	}
	if _, seen := agentUpdateWaitLines.LoadOrStore(key, true); !seen {
		log.Printf(format, args...)
	}
}
