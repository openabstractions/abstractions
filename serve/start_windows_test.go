package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"golang.org/x/sys/windows"
)

type presenterErrorWriter struct{ err error }

func (w presenterErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestInstalledPresenterUsesSelectedSiblingAndGuardedShell(t *testing.T) {
	root := t.TempDir()
	server := filepath.Join(root, "openabstractions.exe")
	panel := filepath.Join(root, oasetup.PresenterImage)
	if err := os.WriteFile(panel, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ready", "absent", "foreign", "noshell", "stat-error",
		"invalid-output", "absent-invalid-output", "output-error", "launch-invalid-handle"} {
		t.Run(mode, func(t *testing.T) {
			selected := server
			if mode == "foreign" {
				selected = filepath.Join(root, "other", "openabstractions.exe")
			}
			stat := os.Lstat
			if mode == "absent" || mode == "absent-invalid-output" {
				stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
			}
			if mode == "stat-error" {
				stat = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
			}
			var calls [][]string
			var status bytes.Buffer
			var output io.Writer = &status
			switch mode {
			case "invalid-output", "absent-invalid-output", "launch-invalid-handle":
				output = presenterErrorWriter{&os.PathError{Op: "write", Path: "/dev/stdout", Err: windows.ERROR_INVALID_HANDLE}}
			case "output-error":
				output = presenterErrorWriter{io.ErrClosedPipe}
			}
			err := oasetup.ActivateWindowsPresenter(t.Context(), selected, func() (string, error) { return filepath.Join(root, "openabstractionsw.exe"), nil }, stat,
				func(image, dir string, args ...string) error {
					calls = append(calls, append([]string{image, dir}, args...))
					if mode == "noshell" {
						return oasetup.ErrNoShell
					}
					if mode == "launch-invalid-handle" {
						return windows.ERROR_INVALID_HANDLE
					}
					return nil
				}, output)
			switch mode {
			case "ready", "invalid-output":
				if err != nil || !reflect.DeepEqual(calls, [][]string{{panel, root, "--background"}}) {
					t.Fatal(err, calls)
				}
			case "absent":
				if err != nil || len(calls) != 0 || !strings.Contains(status.String(), "absent") {
					t.Fatal(err, calls, status.String())
				}
			case "absent-invalid-output":
				if err != nil || len(calls) != 0 {
					t.Fatal(err, calls)
				}
			case "output-error":
				if !errors.Is(err, io.ErrClosedPipe) || !reflect.DeepEqual(calls, [][]string{{panel, root, "--background"}}) {
					t.Fatal(err, calls)
				}
			case "launch-invalid-handle":
				if !errors.Is(err, windows.ERROR_INVALID_HANDLE) || !strings.Contains(err.Error(), "deferred") {
					t.Fatal(err)
				}
			case "noshell":
				if !errors.Is(err, oasetup.ErrNoShell) || !strings.Contains(err.Error(), "deferred") {
					t.Fatal(err)
				}
			default:
				if err == nil || len(calls) != 0 {
					t.Fatal(err, calls)
				}
			}
		})
	}
}

func TestPresenterInstallerCommandRetainsScopeAndRefusesExtraArguments(t *testing.T) {
	for _, scope := range []string{"user", "machine"} {
		request, err := oasetup.ServiceArguments([]string{"start-presenter", "--" + scope})
		if err != nil || request.Command != "start-presenter" || request.Scope != scope {
			t.Fatal(request, err)
		}
		command, loggedScope := oasetup.InstallerAction(request)
		if command != "start-presenter --"+scope || loggedScope != scope {
			t.Fatal(command, loggedScope)
		}
	}
	for _, args := range [][]string{{"start-presenter"}, {"start-presenter", "--other"}, {"start-presenter", "--user", "foreign.exe"}} {
		if _, err := oasetup.ServiceArguments(args); err == nil {
			t.Fatal("accepted arbitrary presenter command", args)
		}
	}
}

func TestWindowsActivationUsesOnlyOwnedInstalledPaths(t *testing.T) {
	absent := exitForStartTest(t, 1060)
	running := exitForStartTest(t, 1056)
	denied := exitForStartTest(t, 5)
	root := t.TempDir()
	twin := filepath.Join(root, "openabstractionsw.exe")
	if err := os.WriteFile(twin, nil, 0600); err != nil {
		t.Fatal(err)
	}
	sc := `C:\Windows\System32\sc.exe`
	for _, mode := range []string{"service", "running", "user", "context-missing", "denied", "missing", "upgrading", "virtualized", "noshell"} {
		t.Run(mode, func(t *testing.T) {
			var commands [][]string
			run := func(ctx context.Context, path string, args ...string) error {
				commands = append(commands, append([]string{path}, args...))
				switch len(commands) {
				case 1:
					if mode == "user" || mode == "virtualized" || mode == "noshell" {
						return absent
					}
					if mode == "denied" {
						return denied
					}
				case 2:
					if mode == "running" {
						return running
					}
				}
				return nil
			}
			var launched, shelled [][]string
			stat := os.Stat
			if mode == "missing" {
				stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
			}
			refusal := func() error { return nil }
			if mode == "upgrading" {
				refusal = func() error { return oasetup.UpgradeRefusal(oasetup.ErrUpgradeInProgress) }
			}
			instance := "OpenAbstractionsSupervisor_123"
			if mode == "context-missing" {
				instance = ""
			}
			var reasons []string
			err := activateWindows(context.Background(), windowsActivation{
				instance: instance, sc: sc, run: run,
				report: func(reason string) { reasons = append(reasons, reason) },
				launch: func(image string, args ...string) error {
					launched = append(launched, append([]string{image}, args...))
					return nil
				},
				executable: func() (string, error) { return filepath.Join(root, "openabstractions.exe"), nil },
				stat:       stat, refusal: refusal,
				profile: func() (bootstrap.ProfileView, error) {
					return bootstrap.ProfileView{Virtualized: mode == "virtualized" || mode == "noshell", Family: "Claude_pzs8sxrjxfjjc"}, nil
				},
				shellLaunch: func(image, dir string, args ...string) error {
					if mode == "noshell" {
						return oasetup.ErrNoShell
					}
					shelled = append(shelled, append([]string{image, dir}, args...))
					return nil
				},
			})
			switch mode {
			case "context-missing":
				if err != nil || len(commands) != 0 || !reflect.DeepEqual(launched, [][]string{{twin, "serve", "supervisor"}}) ||
					!reflect.DeepEqual(reasons, []string{"User Manager context is absent"}) {
					t.Fatal(err, commands, launched, reasons)
				}
				return
			case "missing":
				if err == nil || !strings.Contains(err.Error(), "openabstractionsw.exe") || len(commands)+len(launched) != 0 {
					t.Fatal(err, commands, launched)
				}
				return
			case "upgrading":
				// The exclusion refuses before the service manager or the host is asked.
				var exit *oasetup.ExitError
				if !errors.As(err, &exit) || exit.Code != 1 || len(commands)+len(launched) != 0 {
					t.Fatal(err, commands, launched)
				}
				return
			case "denied":
				if err != nil || len(commands) != 1 || !reflect.DeepEqual(launched, [][]string{{twin, "serve", "supervisor"}}) ||
					!reflect.DeepEqual(reasons, []string{"per-user service query denied (Windows error 5)"}) {
					t.Fatal(err, commands, launched, reasons)
				}
				return
			case "virtualized":
				// A contained caller's host starts through the desktop shell, never directly.
				if err != nil || len(commands) != 1 || len(launched) != 0 || !reflect.DeepEqual(shelled, [][]string{{twin, root, "serve", "supervisor"}}) {
					t.Fatal(err, commands, launched, shelled)
				}
				return
			case "noshell":
				var exit *oasetup.ExitError
				if !errors.As(err, &exit) || exit.Code != oasetup.ExitVirtualizedProfile || !strings.Contains(err.Error(), "virtualized_caller_no_shell") || len(launched)+len(shelled) != 0 {
					t.Fatal(err, commands, launched, shelled)
				}
				return
			case "user":
				if err != nil || len(commands) != 1 || !reflect.DeepEqual(launched, [][]string{{twin, "serve", "supervisor"}}) ||
					!reflect.DeepEqual(reasons, []string{"this session's per-user service is absent"}) {
					t.Fatal(err, commands, launched)
				}
				return
			}
			want := [][]string{{sc, "query", "OpenAbstractionsSupervisor_123"}, {sc, "start", "OpenAbstractionsSupervisor_123"}}
			if err != nil || !reflect.DeepEqual(commands, want) || len(launched) != 0 {
				t.Fatal(err, commands, launched)
			}
		})
	}
}

func TestSupervisorActivationPreservesStrictNativeLookupErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		fallback bool
	}{
		{"native-query-denied", fmt.Errorf("current supervisor instance query: %w", windows.ERROR_ACCESS_DENIED), true},
		{"registry-denied", fmt.Errorf("current User Manager context: %w", windows.ERROR_ACCESS_DENIED), false},
		{"query-invalid-handle", fmt.Errorf("current supervisor instance query: %w", windows.ERROR_INVALID_HANDLE), false},
		{"query-missing", fmt.Errorf("current supervisor instance query: %w", windows.ERROR_FILE_NOT_FOUND), false},
		{"wrong-type", errors.New("current supervisor is not a per-user service instance"), false},
		{"wrapped-missing-context", fmt.Errorf("unrelated observation: %w", os.ErrNotExist), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, reason, err := oasetup.SupervisorForActivation(func() (string, error) { return "", tc.err })
			if tc.fallback {
				if err != nil || name != "" || reason != "per-user service lookup denied (Windows error 5)" {
					t.Fatal(name, reason, err)
				}
			} else if err != tc.err || name != "" || reason != "" {
				t.Fatal(name, reason, err)
			}
		})
	}
}

func TestDeniedServiceActivationRetainsOwnedLaunchGuards(t *testing.T) {
	denied := exitForStartTest(t, 5)
	other := exitForStartTest(t, 6)
	root := t.TempDir()
	twin := filepath.Join(root, "openabstractionsw.exe")
	if err := os.WriteFile(twin, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"lookup", "query", "start"} {
		for _, guard := range []string{"owned", "missing-image", "upgrade", "virtualized", "profile-error", "no-shell", "other-scm"} {
			t.Run(stage+"/"+guard, func(t *testing.T) {
				var commands int
				var launched, shelled int
				var reasons []string
				instance, reason := "OpenAbstractionsSupervisor_123", ""
				if stage == "lookup" {
					var err error
					instance, reason, err = oasetup.SupervisorForActivation(func() (string, error) {
						return "", fmt.Errorf("current supervisor instance query: %w", windows.ERROR_ACCESS_DENIED)
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				a := windowsActivation{instance: instance, fallbackReason: reason, sc: `C:\Windows\System32\sc.exe`,
					executable: func() (string, error) { return filepath.Join(root, "openabstractions.exe"), nil }, stat: os.Stat,
					refusal: func() error {
						if guard == "upgrade" {
							return oasetup.UpgradeRefusal(oasetup.ErrUpgradeInProgress)
						}
						return nil
					},
					run: func(_ context.Context, _ string, args ...string) error {
						commands++
						if args[0] == stage {
							if guard == "other-scm" {
								return other
							}
							return denied
						}
						return nil
					},
					launch: func(image string, args ...string) error {
						if image != twin || !reflect.DeepEqual(args, []string{"serve", "supervisor"}) {
							t.Fatal(image, args)
						}
						launched++
						return nil
					},
					profile: func() (bootstrap.ProfileView, error) {
						if guard == "profile-error" {
							return bootstrap.ProfileView{}, errors.New("profile unavailable")
						}
						return bootstrap.ProfileView{Virtualized: guard == "virtualized" || guard == "no-shell"}, nil
					},
					shellLaunch: func(image, dir string, args ...string) error {
						if guard == "no-shell" {
							return oasetup.ErrNoShell
						}
						if image != twin || dir != root || !reflect.DeepEqual(args, []string{"serve", "supervisor"}) {
							t.Fatal(image, dir, args)
						}
						shelled++
						return nil
					},
					report: func(value string) { reasons = append(reasons, value) },
				}
				if guard == "missing-image" {
					a.stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
				}
				if stage == "lookup" && guard == "other-scm" {
					_, _, err := oasetup.SupervisorForActivation(func() (string, error) {
						return "", fmt.Errorf("current supervisor instance query: %w", windows.ERROR_INVALID_HANDLE)
					})
					if err == nil {
						t.Fatal("other native error accepted")
					}
					return
				}
				err := activateWindows(context.Background(), a)
				if guard == "owned" || guard == "virtualized" {
					if err != nil || !reflect.DeepEqual(reasons, []string{"per-user service " + stage + " denied (Windows error 5)"}) {
						t.Fatal(err, reasons)
					}
					if guard == "owned" && (launched != 1 || shelled != 0) || guard == "virtualized" && (launched != 0 || shelled != 1) {
						t.Fatal(launched, shelled)
					}
				} else if err == nil || launched+shelled != 0 {
					t.Fatal(err, launched, shelled)
				}
				if (guard == "missing-image" || guard == "upgrade") && commands != 0 {
					t.Fatal("SCM reached before guard", commands)
				}
			})
		}
	}
}

// launchDetached returns while the launched program keeps running.
func TestLaunchDetachedDoesNotWait(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	began := time.Now()
	if err := launchDetached(context.Background(), os.Args[0], runtimeStandInArg, marker); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Fatalf("launch waited %s", elapsed)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(marker)
		if err == nil && len(data) > 0 {
			pid := strings.TrimSpace(string(data))
			exec.Command("taskkill", "/F", "/PID", pid).Run()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("detached program never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// On an installation for everyone the service host runs no presenter. A
// start there brings up this session's presenter when none runs; a start
// beside a running presenter, or on an installation for one person whose
// supervisor keeps the presenter, starts none.
func TestStartBringsUpThePresenterOnAnInstallationForEveryone(t *testing.T) {
	for _, c := range []struct {
		name     string
		instance string
		alive    bool
		want     int
	}{
		{"for everyone, none running", "OpenAbstractionsHost_1a2b", false, 1},
		{"for everyone, one running", "OpenAbstractionsHost_1a2b", true, 0},
		{"for one person", "", false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			started := 0
			presenterAfterStart(t.Context(), io.Discard, io.Discard, func() (string, error) { return c.instance, nil },
				func() bool { return c.alive }, func(context.Context, io.Writer) error { started++; return nil })
			if started != c.want {
				t.Fatalf("%d presenter starts, want %d", started, c.want)
			}
		})
	}
}

func TestStartHandsThePresenterToADetachedStart(t *testing.T) {
	ctx := t.Context()
	limit := startReadinessLimit
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		limit = time.Until(deadline)
	}
	self := filepath.Join(t.TempDir(), "openabstractions.exe")
	var image string
	var args, env []string
	activate := func(ctx context.Context, _ io.Writer) error {
		return handOffPresenter(ctx, func() (string, error) { return self, nil }, func(i string, a, e []string) error {
			image, args, env = i, a, e
			return nil
		})
	}
	var out, diag bytes.Buffer
	err := presenterAfterStart(ctx, &out, &diag, func() (string, error) { return "OAService_1", nil }, func() bool { return false }, activate)
	if err != nil || image != self || len(args) != 3 || args[0] != "start" || args[1] != "--timeout" {
		t.Fatal(err, image, args)
	}
	budget, err := time.ParseDuration(args[2])
	if err != nil || budget <= 0 || budget > limit {
		t.Fatal(args[2], err)
	}
	if !reflect.DeepEqual(env, []string{presenterDispatchVariable + "=1"}) {
		t.Fatal(env)
	}
}

func TestPresenterDispatchMarkIsNotInherited(t *testing.T) {
	t.Setenv(presenterDispatchVariable, "1")
	if !takePresenterDispatch() {
		t.Fatal("mark not read")
	}
	if _, ok := os.LookupEnv(presenterDispatchVariable); ok {
		t.Fatal("mark stays in the environment children inherit")
	}
}
