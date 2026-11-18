package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	asks "github.com/openabstractions/abstraction-asks/go"
	rawcas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A runtime that stops while another writer holds the registrations' lock
// ends the applications start: the start returns, the files are as they
// were, and the next start writes the marks the stopped one could not.
func TestApplicationsStartEndsWhenTheRuntimeStopsUnderTheLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := t.TempDir()
		allow := func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }
		first, err := openTestApplications(state, "acct", allow)
		if err != nil {
			t.Fatal(err)
		}
		program := filepath.Join(t.TempDir(), "editor.exe")
		mark := newSelfMark(program, asks.Publisher{})
		editor := wire.ApplicationDescriptor{Name: "editor", Program: program, Title: "Editor", StartGuidance: "Open"}
		if r := first.addDescriptor(t.Context(), editor, &mark); r.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(r)
		}
		dir := filepath.Join(state, "applications")
		selfPath, descriptorsPath := filepath.Join(dir, selfRegisteredFile), filepath.Join(dir, "descriptors.json")
		selfBefore, _ := os.ReadFile(selfPath)
		descriptorsBefore, _ := os.ReadFile(descriptorsPath)
		if !bytes.Contains(selfBefore, []byte(`"editor"`)) {
			t.Fatalf("the fixture holds no waiting mark: %s", selfBefore)
		}

		held, release, holderDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			holderDone <- rawcas.ChangeLimitContext(t.Context(), descriptorsPath, 600*1024, func(current []byte) ([]byte, error) {
				close(held)
				<-release
				return current, nil
			})
		}()
		<-held

		runtime, stop := context.WithCancel(t.Context())
		started := make(chan error, 1)
		go func() {
			_, err := openApplications(runtime, state, "acct", allow, admitEveryImage)
			started <- err
		}()
		synctest.Wait()
		select {
		case err := <-started:
			t.Fatalf("the start ended while the lock was held and the runtime ran: %v", err)
		default:
		}
		stop()
		if err := <-started; err == nil {
			t.Fatal("the start the runtime stopped reported success")
		}
		if now, _ := os.ReadFile(selfPath); !bytes.Equal(now, selfBefore) {
			t.Fatalf("the stopped start changed the marks:\n%s\nthen\n%s", selfBefore, now)
		}
		if now, _ := os.ReadFile(descriptorsPath); !bytes.Equal(now, descriptorsBefore) {
			t.Fatal("the stopped start changed the descriptors")
		}
		close(release)
		if err := <-holderDone; err != nil {
			t.Fatal(err)
		}

		next, err := openApplications(t.Context(), state, "acct", allow, admitEveryImage)
		if err != nil {
			t.Fatalf("the next start: %v", err)
		}
		if _, waiting := next.unconfirmed["editor"]; waiting || next.descriptors["editor"].Program != program {
			t.Fatalf("the next start did not register the waiting entry: %+v", next.unconfirmed)
		}
		if now, _ := os.ReadFile(selfPath); bytes.Equal(now, selfBefore) {
			t.Fatal("the next start did not write the marks")
		}
	})
}

// A connection mark that an earlier version kept in self-registered.json
// moves to connections.json at start. A runtime that stops while that move
// waits on connections.json leaves the mark on disk, and the next start
// reads the app connected.
func TestMarkMoveStoppedBetweenFilesKeepsTheAppConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := t.TempDir()
		allow := func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }
		dir := filepath.Join(state, "applications")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		mark := *turnOnRecord(10).Mark
		raw, err := encodeSelfFile(map[string]selfMark{"agent": mark}, nil)
		if err != nil {
			t.Fatal(err)
		}
		selfPath, connectionsPath := filepath.Join(dir, selfRegisteredFile), filepath.Join(dir, connectionsFile)
		if err := os.WriteFile(selfPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		held, release, holderDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			holderDone <- rawcas.ChangeLimitContext(t.Context(), connectionsPath, connectionsLimit, func(current []byte) ([]byte, error) {
				close(held)
				<-release
				return current, nil
			})
		}()
		<-held
		runtime, stop := context.WithCancel(t.Context())
		started := make(chan error, 1)
		go func() {
			_, err := openApplications(runtime, state, "acct", allow, admitEveryImage)
			started <- err
		}()
		synctest.Wait()
		stop()
		<-started
		close(release)
		if err := <-holderDone; err != nil {
			t.Fatal(err)
		}

		next, err := openApplications(t.Context(), state, "acct", allow, admitEveryImage)
		if err != nil {
			t.Fatal(err)
		}
		if m, ok := next.unconfirmed["agent"]; !ok || !connectionMark(m) {
			t.Fatalf("the app lost its connection mark: %+v", next.unconfirmed)
		}
		if r := next.readConnections(t.Context())["agent"]; r.Mark == nil {
			t.Fatal("connections.json holds no mark after the next start")
		}
	})
}
