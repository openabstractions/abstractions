//go:build windows

package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clicommand "github.com/openabstractions/abstractions/serve/command"
	"golang.org/x/sys/windows"
)

func holdPresenterObject(t *testing.T, name string) {
	t.Helper()
	handle, err := clicommand.CreateClaim(name)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	t.Cleanup(func() { windows.CloseHandle(handle) })
}

// A presenter claim of another account, or one whose owner cannot be read,
// never counts as this account's presenter: the supervisor starts this
// account's own and logs each case once. The account's own claim, and the
// earlier claim an older presenter of this account holds, count.
func TestSupervisorStartsPresenterBesideAnotherAccountsClaim(t *testing.T) {
	endpoint := fmt.Sprintf("%s/%d/%d", t.Name(), os.Getpid(), endpointSeq.Add(1))
	account, err := clicommand.CurrentAccount()
	if err != nil {
		t.Fatal(err)
	}
	if (oasetup.PresenterClaims{Endpoint: endpoint}).Alive() {
		t.Fatal("no claim exists, yet a presenter counts as running")
	}
	holdPresenterObject(t, clicommand.EarlierQuestionPresenterClaim(endpoint))
	if !(oasetup.PresenterClaims{Endpoint: endpoint}).Alive() {
		t.Fatal("this account's earlier presenter claim does not count")
	}
	holdPresenterObject(t, clicommand.QuestionPresenterClaim(account, endpoint))
	for _, owner := range []clicommand.ClaimOwner{clicommand.ClaimForeign, clicommand.ClaimUnreadable} {
		var lines []string
		claims := oasetup.PresenterClaims{
			Endpoint: endpoint,
			Owner:    func(string) clicommand.ClaimOwner { return owner },
			Logf:     func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) },
			Logged:   map[string]clicommand.ClaimOwner{},
		}
		f := &presenterFake{}
		claims.Running = func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.running }
		image := filepath.Join(t.TempDir(), oasetup.PresenterImage)
		ctx, cancel := context.WithCancel(t.Context())
		s := f.supervision(t, image, 6, cancel, nil)
		s.alive = claims.Alive
		s.run(ctx)
		cancel()
		// Over several checks with the claim still taken, the program
		// started beside it counts as running: exactly one start.
		if len(f.launches) != 1 {
			t.Fatalf("%s claims: %d starts, want 1", owner, len(f.launches))
		}
		if len(lines) != 2 || !strings.Contains(lines[0], owner.String()) || !strings.Contains(lines[1], owner.String()) {
			t.Fatalf("%s claims: want one line for each claim, got %q", owner, lines)
		}
	}
}

// A runtime whose presenter holds the claim but never asks for its
// questions logs that once; one that asked logs nothing.
func TestRuntimeLogsAPresenterThatNeverAsks(t *testing.T) {
	for _, asked := range []bool{false, true} {
		lines := make(chan string, 4)
		ctx, cancel := context.WithCancel(t.Context())
		watchPresenterHeard(ctx, 0, func() bool { return true }, func() bool { return asked }, func(f string, a ...any) { lines <- fmt.Sprintf(f, a...) })
		if !asked {
			select {
			case line := <-lines:
				if !strings.Contains(line, "has not asked") {
					t.Fatal(line)
				}
			case <-t.Context().Done():
				t.Fatal("no line for a presenter that never asked")
			}
		}
		cancel()
		select {
		case line := <-lines:
			t.Fatalf("asked=%t: extra line %q", asked, line)
		default:
		}
	}
}

// A claim name held by something else counts as unreadable: the
// supervisor starts this account's program once and counts it afterwards.
func TestSupervisorStartsOnePresenterBesideAClaimNameHeldBySomethingElse(t *testing.T) {
	endpoint := fmt.Sprintf("%s/%d/%d", t.Name(), os.Getpid(), endpointSeq.Add(1))
	account, err := clicommand.CurrentAccount()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{clicommand.QuestionPresenterClaim(account, endpoint), clicommand.EarlierQuestionPresenterClaim(endpoint)} {
		event, err := windows.CreateEvent(nil, 1, 0, windows.StringToUTF16Ptr(name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { windows.CloseHandle(event) })
	}
	f := &presenterFake{}
	claims := oasetup.PresenterClaims{Endpoint: endpoint, Running: func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.running }}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := f.supervision(t, filepath.Join(t.TempDir(), oasetup.PresenterImage), 6, cancel, nil)
	s.alive = claims.Alive
	s.run(ctx)
	if len(f.launches) != 1 {
		t.Fatalf("%d starts, want 1", len(f.launches))
	}
}
