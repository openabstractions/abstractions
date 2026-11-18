//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// installerTransaction holds a test-owned mutex with the name the installer
// check reads, as Windows Installer holds its transaction mutex.
type installerTransaction struct {
	release chan struct{}
	done    chan struct{}
	ready   chan error
}

func beginInstallerTransaction(t *testing.T) *installerTransaction {
	t.Helper()
	name := installerExecuteMutex
	tx := &installerTransaction{release: make(chan struct{}), done: make(chan struct{}), ready: make(chan error, 1)}
	go func() {
		defer close(tx.done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ptr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			tx.ready <- err
			return
		}
		handle, err := windows.CreateMutex(nil, true, ptr)
		if err != nil {
			tx.ready <- err
			return
		}
		tx.ready <- nil
		<-tx.release
		_ = windows.ReleaseMutex(handle)
		_ = windows.CloseHandle(handle)
	}()
	if err := <-tx.ready; err != nil {
		t.Fatal(err)
	}
	return tx
}

func (tx *installerTransaction) end() {
	close(tx.release)
	<-tx.done
}

func TestIntegrationDiscoveryHoldsRegistrationDuringInstallerTransaction(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := placeIntegration(t, run, root)
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the integration did not register")
	}
	rechecked := make(chan struct{}, 4)
	run.d.integrationRecheck = func() {
		select {
		case rechecked <- struct{}{}:
		default:
		}
	}
	tx := beginInstallerTransaction(t)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the registration was removed during an installer transaction")
	}
	// The transaction ends and the folder does not come back: the next pass
	// removes the registration.
	tx.end()
	select {
	case <-rechecked:
	case <-testWait(t):
		t.Fatal("discovery did not look again after the transaction ended")
	}
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); ok {
		t.Fatal("an uninstalled integration stayed registered after the transaction ended")
	}
}

func TestIntegrationDiscoveryKeepsRegistrationWhenInstallerStateUnknown(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := placeIntegration(t, run, root)
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the integration did not register")
	}
	saved := installerExecuteMutex
	installerExecuteMutex = `Local\`
	t.Cleanup(func() { installerExecuteMutex = saved })
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the registration was removed while the installer state was unknown")
	}
}

func TestIntegrationDiscoveryRemovesRegistrationWhenInstallerMutexIsUnheld(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := placeIntegration(t, run, root)
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the integration did not register")
	}
	ptr, err := windows.UTF16PtrFromString(installerExecuteMutex)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateMutex(nil, false, ptr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(handle) })
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); ok {
		t.Fatal("an uninstalled integration stayed registered with an unheld installer mutex")
	}
}

// A transaction whose installer died says nothing about its files: the
// registration stays, both when discovery finds the mutex abandoned and when
// it was already waiting for it.
func TestIntegrationDiscoveryKeepsRegistrationAfterAnAbandonedTransaction(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		run, root := newIntegrationRun(t)
		folder := placeIntegration(t, run, root)
		run.d.discoverIntegrations(run.ctx)
		rechecked := make(chan struct{}, 1)
		run.d.integrationRecheck = func() { rechecked <- struct{}{} }
		ptr, err := windows.UTF16PtrFromString(installerExecuteMutex)
		if err != nil {
			t.Fatal(err)
		}
		owned, die := make(chan error, 1), make(chan struct{})
		// A thread of its own, so its end abandons the mutex. The end of a
		// locked goroutine keeps the thread when it is the process's first.
		thread, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("CreateThread").Call(0, 0, windows.NewCallback(func(uintptr) uintptr {
			_, err := windows.CreateMutex(nil, true, ptr)
			owned <- err
			<-die
			return 0
		}), 0, 0, 0)
		if thread == 0 {
			t.Fatal(err)
		}
		defer windows.CloseHandle(windows.Handle(thread))
		if err := <-owned; err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(folder); err != nil {
			t.Fatal(err)
		}
		if waiting {
			run.d.discoverIntegrations(run.ctx)
			close(die)
			for run.d.integrationUpdateWaiting("comfyui") {
				if t.Context().Err() != nil {
					t.Fatal("the wait for the dead installer did not end")
				}
				runtime.Gosched()
			}
			select {
			case <-rechecked:
				t.Fatal("discovery looked again after an abandoned transaction")
			default:
			}
		} else {
			close(die)
			if _, err := windows.WaitForSingleObject(windows.Handle(thread), windows.INFINITE); err != nil {
				t.Fatal(err)
			}
			decision := integrationRemovalCheck(run.ctx)
			if decision.remove || !errors.Is(decision.cause, errInstallerAbandoned) {
				t.Fatalf("an abandoned transaction read %+v", decision)
			}
		}
		if _, _, ok := run.entry(); !ok {
			t.Fatal("the registration was removed after an abandoned transaction")
		}
	}
}

// The runtime's end stops the wait without another discovery pass.
func TestIntegrationTransactionWaitEndsWithTheRuntime(t *testing.T) {
	run, _ := newIntegrationRun(t)
	tx := beginInstallerTransaction(t)
	defer tx.end()
	ctx, cancel := context.WithCancel(run.ctx)
	decision := integrationRemovalCheck(ctx)
	if decision.wait == nil {
		t.Fatalf("a running transaction read %+v", decision)
	}
	cancel()
	if err, ended := <-decision.wait; ended {
		t.Fatalf("a cancelled wait told an end: %v", err)
	}
}

// An update can put the folder back, or the app can register again, after
// discovery saw the folder missing. Neither registration is removed.
func TestIntegrationRemovalChecksAgainBeforeItRemoves(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := placeIntegration(t, run, root)
	run.d.discoverIntegrations(run.ctx)
	revision, program := run.d.registeredRevisions(run.ctx)["comfyui"], run.d.registeredPrograms(run.ctx)["comfyui"]
	if revision == "" || program == "" {
		t.Fatal("the integration did not register")
	}
	if err := run.d.removeUninstalledIntegration(run.ctx, "comfyui", program, revision); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := run.entry(); !ok {
		t.Fatal("a registration was removed while its folder exists")
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if err := run.d.removeUninstalledIntegration(run.ctx, "comfyui", program, strings.Repeat("0", len(revision))); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := run.entry(); !ok {
		t.Fatal("a newer registration was removed for an older one")
	}
	if err := run.d.removeUninstalledIntegration(run.ctx, "comfyui", program, revision); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("an uninstalled integration stayed registered")
	}
}
