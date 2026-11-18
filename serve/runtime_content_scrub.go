package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	storage "github.com/openabstractions/abstraction-storage/go"
	digestfmt "github.com/openabstractions/abstraction-storage/go/digest"
)

// The runtime scrubs its content store on the collector's daily cadence
// (storage STO-T5, STO-T9): one pass this long after start, then once a day.
// A pass hashes at most contentScrubBudget bytes at no more than
// contentScrubRate bytes a second and ends within contentScrubPassBound; the
// next pass continues after the last blob this one finished. Tests set them.
var (
	contentScrubFirstPass       = 30 * time.Minute
	contentScrubInterval        = 24 * time.Hour
	contentScrubBudget    int64 = 16 << 30
	contentScrubRate      int64 = 64 << 20
	contentScrubPassBound       = 2 * time.Hour
)

// contentScrubCursorLimit bounds the cursor record.
const contentScrubCursorLimit = 4 << 10

type contentScrubCursor struct {
	Version int    `json:"version"`
	After   string `json:"after"`
}

func (c *runtimeContent) scrubCursorPath() string {
	return filepath.Join(c.store.Root(), "scrub-cursor.json")
}

// serveContentScrub schedules scrub passes until ctx ends. The returned
// function waits for a running pass.
func (c *runtimeContent) serveContentScrub(ctx context.Context) func() {
	if c == nil || c.store == nil {
		return func() {}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTimer(contentScrubFirstPass)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			pass, cancel := context.WithTimeout(ctx, contentScrubPassBound)
			err := c.scrubPass(pass)
			cancel()
			if err != nil && ctx.Err() == nil {
				c.reportErr(errors.Join(errors.New("runtime: content scrub"), err))
			}
			timer.Reset(contentScrubInterval)
		}
	}()
	return wg.Wait
}

// scrubPass rehashes the next part of the content store. A blob whose bytes
// do not hash to its name moves to quarantine and leaves one STO-T6 record.
// An unreadable cursor starts the walk over.
func (c *runtimeContent) scrubPass(ctx context.Context) error {
	var problems []error
	after := ""
	raw, err := cas.ReadLimitContext(ctx, c.scrubCursorPath(), contentScrubCursorLimit)
	if err != nil {
		problems = append(problems, err)
	} else if len(raw) > 0 {
		var cursor contentScrubCursor
		if json.Unmarshal(raw, &cursor) == nil && cursor.Version == 1 && (cursor.After == "" || digestfmt.Valid("sha256:"+cursor.After)) {
			after = cursor.After
		} else {
			problems = append(problems, errors.New("runtime: content scrub cursor unreadable; the walk starts over"))
		}
	}
	report, err := c.store.Scrub(ctx, storage.ScrubOptions{After: after, Budget: contentScrubBudget, Rate: contentScrubRate, Now: c.clock,
		Quarantined: c.logQuarantine})
	if err != nil {
		problems = append(problems, err)
	}
	if report.Next != after {
		next, _ := json.Marshal(contentScrubCursor{Version: 1, After: report.Next})
		if err := cas.ReplaceLimit(c.scrubCursorPath(), contentScrubCursorLimit, next); err != nil {
			problems = append(problems, err)
		}
	}
	if c.sink != nil {
		attrs := map[string]string{"checked": strconv.Itoa(report.Checked), "bytes": strconv.FormatInt(report.Bytes, 10), "quarantined": strconv.Itoa(report.Quarantined),
			"skipped": strconv.Itoa(report.Skipped), "complete": strconv.FormatBool(report.Next == "")}
		if err := c.sink.Write(logstore.Record{Time: logstore.At(c.clock()), Level: logstore.LevelInfo, Msg: "abstraction.storage/scrub.pass", Attrs: attrs}); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

// logQuarantine writes the one record a scrub's removal leaves (STO-T6). The
// class follows the record that keeps the object: request input and generated
// output are tmp, everything else in the runtime's store is cache (STO-W1).
func (c *runtimeContent) logQuarantine(moved storage.ScrubQuarantine) {
	if c.sink == nil {
		return
	}
	class := "cache"
	if c.keptAsTmp(moved.Digest) {
		class = "tmp"
	}
	attrs := map[string]string{"class": class, "key": moved.Digest, "kind": "scrub", "level": "default",
		"reason": "bytes do not hash to the digest", "actual": moved.Actual, "name": filepath.ToSlash(filepath.Join(storage.QuarantineFolder, moved.Moved)),
		"size": strconv.FormatInt(moved.Size, 10)}
	if err := c.sink.Write(logstore.Record{Time: logstore.At(c.clock()), Level: logstore.LevelWarn, Msg: "abstraction.storage/retention.removed", Attrs: attrs}); err != nil {
		c.reportErr(err)
	}
}

// keptAsTmp reports whether request input or generated-output provenance
// names digest.
func (c *runtimeContent) keptAsTmp(digest string) bool {
	if !validGeneratedDigest(digest) {
		return false
	}
	for _, path := range []string{c.inputPath(digest), c.generatedPath(digest)} {
		if _, err := os.Lstat(path); err == nil {
			return true
		}
	}
	return false
}
