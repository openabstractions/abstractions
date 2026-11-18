//go:build oa_identitytest && windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// The runtime's own rights (composeRights in an isolated state directory)
// decide for a real app process the runtime binds, as every in-process
// receiving service does through runtimeRights.Require. Windows' trust
// anchor is identity.IdentityTestTrust for the test's builds (see the rights
// module's publisher_subjects_windows_test.go for why).

var publisherAppPipes atomic.Int64

func publisherAppBuild(t *testing.T, self []byte, tag string) []byte {
	return append(append([]byte{}, self...), []byte("\x00oa-serve-publisher-build:"+tag)...)
}

func installPublisherApp(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	staged := path + ".new"
	if err := os.WriteFile(staged, data, 0o700); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for os.Rename(staged, path) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("install %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func connectPublisherApp(t *testing.T, path string) (*identity.Peer, func()) {
	t.Helper()
	name := fmt.Sprintf(`\\.\pipe\oa-serve-publisher-%d-%d`, os.Getpid(), publisherAppPipes.Add(1))
	n, _ := windows.UTF16PtrFromString(name)
	server, err := windows.CreateNamedPipe(n, windows.PIPE_ACCESS_DUPLEX,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path)
	cmd.Env = append(os.Environ(), publisherAppEnv+"="+name)
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(server)
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := windows.ConnectNamedPipe(server, nil)
		if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			err = nil
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the app did not connect")
	}
	at := time.Now()
	var read uint32
	if err := windows.ReadFile(server, make([]byte, 1), &read, nil); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() { once.Do(func() { windows.CloseHandle(server); cmd.Wait() }) }
	t.Cleanup(stop)
	binding, err := identity.Bind(identity.Handle(server), &identity.Options{ConnectedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := binding.Peer()
	if err != nil {
		t.Fatal(err)
	}
	return peer, stop
}

func TestRuntimeKeepsASignedAppsGrantAcrossUpdatesAndAsksAgainForAnotherPublisher(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	r.policy.OwnPublisher = func() (identity.Publisher, bool) { return identity.Publisher{}, false }
	type asked struct {
		subject   rwire.Subject
		publisher asks.Publisher
	}
	var questions []asked
	r.firstUse = func(_ context.Context, subject rwire.Subject, publisher func() asks.Publisher, action, resource string) string {
		questions = append(questions, asked{subject, publisher()})
		return ""
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	builds := map[string][]byte{}
	trust := map[string]identity.Code{}
	signed := identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Product: "Example Chat", OriginalName: "Chat.exe", Subject: "Example Software Ltd"}
	other := identity.Code{Organization: "Other Publisher Inc", CommonName: "Other Publisher Inc", Product: "Example Chat", OriginalName: "Chat.exe", Subject: "Other Publisher Inc"}
	for tag, code := range map[string]*identity.Code{"1.0": &signed, "1.1": &signed, "unsigned": nil, "other": &other} {
		data := publisherAppBuild(t, self, tag)
		builds[tag] = data
		if code != nil {
			sum := sha256.Sum256(data)
			trust[hex.EncodeToString(sum[:])] = *code
		}
	}
	identity.IdentityTestTrust(t, trust)

	const action, resource = "abstraction.router/route", "publisher-test-model"
	app := filepath.Join(t.TempDir(), "Example", "Chat.exe")
	installPublisherApp(t, app, builds["1.0"])
	require := func(peer *identity.Peer) string {
		err := r.Require(context.Background(), peer, action, resource)
		if err == nil {
			return "permitted"
		}
		var d interface{ DecisionOutcome() rwire.DecisionOutcome }
		if errors.As(err, &d) {
			return d.DecisionOutcome().String()
		}
		return "error: " + err.Error()
	}

	// First use: the person is asked, and answers Allow for the asking program.
	peer, stop := connectPublisherApp(t, app)
	if got := require(peer); got != "not_granted" || len(questions) != 1 || questions[0].publisher.Subject != "Example Software Ltd" {
		t.Fatalf("first use: %s, questions %+v", got, questions)
	}
	if err := r.policy.Set(questions[0].subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	if got := require(peer); got != "permitted" {
		t.Fatalf("after Allow: %s", got)
	}
	stop()
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	keyed := false
	for _, rule := range snapshot.Rules {
		if rule.Action == action && rule.Resource == resource {
			keyed = rule.Subject.Program == "publisher:Example Software Ltd;Example Software Ltd;;;/Example Chat;Chat.exe"
		}
	}
	if !keyed {
		t.Fatalf("the answer is not keyed on the publisher: %+v", snapshot.Rules)
	}

	// The same publisher's update keeps the answer; nobody is asked.
	installPublisherApp(t, app, builds["1.1"])
	peer, stop = connectPublisherApp(t, app)
	if got := require(peer); got != "permitted" || len(questions) != 1 {
		t.Fatalf("update 1.1: %s, questions %d", got, len(questions))
	}
	stop()

	// An unsigned program in its place gets nothing and is asked.
	installPublisherApp(t, app, builds["unsigned"])
	peer, stop = connectPublisherApp(t, app)
	if got := require(peer); got != "not_granted" || len(questions) != 2 {
		t.Fatalf("unsigned replacement: %s, questions %d", got, len(questions))
	}
	stop()

	// A build signed by another publisher gets nothing and is asked again,
	// naming its own publisher.
	installPublisherApp(t, app, builds["other"])
	peer, _ = connectPublisherApp(t, app)
	if got := require(peer); got != "not_granted" || len(questions) != 3 || questions[2].publisher.Subject != "Other Publisher Inc" {
		t.Fatalf("other publisher: %s, questions %+v", got, questions)
	}

	if _, err := rights.VerifyAuditLog(rights.AuditPathFor(r.path)); err != nil {
		t.Fatalf("audit: %v", err)
	}
}
