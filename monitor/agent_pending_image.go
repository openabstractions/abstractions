package main

import (
	"context"
	"errors"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// errAgentChangedDuringReview is a helper that was moved or replaced while
// the person's question about it stood open. Nothing is recorded or started
// for it; the next Connect starts over.
var errAgentChangedDuringReview = errors.New("integration changed during permission review")

// pendingAgentImage keeps a helper's identity while the person's question
// about it stands open. Its hold lets a package move the file, so an update
// can proceed however long the question stays open. Nothing starts from it.
type pendingAgentImage struct {
	file         *os.File
	program, key string
}

func (p *pendingAgentImage) Program() string { return p.program }
func (p *pendingAgentImage) FileKey() string { return p.key }
func (p *pendingAgentImage) Check(context.Context) error {
	return errAgentChangedDuringReview
}
func (p *pendingAgentImage) Close() error { return p.file.Close() }

// parkPendingImage replaces image's hold with a movable one on the same file
// while the person's question stays open. image is closed either way.
func parkPendingImage(ctx context.Context, image agentImage) (agentImage, error) {
	file, err := nativecli.OpenMovableSource(ctx, image.Program())
	if err != nil {
		return nil, errors.Join(err, image.Close())
	}
	key, err := fileid.FileKeyOf(file)
	if err == nil && key != image.FileKey() {
		err = errAgentChangedDuringReview
	}
	if err != nil {
		return nil, errors.Join(err, file.Close(), image.Close())
	}
	if err := image.Close(); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &pendingAgentImage{file: file, program: image.Program(), key: key}, nil
}

// resumePendingImage takes the firm hold again for a parked helper: prepare
// must hold the same file the question was about. Any other answer, a
// missing file included, is errAgentChangedDuringReview. A held image that
// is not parked is returned unchanged.
func resumePendingImage(ctx context.Context, held agentImage, prepare func(context.Context) (agentImage, error)) (agentImage, error) {
	parked, ok := held.(*pendingAgentImage)
	if !ok {
		return held, nil
	}
	// The firm hold is taken while the movable one still keeps the file from
	// being rewritten in place; both share reading.
	firm, err := prepare(ctx)
	if err != nil || firm == nil {
		closeErr := parked.Close()
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), closeErr)
		}
		return nil, errors.Join(errAgentChangedDuringReview, err, closeErr)
	}
	if firm.FileKey() != parked.key {
		return nil, errors.Join(errAgentChangedDuringReview, firm.Close(), parked.Close())
	}
	if err := parked.Close(); err != nil {
		return nil, errors.Join(err, firm.Close())
	}
	return firm, nil
}
