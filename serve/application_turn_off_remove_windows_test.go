//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"golang.org/x/sys/windows"
)

// placeRemovalImage places a copy of this test binary in an install-like
// integration folder, with the file "mode" beside it.
func placeRemovalImage(t *testing.T, mode string) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, "comfyui.exe")
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

// Turn off's removal admits the installed image as registration does: an
// unsigned image in the administrator-only folder whose manifest offers
// connection.remove is held, pinned on that folder's trust, and given
// --oa-connection-remove under its manifest's readiness deadline.
func TestTurnOffRemovalAdmitsTheInstalledImage(t *testing.T) {
	run, root := newIntegrationRun(t)
	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, "comfyui.exe")
	manifest := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "comfyui", Title: "ComfyUI",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 3000},
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{
			{Name: integrationConnectionUpdate, Class: appmodel.CommandClassEdit},
			{Name: integrationConnectionRemove, Class: appmodel.CommandClassDestroy}}}})
	if err := os.WriteFile(program, manifestPE(manifest, true), 0o600); err != nil {
		t.Fatal(err)
	}
	given := 0
	saved := connectionRemoveRun
	t.Cleanup(func() { connectionRemoveRun = saved })
	connectionRemoveRun = func(ctx context.Context, image oasetup.OwnedApplicationImage, binding ownedApplicationBinding, args []string) error {
		given++
		defer image.Close()
		if err := image.Admit(ctx); err != nil {
			t.Errorf("the held image does not admit: %v", err)
		}
		if _, ok := ctx.Deadline(); !ok || !oasetup.SamePrograms(image.Program, program) || len(args) != 1 || args[0] != "--oa-connection-remove" || binding.account != run.d.owner {
			t.Errorf("the removal was given %q %q for %s", image.Program, args, binding.account)
		}
		return nil
	}
	var logged bytes.Buffer
	savedLog := slog.Default()
	t.Cleanup(func() { slog.SetDefault(savedLog) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	host := &applicationsHost{directory: run.d}
	if err := host.removeEntry(t.Context(), "comfyui"); err != nil || given != 1 {
		t.Fatalf("removal: %v, %d starts", err, given)
	}
	slog.SetDefault(savedLog)
	placed, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(placed)
	if !strings.Contains(logged.String(), "sha256="+hex.EncodeToString(sum[:])) {
		t.Errorf("the removal's log line names no image SHA-256: %s", logged.String())
	}
	writeUnsignedImage(t, program, "ComfyUI", true)
	if err := host.removeEntry(t.Context(), "comfyui"); !errors.Is(err, errNoConnectionRemove) || given != 1 {
		t.Fatalf("an image offering no connection.remove: %v, %d starts", err, given)
	}
	// An image registration would refuse the app's protected name is not
	// started either.
	if err := os.WriteFile(program, manifestPE(manifest, true), 0o600); err != nil {
		t.Fatal(err)
	}
	placement := machinePlacementCheck
	t.Cleanup(func() { machinePlacementCheck = placement })
	machinePlacementCheck = func(string) error { return errors.New("the stand-in folder is not machine-owned") }
	if err := host.removeEntry(t.Context(), "comfyui"); !errors.Is(err, errRemovalNotAdmitted) || given != 1 {
		t.Fatalf("an image without the app's name: %v, %d starts", err, given)
	}
}

// The removal starts the image once with --oa-connection-remove through
// the real held start in this desktop session: an image that ends with 0
// removed its entry, one that ends with 1 fails with its stderr, and one
// that never ends is stopped at the limit and fails.
func TestTurnOffRemovalStartsTheInstalledImage(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	desktop, err := messageStartNativeSession()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ok", "fail", "hang"} {
		t.Run(mode, func(t *testing.T) {
			program := placeRemovalImage(t, mode)
			folder := filepath.Dir(program)
			image := oasetup.OwnedApplicationImage{Program: program, Pinned: true, Recheck: func(context.Context) error { return nil }, Close: func() error { return nil }}
			binding := ownedApplicationBinding{application: "comfyui", account: user.User.Sid.String(), desktop: desktop}
			ctx := t.Context()
			cancel := func() {}
			if mode == "hang" {
				// The image's own limit: the test's context, ended once the
				// image has started.
				ctx, cancel = context.WithCancel(ctx)
				go func() {
					for ctx.Err() == nil {
						if _, err := os.Stat(filepath.Join(folder, "pid")); err == nil {
							cancel()
							return
						}
						time.Sleep(hostTestFilePollInterval)
					}
				}()
			}
			defer cancel()
			err := runConnectionRemove(ctx, image, binding, []string{integrationConnectionRemoveArgument})
			switch mode {
			case "ok":
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(folder, "removed")); err != nil {
					t.Fatalf("the image did not run its removal: %v", err)
				}
			case "fail":
				if err == nil || !strings.Contains(err.Error(), "ended with code 1") || !strings.Contains(err.Error(), "read-only") {
					t.Fatalf("a failing removal: %v", err)
				}
				// The error output is kept to its first 2 KiB, on one line.
				if text := err.Error(); strings.Contains(text, "\n") || len(text) > removeOutputKept*2+200 || !strings.Contains(text, `read-only\n`) {
					t.Fatalf("a failing removal's error is not one bounded line: %d bytes", len(text))
				}
			case "hang":
				if err == nil || !strings.Contains(err.Error(), "did not end in time") {
					t.Fatalf("a removal that never ends: %v", err)
				}
				raw, rerr := os.ReadFile(filepath.Join(folder, "pid"))
				if rerr != nil {
					t.Fatalf("the hanging image never started: %v", rerr)
				}
				pid, _ := strconv.Atoi(string(raw))
				if h, oerr := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)); oerr == nil {
					event, _ := windows.WaitForSingleObject(h, 0)
					windows.CloseHandle(h)
					if event != windows.WAIT_OBJECT_0 {
						t.Fatalf("the stopped removal's process %d still runs", pid)
					}
				}
			}
		})
	}
}
