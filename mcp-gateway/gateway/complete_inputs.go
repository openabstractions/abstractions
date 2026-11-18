package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	contentwire "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageclient "github.com/openabstractions/abstraction-storage/go/client"
)

// chat3Handle marks an operation handle the gateway started on chat@3 for
// a reasoning choice or an image, so its resume reads chat@3 too.
const chat3Handle = "c3."

// chatImageTypes are the media types a chat@3 image part takes, as the
// inference service sniffs them.
var chatImageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// completesOnChat3 reports whether a call needs chat@3: a reasoning choice,
// an image, or the resume of a call that had one.
func completesOnChat3(in CompleteInput) bool {
	return in.ReasoningEffort != "" || in.ReasoningBudget != 0 || in.Image != "" || in.ImagePath != "" || strings.HasPrefix(in.OperationID, chat3Handle)
}

// chat3Reasoning is the call's reasoning choice as chat@4 options: a budget
// alone caps high. Every level word travels as it is.
func chat3Reasoning(in CompleteInput) (*wire.ChatReasoningV4, error) {
	if in.ReasoningEffort == "" && in.ReasoningBudget == 0 {
		return nil, nil
	}
	if in.ReasoningBudget < 0 || in.ReasoningBudget > 1<<20 {
		return nil, errors.New("gateway: reasoning_budget is 1 to 1048576 tokens")
	}
	level := wire.ChatReasoningLevelHigh
	if in.ReasoningEffort != "" {
		level = wire.ChatReasoningLevel(in.ReasoningEffort)
		if !level.Known() {
			return nil, errors.New("gateway: reasoning_effort is none, low, medium, high, max or on")
		}
	}
	r := &wire.ChatReasoningV4{Level: level}
	if in.ReasoningBudget > 0 {
		budget := in.ReasoningBudget
		r.Budget = &budget
	}
	return r, nil
}

// appliedReasoning is the terminal's reasoning_applied as the tool reports it.
func appliedReasoning(a *wire.ChatReasoningApplied) *CompleteReasoningApplied {
	if a == nil {
		return nil
	}
	out := &CompleteReasoningApplied{Support: string(a.Support)}
	if a.Level != nil {
		out.Effort = string(*a.Level)
	} else if a.Effort != nil {
		out.Effort = a.Effort.String()
	}
	if a.Budget != nil {
		out.Budget = *a.Budget
	}
	if a.BudgetSupport != nil {
		out.BudgetSupport = string(*a.BudgetSupport)
	}
	return out
}

// imagePart is the call's image as a chat@3 input part: an OA digest the
// caller may read, or a file staged into the caller's content store. Nil
// when the call names none.
func (o *OA) imagePart(ctx context.Context, in CompleteInput) (*wire.ChatInputPart, error) {
	switch {
	case in.Image != "" && in.ImagePath != "":
		return nil, errors.New("gateway: name one of image and image_path")
	case in.Image != "":
		if !validDigest(in.Image) {
			return nil, errors.New("gateway: image must be an OA image digest sha256:<64 hex>")
		}
		reader, err := o.chatImageReader(ctx)
		if err != nil {
			return nil, err
		}
		media, err := sniffChatImage(ctx, reader, in.Image)
		if err != nil {
			return nil, err
		}
		return &wire.ChatInputPart{Kind: wire.PartKindImage, Digest: in.Image, MediaType: media}, nil
	case in.ImagePath != "":
		file, size, digest, media, err := openChatImage(in.ImagePath)
		if err != nil {
			return nil, err
		}
		//unchecked: a read-only file; the store's write already answered
		defer file.Close()
		writer, err := o.chatImageWriter(ctx)
		if err != nil {
			return nil, reportImageStagingError("resolve", err)
		}
		key := make([]byte, 18)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if _, err := writer.Write(ctx, "chat-image-"+base64.RawURLEncoding.EncodeToString(key), digest, file, size); err != nil {
			return nil, reportImageStagingError("write", err)
		}
		return &wire.ChatInputPart{Kind: wire.PartKindImage, Digest: digest, MediaType: media}, nil
	}
	return nil, nil
}

// imageStagingError identifies a storage failure before inference Start.
// The file path, digest and unclassified transport error stay out of diagnostics.
type imageStagingError struct{ reason string }

func (e *imageStagingError) Error() string { return e.reason }

func reportImageStagingError(stage string, err error) error {
	reason := "image:staging:" + stage
	var outcome *storageclient.OutcomeError
	if errors.As(err, &outcome) {
		reason += ":" + outcome.Operation + ":" + outcome.Outcome
	}
	log.Printf("gateway: could not stage image (%s)", reason)
	return &imageStagingError{reason: reason}
}

// contentWriter is the part of storage's content writer a chat image uses.
type contentWriter interface {
	Write(ctx context.Context, request, digest string, content io.ReaderAt, size int64) (storageclient.Stored, error)
}

func (o *OA) chatImageReader(ctx context.Context) (contentReader, error) {
	if o.imageReader != nil {
		return o.imageReader(ctx)
	}
	reader, err := o.machine.ResolveStorage(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return contentwire.NewContentReaderClient(reader.Transport().WithContext(ctx)), nil
}

func (o *OA) chatImageWriter(ctx context.Context) (contentWriter, error) {
	if o.imageWriter != nil {
		return o.imageWriter(ctx)
	}
	return o.machine.ResolveStorageWriter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

// openChatImage opens a PNG, JPEG, GIF or WebP file the caller names by
// its absolute path, and answers its size, its digest and its media type,
// read through once in steps. The store writes the file from the open
// handle and checks the digest again, so a file that changes meanwhile is
// refused. This helper runs as the calling agent's own process, so it reads
// only what that agent may read. A device or pipe name is refused before it
// is opened, and the path and the opened handle must both be a regular
// file. The host and the caller's share decide how large a picture may be.
func openChatImage(path string) (*os.File, int64, string, string, error) {
	if !filepath.IsAbs(path) {
		return nil, 0, "", "", errors.New("gateway: image_path must be an absolute path")
	}
	if devicePath(path) {
		return nil, 0, "", "", errors.New("gateway: image_path must name a file")
	}
	named, err := os.Stat(path)
	if err != nil {
		return nil, 0, "", "", fmt.Errorf("gateway: image_path: %w", err)
	}
	if !named.Mode().IsRegular() {
		return nil, 0, "", "", errors.New("gateway: image_path must name a file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, "", "", fmt.Errorf("gateway: image_path: %w", err)
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		//unchecked: a read-only file being given up
		f.Close()
		return nil, 0, "", "", errors.New("gateway: image_path changed while it was opened")
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		//unchecked: a read-only file being given up
		f.Close()
		return nil, 0, "", "", fmt.Errorf("gateway: image_path: %w", err)
	}
	media := http.DetectContentType(head[:n])
	if n == 0 || !chatImageTypes[media] {
		//unchecked: a read-only file being given up
		f.Close()
		return nil, 0, "", "", errors.New("gateway: image_path must name a PNG, JPEG, GIF or WebP image")
	}
	sum := sha256.New()
	sum.Write(head[:n])
	rest, err := io.Copy(sum, f)
	if err != nil {
		//unchecked: a read-only file being given up
		f.Close()
		return nil, 0, "", "", fmt.Errorf("gateway: image_path: %w", err)
	}
	return f, int64(n) + rest, "sha256:" + hex.EncodeToString(sum.Sum(nil)), media, nil
}

// devicePath reports a Windows device or raw namespace name, such as a
// named pipe or a console: a volume of two separators, then "." or "?".
func devicePath(path string) bool {
	volume := filepath.VolumeName(path)
	return len(volume) >= 3 && os.IsPathSeparator(volume[0]) && os.IsPathSeparator(volume[1]) && (volume[2] == '.' || volume[2] == '?')
}

// sniffChatImage names a stored image's media type from its first bytes.
func sniffChatImage(ctx context.Context, reader contentReader, digest string) (string, error) {
	opened, err := reader.Open(digest)
	if err != nil {
		return "", err
	}
	if opened.Outcome != contentwire.OpenOutcomeOpened || opened.Resource == nil {
		return "", fmt.Errorf("gateway: image unavailable: %s", opened.Outcome)
	}
	resource := *opened.Resource
	//unchecked: closing a read handle after the bytes are in hand changes no answer; the reader expires it
	defer reader.Close(resource.Handle)
	read, err := reader.Read(resource.Handle, 0, min(512, max(resource.Size, 1)))
	if err != nil {
		return "", err
	}
	if read.Outcome != contentwire.ReadOutcomeData || read.Chunk == nil {
		return "", fmt.Errorf("gateway: image unavailable: %s", read.Outcome)
	}
	media := http.DetectContentType(read.Chunk.Data)
	if !chatImageTypes[media] {
		return "", errors.New("gateway: image must be a PNG, JPEG, GIF or WebP image")
	}
	return media, nil
}
