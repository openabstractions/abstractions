package setup

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// followPage is one scripted FollowWork answer for the after it expects.
type followPage struct {
	after, state, next string
}

// scriptedFollow stands in for the public job service: Observe answers the
// pre-submit read and Follow answers each scripted page in turn.
type scriptedFollow struct {
	fakeTransfer
	first    string
	pages    []followPage
	observes int
	afters   []string
	waits    []int64
}

func (f *scriptedFollow) Observe(context.Context, WorkIdentity) (TransferObservation, error) {
	f.observes++
	return TransferObservation{State: f.first}, nil
}

func (f *scriptedFollow) Follow(_ context.Context, _ WorkIdentity, after string, waitMS int64) (TransferObservation, string, error) {
	f.afters, f.waits = append(f.afters, after), append(f.waits, waitMS)
	if len(f.pages) == 0 {
		return TransferObservation{}, "", errors.New("follow after the script ended")
	}
	page := f.pages[0]
	f.pages = f.pages[1:]
	if page.after != after {
		return TransferObservation{}, "", errors.New("follow passed cursor " + after + ", expected " + page.after)
	}
	return TransferObservation{State: page.state}, page.next, nil
}

// The integration download follows its job with one FollowWork call per
// answer: each call passes the cursor the previous one returned, an expired
// wait keeps the cursor, a gap starts again from the empty cursor, and the
// wait comes from the caller's deadline.
func TestDesktopIntegrationDownloadFollowsWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), testWait(t))
	defer cancel()
	transfer := &scriptedFollow{first: "unknown", pages: []followPage{
		{"", "pending", "c1"},
		{"c1", "running", "c2"},
		{"c2", "unchanged", "c2"},
		{"c2", "running", "c3"},
		{"c3", "gap", "c3"},
		{"", "running", "c4"},
		{"c4", "complete", "c5"},
	}}
	pin := PinnedDownload{URL: releaseAssetURL("v0.8.0", "opencode-0.8.0.msi"), SHA256: "aa", Bytes: 1, Label: "fixture"}
	deadline, _ := ctx.Deadline()
	budget := time.Until(deadline).Milliseconds()
	if _, err := downloadPinnedIntegration(ctx, pin, transfer, "desktop-follow"); err != nil {
		t.Fatal(err)
	}
	if transfer.submit != 1 || transfer.observes != 1 || len(transfer.pages) != 0 {
		t.Fatalf("submits %d, observes %d, unread pages %d", transfer.submit, transfer.observes, len(transfer.pages))
	}
	if want := []string{"", "c1", "c2", "c2", "c3", "", "c4"}; !slices.Equal(transfer.afters, want) {
		t.Fatalf("cursors %q, want %q", transfer.afters, want)
	}
	for _, wait := range transfer.waits {
		if wait <= 0 || wait > 30000 || wait > budget {
			t.Fatalf("follow waits %v ms, outside the caller's deadline", transfer.waits)
		}
	}
}

// A failure, an unknown identity and an older provider's unsupported answer
// reach the caller as errors at once.
func TestDesktopIntegrationDownloadFollowEnds(t *testing.T) {
	for _, state := range []string{"failed", "unknown", "unsupported"} {
		t.Run(state, func(t *testing.T) {
			transfer := &scriptedFollow{first: "running", pages: []followPage{{"", state, ""}}}
			pin := PinnedDownload{URL: releaseAssetURL("v0.8.0", "opencode-0.8.0.msi"), SHA256: "aa", Bytes: 1, Label: "fixture"}
			_, err := downloadPinnedIntegration(t.Context(), pin, transfer, "desktop-follow-end")
			if err == nil || transfer.submit != 0 || len(transfer.afters) != 1 {
				t.Fatalf("%s: err %v after %d follows and %d submits", state, err, len(transfer.afters), transfer.submit)
			}
		})
	}
}
