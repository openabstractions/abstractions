package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// startAgainError ends a run for exit 7, start again: a store the
// start read was held by another program then and reads now. Its text is the
// one line a person who ran the runtime by hand reads.
type startAgainError struct{ line string }

func (e *startAgainError) Error() string { return e.line }

// Is matches every start-again end.
func (e *startAgainError) Is(target error) bool {
	_, ok := target.(*startAgainError)
	return ok
}

// errStartAgain matches every start-again end (errors.Is).
var errStartAgain error = &startAgainError{}

// errRightsReadable ends a run whose permission list could not be read at its
// start once the list reads.
var errRightsReadable error = &startAgainError{line: "The permission list can be read now. Run the command again to use it."}

// errApplicationsReadable ends a run whose app list could not be read at its
// start once the list reads.
var errApplicationsReadable error = &startAgainError{line: "The app list can be read now. Run the command again to use it."}

// runtimeExit gives a start-again end its exit status.
func runtimeExit(err error) error {
	if errors.Is(err, errStartAgain) {
		return &oasetup.ExitError{Code: oasetup.ExitStartAgain, Err: err}
	}
	return err
}

// notReadYet reports a read of a store that could not be performed yet: a
// file another program held past the read's time or its tries, or a read cut
// off by its time. A refused store is final: one whose every open is denied,
// as the file of another account is, and a damaged, oversize or missing one.
func notReadYet(err error) bool {
	if errors.Is(err, os.ErrPermission) {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, cas.ErrRefused) || heldByAnotherProgram(err)
}

// heldStoreNotice is how long a held store stays unread before the log names
// the cause.
const heldStoreNotice = time.Minute

// heldStoreRead reads a held store's file for the follower within ctx.
var heldStoreRead = func(ctx context.Context, path string) ([]byte, error) {
	return cas.ReadContext(ctx, path)
}

// heldStore is a store this start could not read because another program
// held its file.
type heldStore struct {
	// what names the store in the log.
	what  string
	cause error
	// read reads the store as the start does.
	read func(ctx context.Context) error
	// ended is the start-again end once it reads.
	ended error
}

// errStoreMissing is a held store whose file is gone when the follower
// reads it.
var errStoreMissing = errors.New("the file is missing")

// heldOnFile reports an error of a write or read of the permission list
// another program held. A program that reads the list without sharing its
// replacement, as a backup or indexing program does, fails the write at the
// rename, which Windows refuses as access denied.
func (r *runtimeRights) heldOnFile(err error) bool {
	var named *fs.PathError
	if notReadYet(err) && errors.As(err, &named) && r.isPath(named.Path) {
		return true
	}
	var renamed *os.LinkError
	return errors.As(err, &renamed) && r.isPath(renamed.New) && (heldByAnotherProgram(err) || renameRefused(err))
}

// isPath reports whether path names the permission list.
func (r *runtimeRights) isPath(path string) bool {
	return fileid.SamePathName(filepath.Clean(path), filepath.Clean(r.path))
}

// rightsHeldStore is the permission list the start could not read. The
// start loads the list and checks it, so the follower reads it twice.
func rightsHeldStore(path string, cause error) heldStore {
	return heldStore{what: "the permission list", cause: cause, ended: errRightsReadable, read: func(ctx context.Context) error {
		for range 2 {
			data, err := heldStoreRead(ctx, path)
			if err != nil {
				return err
			}
			if data == nil {
				return errStoreMissing
			}
		}
		return nil
	}}
}

// applicationsHeldStore is the app list the start could not open because
// another program held one of its files: the file the cause names, or the
// list of apps. A missing file reads as an empty one, as at the start.
func applicationsHeldStore(dir string, cause error) heldStore {
	path := filepath.Join(dir, "descriptors.json")
	var named *fs.PathError
	if errors.As(cause, &named) && named.Path != "" {
		path = named.Path
	}
	return heldStore{what: "the app list", cause: cause, ended: errApplicationsReadable, read: func(ctx context.Context) error {
		_, err := heldStoreRead(ctx, path)
		return err
	}}
}

// followHeldStores follows the stores this start could not read. Until the
// run ends, each one's service answers unavailable. Each store is read again
// after pauses that double from openLaterFirst to openLaterMost, within the
// start's read budget (rightsStartRead): a store that reads here reads at the
// next start. When every store reads, end stops this run in order with the
// start-again end of the last one, and the supervisor starts a fresh runtime
// (exit 7). One log line per store names the cause after heldStoreNotice,
// and one says when it read. stop ends the following and waits for it.
func followHeldStores(ctx context.Context, stores []heldStore, end func(error)) (stop func()) {
	follow, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		since := time.Now()
		noticed := false
		for pause := openLaterFirst; ; pause = min(2*pause, openLaterMost) {
			if pauseOpening(follow, pause) != nil {
				return
			}
			unread := stores[:0]
			var last error
			for _, store := range stores {
				read, endRead := context.WithTimeout(follow, rightsStartRead)
				err := store.read(read)
				endRead()
				if follow.Err() != nil {
					return
				}
				if err != nil {
					store.cause = err
					unread = append(unread, store)
					continue
				}
				slog.Info("runtime: {store} reads after {duration}; OpenAbstractions starts again with it",
					"store", store.what, "duration", time.Since(since).Round(time.Second).String())
				last = store.ended
			}
			stores = unread
			if len(stores) == 0 {
				end(last)
				return
			}
			if !noticed && time.Since(since) >= heldStoreNotice {
				noticed = true
				for _, store := range stores {
					slog.Warn("runtime: {store} could not be read for {duration}; OpenAbstractions keeps trying",
						"store", store.what, "duration", time.Since(since).Round(time.Second).String(), "cause", store.cause.Error())
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// rightsDecisionPath is the decision state's file in the runtime's state
// folder.
func rightsDecisionPath(state string) string {
	return filepath.Join(state, "rights", "decisions.json")
}
