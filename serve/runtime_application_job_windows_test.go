//go:build windows

package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	"golang.org/x/sys/windows"
)

func TestApplicationEngineJobProvesTheBoundChild(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("native loopback proof is unavailable")
	}
	owner := httptest.NewServer(nil)
	defer owner.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peer, err := enginehttp.InspectListener(ctx, owner.URL)
	if err != nil {
		t.Fatal(err)
	}
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := self.Account()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var query windows.Handle
	defer func() {
		if query != 0 {
			windows.CloseHandle(query)
		}
	}()
	child, err := supervision.Start(ctx, supervision.Options{
		Executable: exe, Args: []string{"-test.run=^TestGatewayEngineProcess$"},
		Env: append(os.Environ(), "OA_GATEWAY_ENGINE_FIXTURE="+home), Stdin: reader,
		BeforeRun: func(handle uintptr) error { query = windows.Handle(handle); return nil }, ForceTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer writer.Close()
	var base string
	eventually(t, 5*time.Second, "supervised fixture engine listener", func() bool {
		raw, err := os.ReadFile(filepath.Join(home, "ready"))
		base = string(raw)
		return err == nil && base != ""
	})
	enginePeer, err := enginehttp.InspectListener(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := engineProcessOf(enginePeer, account)
	if err != nil {
		t.Fatal(err)
	}
	job, err := duplicateApplicationEngineJob(peer, account, int64(query))
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	if err := job.contains(listener); err != nil {
		t.Fatalf("the bound listener was outside the app's job: %v", err)
	}
	ownerProcess, err := engineProcessOf(peer, account)
	if err != nil {
		t.Fatal(err)
	}
	if err := job.contains(ownerProcess); !errors.Is(err, identity.ErrNotProven) {
		t.Fatalf("an unrelated listener received job proof: %v", err)
	}
}
