package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-identity/listen"

	asks "github.com/openabstractions/abstraction-asks/go"
)

// noSecureStore answers an app's key write that found no secret store on
// Linux with no store choice recorded: it asks the person once whether keys
// may rest in the file store, in the app's name, and waits for the answer
// within the write's own wait (ctx). After the person's Keep it records the
// file store as the account's choice, as `credentials backend file` does,
// and answers true so the same write is tried again. When the wait ends
// first it answers false with the pending question's id. Not now keeps the
// refusal; the question comes again after firstUseRefuseInterval.
func (c *runtimeCredentials) noSecureStore(ctx context.Context, subject cwire.Subject) (bool, string) {
	questions := c.asks.Load()
	if credentialsBackendGOOS != "linux" || questions == nil || c.storeDir == "" || subject.Program == "" {
		return false, ""
	}
	if linuxStoreChosen(c.storeDir) {
		return false, ""
	}
	sum := sha256.Sum256([]byte(subject.Program))
	requestKey := "credentials-file-store:" + hex.EncodeToString(sum[:])[:40]
	asked := false
	for {
		record, outcome, err := questions.book.ObserveApplication(questions.scope, requestKey)
		if err != nil {
			c.reportFileStore(err)
			return false, ""
		}
		switch outcome {
		case askwire.ObservationOutcomeUnknown.String():
			if asked {
				return false, ""
			}
			asked = true
			via := listen.Seen{Why: "admitted by the runtime for a key write that found no secret store"}
			if _, _, err := questions.book.AskApplicationAs(questions.scope, subject.Program, requestKey, asks.CredentialsFileStoreKey,
				map[string]string{"program": subject.Program}, via, asks.Publisher{}); err != nil {
				c.reportFileStore(err)
				return false, ""
			}
			continue
		case askwire.ObservationOutcomeAnswered.String():
			return c.fileStoreAnswered(questions, requestKey, record), ""
		case askwire.ObservationOutcomePending.String():
		default:
			return false, ""
		}
		decided, stop := questions.book.ObserveQuestionWait(record.ID)
		select {
		case <-ctx.Done():
			stop()
			return false, record.ID
		case <-decided:
			stop()
		}
	}
}

// fileStoreAnswered applies the person's answer to the file store question.
func (c *runtimeCredentials) fileStoreAnswered(questions *runtimeAsks, requestKey string, record asks.Record) bool {
	if record.Option == "keep" && record.Yes && record.AnsweredBy == asks.AnsweredByOperator {
		if err := credentials.WriteLinuxStoreChoice(c.storeDir, credentials.StoreFile); err != nil {
			c.reportFileStore(err)
			return false
		}
		return true
	}
	if time.Since(record.Answered) >= firstUseRefuseInterval {
		if _, err := questions.book.ReleaseAnsweredApplicationID(questions.scope, requestKey, record.ID, record.Option); err != nil {
			c.reportFileStore(err)
		}
	}
	return false
}

// linuxStoreChosen reports a store choice or binding already recorded in
// the credentials folder dir.
func linuxStoreChosen(dir string) bool {
	for _, marker := range []string{credentials.LinuxStoreMarker(dir), filepath.Join(dir, "backend")} {
		if _, err := os.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

func (c *runtimeCredentials) reportFileStore(err error) {
	if c.report != nil {
		c.report(errors.New("credentials: the file store question: " + err.Error()))
	}
}
