//go:build windows

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	clicommand "github.com/openabstractions/abstractions/serve/command"
	"golang.org/x/sys/windows"
)

// claimLogLines captures this package's log lines and signals each one.
type claimLogLines struct {
	mu    sync.Mutex
	text  bytes.Buffer
	lines chan string
}

func (l *claimLogLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	l.text.Write(p)
	l.mu.Unlock()
	select {
	case l.lines <- string(p):
	default:
	}
	return len(p), nil
}

func captureLog(t *testing.T) *claimLogLines {
	t.Helper()
	lines := &claimLogLines{lines: make(chan string, 16)}
	previous := log.Writer()
	log.SetOutput(lines)
	t.Cleanup(func() { log.SetOutput(previous) })
	return lines
}

func testPresenterEndpoint(t *testing.T) string {
	return fmt.Sprintf("%s/%d/%d", t.Name(), os.Getpid(), time.Now().UnixNano())
}

func holdObject(t *testing.T, name string) func() {
	t.Helper()
	object, _ := windows.UTF16PtrFromString(name)
	handle, err := windows.CreateMutex(nil, false, object)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return func() { windows.CloseHandle(handle) }
}

func TestQuestionPresenterWaitsForEarlierPresenterOfThisAccount(t *testing.T) {
	const env = "OA_TEST_EARLIER_PRESENTER_CLAIM"
	if name := os.Getenv(env); name != "" {
		// The earlier presenter: hold the claim that names no account until
		// the parent signals the end event.
		release := holdObject(t, name)
		defer release()
		end, err := windows.OpenEvent(windows.SYNCHRONIZE, false, windows.StringToUTF16Ptr(name+".end"))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(end)
		fmt.Println("held")
		if _, err := windows.WaitForSingleObject(end, windows.INFINITE); err != nil {
			t.Fatal(err)
		}
		return
	}
	endpoint := testPresenterEndpoint(t)
	earlier := clicommand.EarlierQuestionPresenterClaim(endpoint)
	end, err := windows.CreateEvent(nil, 1, 0, windows.StringToUTF16Ptr(earlier+".end"))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(end)
	signal := func() { windows.SetEvent(end) }
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), env+"="+earlier)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer signal()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "held" {
		t.Fatalf("earlier presenter: %q %v", line, err)
	}
	logs := captureLog(t)
	type claimed struct {
		release  func()
		acquired bool
		err      error
	}
	done := make(chan claimed, 1)
	go func() {
		release, acquired, err := claimQuestionPresenter(endpoint)
		done <- claimed{release, acquired, err}
	}()
	for waiting := false; !waiting; {
		select {
		case line := <-logs.lines:
			waiting = strings.Contains(line, "starts when it exits")
		case got := <-done:
			if got.release != nil {
				got.release()
			}
			t.Fatalf("presenter did not wait for the earlier one: acquired=%t err=%v; log %s", got.acquired, got.err, logs.text.String())
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
	signal()
	var got claimed
	select {
	case got = <-done:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if got.err != nil || !got.acquired {
		t.Fatalf("after the earlier presenter exited: acquired=%t err=%v", got.acquired, got.err)
	}
	defer got.release()
	// Holding the earlier claim keeps an older presenter started later away.
	if owner := clicommand.ReadClaimOwner(earlier); owner != clicommand.ClaimOwn {
		t.Fatalf("earlier claim is %s after takeover; log %s", owner, logs.text.String())
	}
}

func TestQuestionPresenterPassesOverAnotherAccountsClaim(t *testing.T) {
	endpoint := testPresenterEndpoint(t)
	account, err := clicommand.CurrentAccount()
	if err != nil {
		t.Fatal(err)
	}
	defer holdObject(t, clicommand.QuestionPresenterClaim(account, endpoint))()
	defer holdObject(t, clicommand.EarlierQuestionPresenterClaim(endpoint))()
	for _, owner := range []clicommand.ClaimOwner{clicommand.ClaimForeign, clicommand.ClaimUnreadable} {
		previous := presenterObjectOwner
		presenterObjectOwner = func(string) clicommand.ClaimOwner { return owner }
		logs := captureLog(t)
		release, acquired, err := claimQuestionPresenter(endpoint)
		presenterObjectOwner = previous
		if err != nil || !acquired {
			t.Fatalf("%s claims kept this account's presenter away: acquired=%t err=%v", owner, acquired, err)
		}
		release()
		if text := logs.text.String(); strings.Count(text, owner.String()) != 2 {
			t.Fatalf("%s claims: want one line for each claim, log %q", owner, text)
		}
	}
}

// A claim name held by something else counts as unreadable: the question
// program logs it and runs beside it.
func TestQuestionPresenterRunsBesideAClaimNameHeldBySomethingElse(t *testing.T) {
	endpoint := testPresenterEndpoint(t)
	account, err := clicommand.CurrentAccount()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{clicommand.QuestionPresenterClaim(account, endpoint), clicommand.EarlierQuestionPresenterClaim(endpoint)} {
		event, err := windows.CreateEvent(nil, 1, 0, windows.StringToUTF16Ptr(name))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(event)
	}
	logs := captureLog(t)
	release, acquired, err := claimQuestionPresenter(endpoint)
	if err != nil || !acquired {
		t.Fatalf("acquired=%t err=%v", acquired, err)
	}
	release()
	if text := logs.text.String(); strings.Count(text, clicommand.ClaimUnreadable.String()) != 2 {
		t.Fatalf("want one line for each claim, log %q", text)
	}
}
