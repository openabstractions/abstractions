package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// appKeepingDirectory is the runtime as Open sees an app that registered
// itself: AskConfirmation raises the Keep question, and Observe follows the
// directory as the runtime's does. A page's cursor names the entries' kept
// state; a read with the current cursor waits up to its wait_ms for a change.
// With keep set, the person's Keep arrives during that wait.
type appKeepingDirectory struct {
	*appPageDirectory
	asked []string
	keep  bool
	reads []appKeepRead
}

// appKeepRead is the cursor and wait of one Observe after the question.
type appKeepRead struct {
	cursor string
	wait   int64
}

func (k *appKeepingDirectory) cursor() string {
	for _, e := range k.entries {
		if e.SelfRegistered {
			return "unconfirmed"
		}
	}
	return "kept"
}

func (k *appKeepingDirectory) Observe(ctx context.Context, after string, wait int64) (fwire.ApplicationPage, error) {
	if len(k.asked) > 0 {
		k.reads = append(k.reads, appKeepRead{after, wait})
		if after != "" && after == k.cursor() {
			if k.keep {
				for i := range k.entries {
					k.entries[i].SelfRegistered = false
				}
			} else {
				timer := time.NewTimer(time.Duration(wait) * time.Millisecond)
				select {
				case <-ctx.Done():
				case <-timer.C:
				}
				timer.Stop()
			}
		}
	}
	page, err := k.appPageDirectory.Observe(ctx, after, wait)
	page.Cursor = k.cursor()
	return page, err
}

// followedWithCursor reports whether every read after the first passed the
// cursor the one before it returned and waited.
func (k *appKeepingDirectory) followedWithCursor() bool {
	if len(k.reads) == 0 || k.reads[0].cursor != "" || k.reads[0].wait != 0 {
		return false
	}
	for _, read := range k.reads[1:] {
		if read.cursor == "" || read.wait <= 0 {
			return false
		}
	}
	return true
}

func (k *appKeepingDirectory) AskConfirmation(_ context.Context, name string) (fwire.ApplicationChange, error) {
	k.asked = append(k.asked, name)
	return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeApplied}, nil
}

func appKeepingPanel(t *testing.T, keep bool) (*appKeepingDirectory, *servicePanel, string) {
	t.Helper()
	apps, p := appPagePanel(t, true)
	apps.entries[0].SelfRegistered = true
	keeping := &appKeepingDirectory{appPageDirectory: apps, keep: keep}
	p.setupApps = keeping
	savedWait := appKeepWait
	appKeepWait = 300 * time.Millisecond
	t.Cleanup(func() { appKeepWait = savedWait })
	raw, _ := json.Marshal(appActionBody{Confirm: true, Shown: applicationDigest(&apps.entries[0].Descriptor)})
	return keeping, p, string(raw)
}

// Architect ruling 2026-11-10: registration asks nothing, and an app's Keep
// question is raised when the person acts on it in Apps. On R24 Open on an
// app that added itself answered "OpenAbstractions did not let the Panel open
// …" and asked nothing. Open now raises the Keep question and opens the app
// once the person keeps it.
func TestOpenOnAnAppThatAddedItselfAsksKeepThenOpens(t *testing.T) {
	apps, p, body := appKeepingPanel(t, true)
	rec := appPagePost(t, p, "/app/example/start", body)
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != 200 || reply.Outcome != "ready" || reply.Message != "Example <b> is open." {
		t.Fatalf("Open after Keep: %d %s", rec.Code, rec.Body)
	}
	if len(apps.asked) != 1 || apps.asked[0] != "example" || len(apps.activated) != 1 {
		t.Fatalf("asked %v, activated %v", apps.asked, apps.activated)
	}
	// Ruling 49.7: the wait follows the directory's Observe with its cursor
	// and a wait, and reads twice: the present, then the Keep.
	if len(apps.reads) != 2 || !apps.followedWithCursor() {
		t.Fatalf("Open read the directory as %+v", apps.reads)
	}
}

// A kept app opens without a Keep question.
func TestOpenOnAKeptAppAsksNoKeep(t *testing.T) {
	apps, p, body := appKeepingPanel(t, false)
	apps.entries[0].SelfRegistered = false
	rec := appPagePost(t, p, "/app/example/start", body)
	if rec.Code != 200 || len(apps.asked) != 0 || len(apps.activated) != 1 {
		t.Fatalf("kept Open: %d %s asked %v", rec.Code, rec.Body, apps.asked)
	}
}

// While the person has not answered Keep, Open starts nothing and says what
// waits. The wait is one long Observe per page the directory returns.
func TestOpenWaitingForKeepStartsNothing(t *testing.T) {
	apps, p, body := appKeepingPanel(t, false)
	rec := appPagePost(t, p, "/app/example/start", body)
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != 200 || reply.Outcome != "not_ready" ||
		reply.Message != "OpenAbstractions is waiting for your answer to keep Example <b>. Answer its question, then select Open again." {
		t.Fatalf("unanswered Keep: %d %s", rec.Code, rec.Body)
	}
	if len(apps.asked) != 1 || len(apps.activated) != 0 {
		t.Fatalf("asked %v, activated %v", apps.asked, apps.activated)
	}
	if !apps.followedWithCursor() {
		t.Fatalf("Open read the directory as %+v", apps.reads)
	}
}

// Removing the app at the Keep question opens nothing.
func TestOpenOnAnAppRemovedAtTheKeepQuestionOpensNothing(t *testing.T) {
	apps, p, body := appKeepingPanel(t, false)
	p.setupApps = &appRemovingDirectory{appKeepingDirectory: apps}
	rec := appPagePost(t, p, "/app/example/start", body)
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply.Outcome != "unknown" || reply.Message != "Example <b> was removed." || len(apps.activated) != 0 {
		t.Fatalf("removed at Keep: %d %s", rec.Code, rec.Body)
	}
}

// appRemovingDirectory removes the entry when the person answers the Keep
// question with Remove.
type appRemovingDirectory struct{ *appKeepingDirectory }

func (k *appRemovingDirectory) AskConfirmation(ctx context.Context, name string) (fwire.ApplicationChange, error) {
	change, err := k.appKeepingDirectory.AskConfirmation(ctx, name)
	k.entries = nil
	return change, err
}

// An app registered through its manifest is opened through the native
// applications@3 owner, whose page carries no kept state. On R24 its Open was
// refused without a Keep question. The directory Apps lists says it waits
// for Keep; Open asks there and opens through the native owner.
func TestOpenOnANativeAppThatAddedItselfAsksKeepThroughTheDirectory(t *testing.T) {
	apps, p, _ := appKeepingPanel(t, true)
	d := apps.entries[0].Descriptor
	native := &appPageDirectory{entries: []fwire.ApplicationEntry{{Descriptor: d, Scope: fwire.ScopeLocal}}, activate: fwire.ApplicationActivationOutcomeReady}
	saved := appPageNative
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) { return native, nil }
	t.Cleanup(func() { appPageNative = saved })
	raw, _ := json.Marshal(appActionBody{Confirm: true, Shown: applicationDigest(&native.entries[0].Descriptor)})
	rec := appPagePost(t, p, "/app/example/start", string(raw))
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply.Outcome != "ready" || len(apps.asked) != 1 || len(native.activated) != 1 || len(apps.activated) != 0 {
		t.Fatalf("native Open after Keep: %d %s asked %v native %v directory %v", rec.Code, rec.Body, apps.asked, native.activated, apps.activated)
	}
}
