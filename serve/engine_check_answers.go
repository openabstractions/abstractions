package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// The answers a check's calls get, a picture, a sound or a text, are written
// to the folder --output names, one file each, and the case line names the
// file. Each case line that made a call says how long it took: until the
// engine's first step, until its first result and the whole call. A provider
// reports no time of its own, so the check measures them from its call.

// callTimes is one call's times, measured from its start.
type callTimes struct {
	start                time.Time
	firstStep, firstPart time.Duration
	whole                time.Duration
	// steps is the engine's last progress, as "step 8 of 8".
	steps string
}

func startTimes() *callTimes { return &callTimes{start: time.Now()} }

// stepped notes the first progress of the call.
func (t *callTimes) stepped(message string) {
	if t.firstStep == 0 {
		t.firstStep = time.Since(t.start)
	}
	if message != "" {
		t.steps = message
	}
}

// answered notes the first result of the call.
func (t *callTimes) answered() {
	if t.firstPart == 0 {
		t.firstPart = time.Since(t.start)
	}
}

// done notes the call's end.
func (t *callTimes) done() { t.whole = time.Since(t.start) }

// String is the times for a case line, as "; loading 41.2 s (until the
// engine's first step), first result 95.3 s, whole call 96.0 s, measured
// by the check".
func (t *callTimes) String() string {
	if t == nil || t.whole == 0 {
		return ""
	}
	seconds := func(d time.Duration) string { return fmt.Sprintf("%.1f s", d.Seconds()) }
	var parts []string
	if t.firstStep > 0 {
		parts = append(parts, "loading "+seconds(t.firstStep)+" (until the engine's first step)")
	}
	if t.firstPart > 0 {
		parts = append(parts, "first result "+seconds(t.firstPart))
	}
	parts = append(parts, "whole call "+seconds(t.whole))
	out := "; " + strings.Join(parts, ", ")
	if t.steps != "" {
		out += ", last progress " + t.steps
	}
	return out + ", measured by the check"
}

// answerName keeps a file name to letters, digits, dot, dash and underscore.
var answerName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// keep writes one answer of the call of contract to the --output folder
// and answers the case line's words for it: " and written to PATH". With no
// --output it writes nothing and answers "".
func (c *engineCheck) keep(contract, ext string, data []byte) (string, error) {
	if c.output == "" {
		return "", nil
	}
	if err := os.MkdirAll(c.output, 0o755); err != nil {
		return "", err
	}
	kind := contract
	if i := strings.LastIndexAny(kind, "/"); i >= 0 {
		kind = kind[i+1:]
	}
	kind, _, _ = strings.Cut(kind, "@")
	stem := answerName.ReplaceAllString(c.provider+"-"+c.manifest.Name+"-"+kind, "_")
	for n := 1; ; n++ {
		name := stem + ext
		if n > 1 {
			name = fmt.Sprintf("%s-%d%s", stem, n, ext)
		}
		path := filepath.Join(c.output, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Close()); err != nil {
			return "", err
		}
		return " and written to " + path, nil
	}
}

// mediaExt is the file extension of a delivery's media type.
func mediaExt(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(strings.SplitN(mediaType, ";", 2)[0])) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return ".wav"
	case "audio/mpeg":
		return ".mp3"
	case "audio/ogg":
		return ".ogg"
	case "text/plain":
		return ".txt"
	}
	return ".bin"
}

// timedPicture makes one picture of request on image@2, as the generated
// Picture recipe does, and notes when the engine reported its first step,
// its first result and the end.
func timedPicture(ctx context.Context, images *iwire.ImageV2Client, request iwire.ImageRequestV2, times *callTimes) ([]*iwire.ImageResult, error) {
	admission, err := images.WithContext(ctx).Start(request)
	if err != nil {
		return nil, fmt.Errorf("image@2 Start: %w", err)
	}
	if admission.Outcome != iwire.StartOutcomeAccepted {
		return nil, fmt.Errorf("image@2 Start: %s %s", admission.Outcome, admission.Reason)
	}
	finished := false
	defer func() {
		if !finished {
			//unchecked: the call already failed; the cancel only frees the engine sooner
			_, _ = images.WithContext(context.WithoutCancel(ctx)).Cancel(admission.Operation)
		}
	}()
	var results []*iwire.ImageResult
	for cursor := int64(0); ; {
		wait := int64(30000)
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(wait, max(time.Until(deadline).Milliseconds(), 0))
		}
		page, err := images.WithContext(ctx).Observe(admission.Operation, cursor, 256, 65536, wait)
		if err != nil {
			return nil, fmt.Errorf("image@2 Observe: %w", err)
		}
		if page.Outcome != iwire.PageOutcomePage {
			return nil, fmt.Errorf("image@2 Observe: %s", page.Outcome)
		}
		for _, d := range page.Deltas {
			switch {
			case d.Kind == iwire.DeltaKindImageProgress && d.ImageProgress != nil:
				times.stepped(d.ImageProgress.Message)
			case d.Kind == iwire.DeltaKindImageResult && d.ImageResult != nil:
				times.answered()
				results = append(results, d.ImageResult)
			case d.Kind == iwire.DeltaKindEnd:
				finished = true
				times.done()
				if d.ImageEnd == nil || d.ImageEnd.Outcome != iwire.ReplyOutcomeCompleted {
					outcome, reason := "absent", ""
					if d.ImageEnd != nil {
						outcome, reason = d.ImageEnd.Outcome.String(), d.ImageEnd.Reason
					}
					return nil, fmt.Errorf("the picture ended %s %s", outcome, reason)
				}
				return results, nil
			}
		}
		if page.AtEnd {
			return nil, errors.New("image@2 Observe: the operation ended with no reply")
		}
		cursor = page.Next
	}
}

// readAnswer reads the delivery digest names from the runtime's content
// store, verified against its digest, and checks its length against size.
func (c *engineCheck) readAnswer(ctx context.Context, digest string, size int64) ([]byte, error) {
	var body bytes.Buffer
	if err := c.readBack(ctx, digest, size, &body); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

// timed runs call, which sets the case of contract, and adds the whole
// call's time to that case's line.
func (c *engineCheck) timed(contract string, call func()) {
	times := startTimes()
	call()
	times.done()
	if k := c.cases[contract]; k != nil && k.Result != "" {
		k.Reason += times.String()
	}
}
