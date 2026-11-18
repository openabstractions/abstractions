package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// unopenedAsks composes the asks at a start with configured rights, before
// the Book is compared with them.
func unopenedAsks(t *testing.T, options runtimeFlags) (*runtimeAsks, *rights.DecisionPolicy, *[]error) {
	t.Helper()
	policy, err := composeRights(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	var reported []error
	questions, err := composeAsks(options, policy, func(err error) { reported = append(reported, err) })
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(policy.policy.BoxOwnApplications())); err != nil {
		t.Fatal(err)
	}
	return questions, policy.policy, &reported
}

func replaceEpoch(t *testing.T, read func(context.Context, *rights.DecisionPolicy) (string, error)) {
	t.Helper()
	saved := decisionEpoch
	decisionEpoch = read
	t.Cleanup(func() { decisionEpoch = saved })
}

func asksTakeAQuestion(t *testing.T, a *runtimeAsks) {
	t.Helper()
	if _, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{}); err != nil {
		t.Fatalf("the Book takes no question after the opening: %v", err)
	}
}

// An epoch read slower than the rights read budget still opens the Book
// at the same start: the opening reads within its own time.
func TestASlowFirstEpochReadStillOpensTheBook(t *testing.T) {
	options, _ := isolatedRuntime(t)
	a, policy, reported := unopenedAsks(t, options)
	var reads atomic.Int32
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		if reads.Add(1) == 1 {
			// Longer than rights.DecisionReadBudget, as at a cold logon.
			time.Sleep(rights.DecisionReadBudget + 100*time.Millisecond)
		}
		return p.DecisionEpochContext(ctx)
	})
	a.openAfterRights(t.Context(), policy, false)
	asksTakeAQuestion(t, a)
	if len(*reported) != 0 {
		t.Fatalf("a slow read was reported: %v", *reported)
	}
}

// A first epoch read that fails is tried again within the opening's time.
func TestAFailedFirstEpochReadIsTriedAgain(t *testing.T) {
	options, _ := isolatedRuntime(t)
	a, policy, _ := unopenedAsks(t, options)
	var reads atomic.Int32
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		if reads.Add(1) == 1 {
			return "", errors.New("the decisions file is busy")
		}
		return p.DecisionEpochContext(ctx)
	})
	a.openAfterRights(t.Context(), policy, false)
	asksTakeAQuestion(t, a)
}

// A Book file another process holds for a moment while it is kept aside
// for a new rights state is kept aside on a later try at the same start.
func TestABookHeldDuringTheSetAsideStillOpens(t *testing.T) {
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := asks.OpenApplicationBook(filepath.Join(state, "asks"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := earlier.OpenAfterRights(func() (string, error) { return "an-earlier-epoch", nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	a, policy, _ := unopenedAsks(t, options)
	path, err := syscall.UTF16PtrFromString(filepath.Join(state, "asks", asks.BookFileName))
	if err != nil {
		t.Fatal(err)
	}
	// No sharing: the rename that keeps the Book aside is refused while
	// this handle is open.
	held, err := syscall.CreateFile(path, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		if reads.Add(1) == 2 {
			syscall.CloseHandle(held)
		}
		return p.DecisionEpochContext(ctx)
	})
	t.Cleanup(func() { syscall.CloseHandle(held) })
	a.openAfterRights(t.Context(), policy, false)
	asksTakeAQuestion(t, a)
	if kept, _ := filepath.Glob(filepath.Join(state, "asks", asks.BookFileName+".bad-*")); len(kept) != 1 {
		t.Fatalf("the Book of the earlier rights state is not kept: %v", kept)
	}
}

// An epoch that never reads ends the opening when its time ends: the Book
// stays closed, the cause is reported, and the start goes on.
func TestAnEpochThatNeverReadsIsReportedAndTheStartGoesOn(t *testing.T) {
	restore := listen.SetIOIdle(rights.DecisionReadBudget)
	t.Cleanup(restore)
	options, _ := isolatedRuntime(t)
	a, policy, reported := unopenedAsks(t, options)
	replaceEpoch(t, func(context.Context, *rights.DecisionPolicy) (string, error) {
		return "", os.ErrPermission
	})
	a.openAfterRights(t.Context(), policy, false)
	if len(*reported) != 1 || !errors.Is((*reported)[0], os.ErrPermission) {
		t.Fatalf("the cause was not reported once: %v", *reported)
	}
	if _, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{}); err == nil {
		t.Fatal("a closed Book took a question")
	}
}
