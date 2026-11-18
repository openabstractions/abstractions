package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/openabstractions/abstraction-download/go/archive"
	identity "github.com/openabstractions/abstraction-identity"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The download archive as the keeper of OA's model files (ruling m-2,
// decisions/RULING-2026-12-05-big-batch.md section 2). The Storage page
// keeps a model file of OA's model store in the person's archive and
// removes the PC's copy once the archive copy proves to be the file. The
// copy reads the catalogue entry's plain file and goes through the
// archive's chosen write-back. A file of a model set OA pins came from an
// open source and may make a new archive entry; any other file is only
// verified against an entry already there, which keeps the provenance its
// download recorded (DL-R54).

// keepUnsupported is the state of a model file with no plain copy to read.
const keepUnsupported = "unsupported"

type runtimeArchiveKeeper struct {
	models runtimeModelStore
	open   func(digest string) bool
	admit  func(context.Context, *identity.Peer, storageservice.ArchiveActor) bool
}

// archiveKeeper keeps the model store's files in the download archive.
// open says a file came from an open source; admit admits a copy's caller.
func (p *runtimePacking) archiveKeeper(open func(digest string) bool, admit func(context.Context, *identity.Peer, storageservice.ArchiveActor) bool) storageservice.ArchiveKeeper {
	return runtimeArchiveKeeper{models: runtimeModelStore{packing: p}, open: open, admit: admit}
}

// plain is the plain file of OA's model file digest as the model store
// observes it, with its size; "" when it has none on disk.
func (k runtimeArchiveKeeper) plain(ctx context.Context, digest string) (string, int64, error) {
	model, err := k.models.Observe(ctx, digest)
	if err != nil {
		return "", 0, err
	}
	if model.Plain == "" {
		return "", model.Bytes, nil
	}
	info, err := os.Stat(model.Plain)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", model.Bytes, nil
	}
	return model.Plain, info.Size(), nil
}

func keepState(s archive.ChosenState) storageservice.ArchiveKeepState {
	return storageservice.ArchiveKeepState{State: s.State, Token: s.Token(), Done: s.Done, Total: s.Total}
}

func (k runtimeArchiveKeeper) State(ctx context.Context, digest, seen string) (storageservice.ArchiveKeepState, error) {
	_, size, err := k.plain(ctx, digest)
	if err != nil {
		return storageservice.ArchiveKeepState{}, err
	}
	state, err := archive.WaitKept(ctx, strings.TrimPrefix(digest, "sha256:"), size, seen)
	if err != nil {
		return storageservice.ArchiveKeepState{}, err
	}
	return keepState(state), nil
}

func (k runtimeArchiveKeeper) Copy(ctx context.Context, peer *identity.Peer, actor storageservice.ArchiveActor, digest string) (storageservice.ArchiveKeepState, error) {
	if k.admit == nil || !k.admit(ctx, peer, actor) {
		return storageservice.ArchiveKeepState{}, storageservice.ErrArchiveKeepForbidden
	}
	plain, size, err := k.plain(ctx, digest)
	if err != nil {
		return storageservice.ArchiveKeepState{}, err
	}
	if plain == "" {
		packingLog("download archive: %s has no plain file to copy", digest)
		return storageservice.ArchiveKeepState{State: keepUnsupported, Token: keepUnsupported, Total: size}, nil
	}
	open := k.open != nil && k.open(digest)
	state, err := archive.KeepCopy(ctx, plain, strings.TrimPrefix(digest, "sha256:"), size, open)
	if err != nil {
		return storageservice.ArchiveKeepState{}, err
	}
	return keepState(state), nil
}

func (k runtimeArchiveKeeper) Prove(ctx context.Context, digest string) (func(context.Context) error, error) {
	_, size, err := k.plain(ctx, digest)
	if err != nil {
		return nil, err
	}
	same, err := archive.ProveKept(ctx, strings.TrimPrefix(digest, "sha256:"), size)
	if err != nil {
		return nil, keptError(err)
	}
	return func(ctx context.Context) error { return keptError(same(ctx)) }, nil
}

func keptError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, archive.ErrNotKept):
		return fmt.Errorf("%w: %v", storageservice.ErrArchiveNotKept, err)
	}
	return err
}
