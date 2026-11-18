package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func signedRuntimeImageFixture(t *testing.T) (string, identity.Code, string) {
	t.Helper()
	git := filepath.Join(os.Getenv("ProgramFiles"), "Git", "cmd", "git.exe")
	data, err := os.ReadFile(git)
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("the signed Git for Windows fixture is unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "signed-runtime.exe")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	code, proof, key, err := identity.VerifyFilePublisher(name, nil)
	if err != nil || proof != identity.ProofBound || !code.Trusted || code.Catalog || key == "" {
		t.Fatalf("embedded fixture publisher missing, proof %v, key %q, error %v", proof, key, err)
	}
	return name, code, key
}

func TestRunningImageSignerHoldsCurrentImageThroughReadback(t *testing.T) {
	name, want, wantKey := signedRuntimeImageFixture(t)
	moved := filepath.Join(filepath.Dir(name), "moved.exe")
	reads := 0
	held, key, err := oasetup.HoldRunningImageSigner(t.Context(), func() (string, error) {
		reads++
		if reads == 2 {
			if f, err := os.OpenFile(name, os.O_WRONLY, 0); err == nil {
				f.Close()
				t.Error("the signer hold allowed a writer during readback")
			}
			if err := os.Rename(name, moved); err == nil {
				t.Error("the signer hold allowed the image name to move during readback")
			}
		}
		return name, nil
	}, false)
	if err != nil || held == nil {
		t.Fatalf("held signed image unavailable, reads %d, error %v", reads, err)
	}
	defer held.Close()
	if reads != 2 || key != wantKey || held.Code != want || held.Proof != identity.ProofBound {
		t.Fatalf("held signer differs, reads %d, key %q, code %+v, proof %v", reads, key, held.Code, held.Proof)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name, moved); err != nil {
		t.Fatalf("released fixture image could not move: %v", err)
	}
}

func TestRunningImageSignerRefusesChangedReportedName(t *testing.T) {
	name, _, _ := signedRuntimeImageFixture(t)
	newName := filepath.Join(filepath.Dir(name), "different.exe")
	reads := 0
	held, key, err := oasetup.HoldRunningImageSigner(t.Context(), func() (string, error) {
		reads++
		if reads == 1 {
			return name, nil
		}
		return newName, nil
	}, false)
	if held != nil {
		defer held.Close()
	}
	if err == nil || held != nil || key != "" || reads != 2 {
		t.Fatalf("changed image name supplied proof, reads %d, key %q, error %v", reads, key, err)
	}
	if err := os.Rename(name, newName); err != nil {
		t.Fatalf("refusal left the fixture image held: %v", err)
	}
}

func TestRunningImageSignerRefusesLinkedImageName(t *testing.T) {
	name, _, _ := signedRuntimeImageFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	makeJunction(t, link, filepath.Dir(name))
	held, key, err := oasetup.HoldRunningImageSigner(t.Context(), func() (string, error) {
		return filepath.Join(link, filepath.Base(name)), nil
	}, false)
	if held != nil {
		defer held.Close()
	}
	if !errors.Is(err, fileid.ErrLink) || held != nil || key != "" {
		t.Fatalf("linked image name supplied proof, key %q, error %v", key, err)
	}
}

func TestRunningImageSignerRefusesTheUnsignedTestProcess(t *testing.T) {
	name, err := oasetup.CurrentImageName()
	if err != nil || name == "" {
		t.Fatalf("current test image unavailable: %v", err)
	}
	_, proof, key, err := identity.VerifyFilePublisher(name, nil)
	if err != nil || proof != identity.ProofUnsigned || key != "" {
		t.Fatalf("unsigned test image fixture unavailable, proof %v, key %q, error %v", proof, key, err)
	}
	if signer, ok := readRuntimeSigner(); ok || signer != "" {
		t.Fatalf("the running unsigned image supplied a signer %q", signer)
	}
	held, key, err := oasetup.HoldRunningImageSigner(t.Context(), oasetup.CurrentImageName, false)
	if held != nil || key != "" || err == nil {
		t.Fatalf("a signer-only caller accepted an unsigned occurrence: hold %v, key %q, error %v", held, key, err)
	}
	calls := 0
	changedName := filepath.Join(t.TempDir(), "changed.exe")
	held, key, err = oasetup.HoldRunningImageSigner(t.Context(), func() (string, error) {
		calls++
		if calls == 1 {
			return name, nil
		}
		return changedName, nil
	}, true)
	if held != nil || key != "" || err == nil {
		t.Fatalf("changed unsigned occurrence allowed fallback: hold %v, key %q, error %v", held, key, err)
	}
	reported := name
	held, key, err = oasetup.HoldRunningImageSigner(t.Context(), func() (string, error) { return reported, nil }, true)
	if held == nil || key != "" || err != nil || held.Proof != identity.ProofUnsigned || held.Signed {
		t.Fatalf("preview lost its held unsigned occurrence: hold %v, key %q, error %v", held, key, err)
	}
	defer held.Close()
	if err := held.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	reported = changedName
	if err := held.Recheck(t.Context()); err == nil {
		t.Fatal("the retained unsigned proof accepted a changed name before effect")
	}
}

// copyTestImage copies this test binary to path.
func copyTestImage(t *testing.T, path string) {
	t.Helper()
	self := testProgram(t)
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// Move the exact running fixture image as Windows Installer does. Exercise the
// supervised runtime and its control pipe with distinct private state and endpoints.
func TestRuntimeImageWatchSeesItsImageMovedAside(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
	}{
		{name: "removed"},
		{name: "replaced", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, args := isolatedRuntime(t)
			image := filepath.Join(t.TempDir(), "openabstractions.exe")
			standby := t.TempDir()
			copyTestImage(t, image)
			pending := filepath.Join(standby, "replacement.exe")
			if tc.replace {
				copyTestImage(t, pending)
			}
			cmd := exec.CommandContext(t.Context(), image, "-test.run=^TestSupervisedProcessHelper$")
			cmd.Env = helperEnv("runtime", args)
			var diagnostics bytes.Buffer
			cmd.Stderr = &diagnostics
			control, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var exitErr error
			done := make(chan struct{})
			go func() {
				exitErr = cmd.Wait()
				close(done)
			}()
			defer func() {
				cmd.Process.Kill()
				<-done
			}()
			line, err := awaitReadiness(stdout, nil, time.Until(testWaitDeadline(t)))
			if err != nil || line != "READY 1\n" {
				t.Fatalf("runtime readiness = %q, %v", line, err)
			}
			if err := os.Rename(image, filepath.Join(standby, "64ae4f.rbf")); err != nil {
				t.Fatal(err)
			}
			if tc.replace {
				if err := os.Rename(pending, image); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
				var exit *exec.ExitError
				if !errors.As(exitErr, &exit) || exit.ExitCode() != 1 ||
					!strings.Contains(diagnostics.String(), errRuntimeImageReplaced.Error()) {
					t.Fatalf("supervised exit = %v, diagnostics %q", exitErr, diagnostics.String())
				}
			case <-time.After(8 * time.Second):
				t.Fatal("supervised runtime did not stop after the directory event")
			}
		})
	}
}

func TestRuntimeImageWatchArmsBeforeStartupRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openabstractions.exe")
	moved := filepath.Join(t.TempDir(), "retired.exe")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	var moveErr error
	w := runtimeImageWatch{launched: path, current: func() (string, error) {
		reads++
		if reads == 1 {
			// Model a move after the first image result was obtained, before
			// the startup check returns or the event loop can consume it.
			moveErr = os.Rename(path, moved)
			return path, nil
		}
		return moved, nil
	}}
	source, err := w.arm()
	if err != nil || moveErr != nil || source == nil {
		t.Fatalf("could not arm native fixture: arm %v, move %v, source %v", err, moveErr, source)
	}
	defer source.Close()
	if source.Mechanism() != watch.DirsDeclared() {
		t.Fatalf("fixture uses %s, want native notifications", source.Mechanism())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := w.run(ctx, source); !errors.Is(err, errRuntimeImageReplaced) || reads != 2 {
		t.Fatalf("startup and move reported %v after %d reads", err, reads)
	}
}

func TestRuntimeImageWatchChecksRootLossOnce(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "launch")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "openabstractions.exe")
	reads := 0
	w := runtimeImageWatch{launched: path, current: func() (string, error) {
		reads++
		return path, nil
	}}
	source, err := w.arm()
	if err != nil || source == nil {
		t.Fatalf("could not arm root fixture: %v", err)
	}
	defer source.Close()
	if source.Mechanism() != watch.DirsDeclared() {
		t.Fatalf("fixture uses %s, want native notifications", source.Mechanism())
	}
	if err := os.Rename(root, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := w.run(ctx, source); err != nil || !errors.Is(source.Err(), watch.ErrRootGone) || reads != 2 {
		t.Fatalf("root loss returned %v, source %v, reads %d", err, source.Err(), reads)
	}
}

func TestRuntimeImageWatchQuietForOneMinute(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "openabstractions.exe")
	reads := 0
	w := runtimeImageWatch{launched: path, current: func() (string, error) {
		reads++
		return path, nil
	}}
	source, err := w.arm()
	if err != nil || source == nil {
		t.Fatalf("could not arm quiet fixture: %v", err)
	}
	defer source.Close()
	if source.Mechanism() != watch.DirsDeclared() {
		t.Fatalf("fixture uses %s, want native notifications", source.Mechanism())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := w.run(ctx, source); err != nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || reads != 1 {
		t.Fatalf("quiet watch returned %v, context %v, reads including startup %d", err, ctx.Err(), reads)
	}
}

func TestRuntimeImageWatchChecksStartupWithoutFolder(t *testing.T) {
	launched := filepath.Join(t.TempDir(), "gone", "openabstractions.exe")
	moved := filepath.Join(t.TempDir(), "retired.exe")
	reads := 0
	w := runtimeImageWatch{launched: launched, current: func() (string, error) {
		reads++
		return moved, nil
	}}
	source, err := w.arm()
	if source != nil || !errors.Is(err, errRuntimeImageReplaced) || reads != 1 {
		t.Fatalf("startup with no folder had source %v, error %v and %d reads", source, err, reads)
	}
}
