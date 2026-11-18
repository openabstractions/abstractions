package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// checkedImageKey carries, through one rights move, the image the mover
// checked at the destination path.
type checkedImageKey struct{}

// checkedImage is the image a mover checked: its pin when the mover holds
// the image open, or the facts the image at the destination must show.
type checkedImage struct {
	pin    func(context.Context) (string, int64, error)
	source applicationV3Source
}

// withCheckedPin names the pin of an image the caller holds open until the
// move returns, read only when a move writes it.
func withCheckedPin(ctx context.Context, pin func(context.Context) (string, int64, error)) context.Context {
	return context.WithValue(ctx, checkedImageKey{}, checkedImage{pin: pin})
}

// withCheckedImage names the facts the mover checked of the image at the
// destination path; the move opens that image and checks it again.
func withCheckedImage(ctx context.Context, source applicationV3Source) context.Context {
	return context.WithValue(ctx, checkedImageKey{}, checkedImage{source: source})
}

// checkedImagePin is the pin a move writes for its destination path, and
// the hold to close once the move returns. A pin the caller holds stands as
// given. Otherwise the image at program is held open, checked to carry the
// maker the caller checked and, when the caller read it, the same digest,
// and pinned to its digest and size. A move with no checked image writes no
// pin, and so does a move to a destination that is no path.
func checkedImagePin(ctx context.Context, program string) (*rights.MovedPin, func(), error) {
	checked, ok := ctx.Value(checkedImageKey{}).(checkedImage)
	if !ok || !filepath.IsAbs(program) || identity.IsPublisherSubject(program) ||
		strings.HasPrefix(program, identity.PackagedProgramPrefix) || strings.HasPrefix(program, identity.BoxSubjectPrefix) {
		return nil, func() {}, nil
	}
	if checked.pin != nil {
		digest, size, err := checked.pin(ctx)
		if err != nil {
			return nil, nil, err
		}
		return &rights.MovedPin{Digest: strings.ToLower(digest), Size: size}, func() {}, nil
	}
	held, ok, err := holdFolderImage(ctx, program)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, errors.New("rights: the program to move the rules to is not there")
	}
	image := held.Image()
	want := ""
	if maker, ok := identity.MakerOfCode(checked.source.Code, checked.source.Proof); ok {
		want, _ = maker.String()
	}
	same := want == "" && image.Maker == "" || want != "" && rights.SameMaker(want, image.Maker)
	if !same || checked.source.ImageSHA256 != "" && !strings.EqualFold(checked.source.ImageSHA256, image.Digest) || image.Size <= 0 {
		_ = held.Close()
		return nil, nil, errors.New("rights: the program to move the rules to changed after its check")
	}
	return &rights.MovedPin{Digest: image.Digest, Size: image.Size}, func() { _ = held.Close() }, nil
}

// takeoverImageContext names the installed image held, open from its
// checks to the takeover's write, as the image the takeover's rules are
// pinned to.
func takeoverImageContext(ctx context.Context, held *oasetup.HeldApplicationManifest) context.Context {
	return withCheckedPin(ctx, func(ctx context.Context) (string, int64, error) {
		return oasetup.ApplicationHeldPin(ctx, held)
	})
}
