//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	"golang.org/x/sys/windows"
)

func TestVerifiedEngineDescentThroughLiveParent(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("native loopback proof is unavailable")
	}
	engine := startGatewayEngine(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	peer, err := enginehttp.InspectListener(ctx, engine.base)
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
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	checkDescent := func(account, program string) error {
		check, release, err := pinEngineDescent(ctx, peer, account, program)
		if err != nil {
			return err
		}
		defer release()
		return check()
	}
	if err := checkDescent(account, program); err != nil {
		t.Fatalf("a live parent of the listener was not proven: %v", err)
	}
	if err := checkDescent(account, engine.program); err == nil {
		t.Fatal("the listener itself supplied its own ancestor proof")
	}
	if err := checkDescent(account+"-different", program); !errors.Is(err, identity.ErrNotProven) {
		t.Fatalf("a different account supplied engine descent: %v", err)
	}
	child, err := engineProcessOf(peer, account)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := pinEngineProcess(child)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(pin)
	parent, err := identity.LauncherOf(peer, &identity.Options{SkipCodeSignature: true})
	if err != nil {
		t.Fatal(err)
	}
	found, err := earlierEngineParent(parent, child, account)
	if err != nil {
		t.Fatal(err)
	}
	child.StartTime = found.StartTime
	if _, err := earlierEngineParent(parent, child, account); !errors.Is(err, identity.ErrNoLauncher) {
		t.Fatalf("an equal creation time supplied engine descent: %v", err)
	}
}

func TestEngineDescentPinsRecheckAnExitedListener(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("native loopback proof is unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := self.Account()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var guard func() error
	var release func()
	if !t.Run("capture before exit", func(t *testing.T) {
		engine := startGatewayEngine(t)
		peer, err := enginehttp.InspectListener(ctx, engine.base)
		if err != nil {
			t.Fatal(err)
		}
		guard, release, err = pinEngineDescent(ctx, peer, account, program)
		if err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}
	defer release()
	if err := guard(); !errors.Is(err, identity.ErrPeerGone) {
		t.Fatalf("a listener that exited after capture retained proof: %v", err)
	}
}
