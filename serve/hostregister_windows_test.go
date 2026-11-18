package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// This fake SCM grants exactly the requested handle rights. No services are
// created or configured on the test host.
func TestRegistrationHandleCanConfigureRestartRecovery(t *testing.T) {
	for _, repair := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair=%t", repair), func(t *testing.T) {
			var granted uint32
			opens := 0
			h, existed, err := oasetup.RegistrationHandle(func(access uint32) (windows.Handle, error) {
				if repair {
					return 0, windows.ERROR_SERVICE_EXISTS
				}
				granted = access
				return 41, nil
			}, func(access uint32) (windows.Handle, error) {
				opens++
				granted = access
				return 41, nil
			})
			if err != nil || h != 41 || existed != repair || (opens == 1) != repair {
				t.Fatalf("handle=%v existed=%v opens=%d err=%v", h, existed, opens, err)
			}
			if granted&windows.SERVICE_CHANGE_CONFIG == 0 || granted&windows.SERVICE_START == 0 {
				t.Fatalf("restart recovery needs change-config and start rights, granted %#x", granted)
			}
		})
	}
}

func TestRegistrationHandleDoesNotHideSCMFailures(t *testing.T) {
	for _, repair := range []bool{false, true} {
		opens := 0
		h, existed, err := oasetup.RegistrationHandle(func(uint32) (windows.Handle, error) {
			if repair {
				return 0, windows.ERROR_SERVICE_EXISTS
			}
			return 0, windows.ERROR_ACCESS_DENIED
		}, func(uint32) (windows.Handle, error) {
			opens++
			return 0, windows.ERROR_ACCESS_DENIED
		})
		if h != 0 || existed != repair || !errors.Is(err, windows.ERROR_ACCESS_DENIED) || (opens == 1) != repair {
			t.Fatalf("repair=%v handle=%v existed=%v opens=%d err=%v", repair, h, existed, opens, err)
		}
	}
}

func testTemplateName() string {
	return fmt.Sprintf("OpenAbstractionsHostTest%d%d", os.Getpid(), time.Now().UnixNano())
}

// Registering a template under an unknown name reaches the real SCM with this
// token. An unelevated token is refused before anything is created, and the
// refusal is what installer-actions.txt records.
func TestHostRegistrationWithoutAdministratorIsRefusedAndRecorded(t *testing.T) {
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("elevated: this would create a service")
	}
	dir := t.TempDir()
	twin := filepath.Join(dir, oasetup.WindowlessName)
	os.WriteFile(twin, nil, 0o600)
	var out bytes.Buffer
	registrar := oasetup.SystemHostRegistrar(&out)
	registrar.Name = testTemplateName()
	registrar.Image = func() (string, error) { return twin, nil }
	err := registrar.Register()
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || !strings.Contains(err.Error(), "administrator token") {
		t.Fatalf("unelevated registration: %v", err)
	}
	actions := filepath.Join(dir, "machine", "upgrade-v1", "installer-actions.txt")
	at := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	oasetup.RecordInstallerFailure(func(string) (string, error) { return actions, nil }, "user", "host register", err, at)
	data, readErr := os.ReadFile(actions)
	if readErr != nil || !strings.HasPrefix(string(data), "2026-09-16T12:00:00Z host register: registering the per-user service template needs an administrator token: Access is denied.") {
		t.Fatalf("recorded %q err=%v", data, readErr)
	}
}

// The template names the console image beside this program; without one,
// nothing reaches the SCM.
func TestHostRegistrationRefusesAMissingConsoleImageBeforeTheSCM(t *testing.T) {
	var out bytes.Buffer
	registrar := oasetup.SystemHostRegistrar(&out)
	registrar.Name = testTemplateName()
	registrar.Manager = func(uint32) (windows.Handle, error) { t.Fatal("SCM opened without a console image"); return 0, nil }
	if err := registrar.Register(); err == nil || !strings.Contains(err.Error(), oasetup.UpgradeConsoleProgram) {
		t.Fatalf("missing console image: %v", err)
	}
}

// Unregistering a name nothing registered enumerates the real SCM and removes
// nothing.
func TestHostUnregisterOfAnUnknownNameRemovesNothing(t *testing.T) {
	var out bytes.Buffer
	registrar := oasetup.SystemHostRegistrar(&out)
	registrar.Name = testTemplateName()
	registrar.Budget = 20 * time.Second
	if err := registrar.Unregister(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no "+registrar.Name+" registration was present") {
		t.Fatalf("output %q", out.String())
	}
}

// An instance a 0.9.0 template cloned still names the windowless stub after
// the upgrade; register --folder gives it the template's command, leaves a
// current instance alone and reports one it cannot change after trying the rest.
func TestRegisterRewritesExistingPerSessionInstances(t *testing.T) {
	command := oasetup.HostServiceCommand(`C:\OA\tools\openabstractions.exe`)
	old := `"C:\OA\tools\openabstractionsw.exe" serve supervisor --service`
	configs := map[string]string{"S_1": old, "S_2": command, "S_3": old, "S_4": old}
	changed := map[string]string{}
	err := oasetup.RewriteServiceCommands(command,
		func() ([]string, error) { return []string{"S_1", "S_2", "S_3", "S_4"}, nil },
		func(name string) (string, error) {
			if name == "S_4" {
				return "", windows.ERROR_ACCESS_DENIED
			}
			return configs[name], nil
		},
		func(name, binary string) error {
			if name == "S_3" {
				return windows.ERROR_ACCESS_DENIED
			}
			changed[name] = binary
			return nil
		})
	if err == nil || !strings.Contains(err.Error(), "S_3") || strings.Contains(err.Error(), "S_1") {
		t.Fatalf("rewrite error = %v, want only S_3 reported", err)
	}
	if want := map[string]string{"S_1": command, "S_4": command}; fmt.Sprint(changed) != fmt.Sprint(want) {
		t.Fatalf("rewritten = %v, want %v", changed, want)
	}
}

func TestHostCommandArguments(t *testing.T) {
	var out, diagnostics bytes.Buffer
	if err := oasetup.HostCommand([]string{"--help"}, &out, &diagnostics); err != nil || !strings.Contains(out.String(), "host register|unregister") {
		t.Fatalf("help: %v %q", err, out.String())
	}
	for _, args := range [][]string{nil, {"install"}, {"register", "--runtime"}} {
		var exit *oasetup.ExitError
		if err := oasetup.HostCommand(args, &out, &diagnostics); !errors.As(err, &exit) || exit.Code != 2 {
			t.Fatalf("%v accepted: %v", args, err)
		}
	}
}

type inertHostRegistration struct {
	called string
	err    error
}

func (r *inertHostRegistration) Register() error   { r.called = "register"; return r.err }
func (r *inertHostRegistration) Unregister() error { r.called = "unregister"; return r.err }

// The command owner needs only the machine registrar: account folder discovery,
// lifecycle locks and installed images are absent from this invocation.
func TestMachineHostCommandUsesRegistrarAndRecordsFailures(t *testing.T) {
	previousRegistrar, previousRecord := oasetup.MachineHostRegistrar, oasetup.RecordHostRegistrationFailure
	t.Cleanup(func() {
		oasetup.MachineHostRegistrar, oasetup.RecordHostRegistrationFailure = previousRegistrar, previousRecord
	})
	for _, command := range []string{"register", "unregister"} {
		for _, failure := range []error{nil, windows.ERROR_ACCESS_DENIED} {
			t.Run(fmt.Sprintf("%s/%v", command, failure), func(t *testing.T) {
				registrar := &inertHostRegistration{err: failure}
				var recorded []error
				var output, diagnostics bytes.Buffer
				oasetup.MachineHostRegistrar = func(io.Writer) oasetup.HostRegistration { return registrar }
				oasetup.RecordHostRegistrationFailure = func(gotCommand string, err error) {
					if gotCommand != command {
						t.Fatalf("recorded command %q; want %q", gotCommand, command)
					}
					recorded = append(recorded, err)
				}
				err := oasetup.HostCommand([]string{command}, &output, &diagnostics)
				if !errors.Is(err, failure) || registrar.called != command {
					t.Fatalf("called=%q err=%v; want %s, %v", registrar.called, err, command, failure)
				}
				if failure == nil && len(recorded) != 0 || failure != nil && (len(recorded) != 1 || !errors.Is(recorded[0], failure)) {
					t.Fatalf("recorded=%v; operation failure=%v", recorded, failure)
				}
			})
		}
	}
}

func TestHostRegistrationDocumentsDemandStart(t *testing.T) {
	var output, diagnostics bytes.Buffer
	if err := oasetup.HostCommand([]string{"--help"}, &output, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "demand start") || strings.Contains(output.String(), "automatic start at each sign-in") {
		t.Fatal(output.String())
	}
}

type shutdownProcess struct {
	alive  bool
	closed bool
}

func (p *shutdownProcess) Exited() (bool, error) { return !p.alive, nil }
func (p *shutdownProcess) Close() error          { p.closed = true; return nil }

func TestCheckedServiceRemoval(t *testing.T) {
	for _, mode := range []string{"denied", "pending", "timeout", "alive-after-stopped", "changed-pid", "shared", "already-stopped", "stop-only", "unobserved-pending"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
			defer cancel()
			process := &shutdownProcess{alive: mode == "alive-after-stopped"}
			queries, stops, deletes, pins := 0, 0, 0, 0
			ops := oasetup.RemovalOps{
				Query: func() (windows.SERVICE_STATUS_PROCESS, error) {
					queries++
					state := uint32(windows.SERVICE_RUNNING)
					pid := uint32(17)
					kind := uint32(windows.SERVICE_WIN32_OWN_PROCESS)
					if mode == "shared" {
						kind = windows.SERVICE_WIN32_SHARE_PROCESS
					}
					if mode == "changed-pid" && queries > 1 {
						pid = 18
					}
					if mode == "already-stopped" {
						state = windows.SERVICE_STOPPED
						pid = 0
					}
					if mode == "unobserved-pending" {
						state = windows.SERVICE_STOP_PENDING
						if queries > 1 {
							state = windows.SERVICE_STOPPED
							pid = 0
						}
					}
					if stops > 0 && mode != "timeout" {
						state = windows.SERVICE_STOPPED
						pid = 0
						if mode == "pending" && queries == 4 {
							state = windows.SERVICE_STOP_PENDING
							pid = 17
						}
					}
					return windows.SERVICE_STATUS_PROCESS{CurrentState: state, ProcessId: pid, ServiceType: kind}, nil
				},
				Stop: func() error {
					stops++
					if mode == "denied" {
						return windows.ERROR_ACCESS_DENIED
					}
					return nil
				},
				Pin: func(pid uint32) (oasetup.RemovalProcess, error) {
					pins++
					if pid != 17 {
						t.Fatal(pid)
					}
					return process, nil
				},
				Remove: func() error { deletes++; return nil },
			}
			if mode == "stop-only" {
				ops.Remove = nil
			}
			removed, err := oasetup.StopAndDeleteService(ctx, ops)
			success := mode == "pending" || mode == "already-stopped" || mode == "stop-only"
			if success != (err == nil) || removed != success {
				t.Fatalf("removed=%v err=%v queries=%d", removed, err, queries)
			}
			if (!success || mode == "stop-only") && deletes != 0 {
				t.Fatal("deleted before confirmed shutdown")
			}
			if success && mode != "stop-only" && deletes != 1 {
				t.Fatal("no deletion")
			}
			if pins > 0 && !process.closed {
				t.Fatal("retained handle leaked")
			}
			if mode == "already-stopped" && (stops != 0 || pins != 0) {
				t.Fatal("stopped service controlled")
			}
		})
	}
}

func TestServiceRemovalSharedBudgetAndEnumeration(t *testing.T) {
	denied := errors.New("enumeration denied")
	if _, err := oasetup.RemoveServices(context.Background(), oasetup.HostServiceName, func() ([]string, error) { return nil, denied }, func(context.Context, string) (bool, error) {
		t.Fatal("deleted after enumeration failure")
		return false, nil
	}); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	calls := 0
	_, err := oasetup.RemoveServices(ctx, oasetup.HostServiceName, func() ([]string, error) { return []string{"first", "second"}, nil }, func(call context.Context, name string) (bool, error) {
		calls++
		if call != ctx {
			t.Fatal("new per-service budget")
		}
		if name != "first" {
			t.Fatal("continued after deadline", name)
		}
		<-call.Done()
		return false, call.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatal(calls, err)
	}
	var order []string
	gone, err := oasetup.RemoveServices(context.Background(), oasetup.HostServiceName, func() ([]string, error) { return []string{oasetup.HostServiceName + "_1a"}, nil }, func(_ context.Context, name string) (bool, error) {
		order = append(order, name)
		return true, nil
	})
	if err != nil || gone != 2 || strings.Join(order, ",") != oasetup.HostServiceName+"_1a,"+oasetup.HostServiceName {
		t.Fatalf("instances before template: %v gone=%d err=%v", order, gone, err)
	}
}

func TestServiceRemovalRefusesNewClone(t *testing.T) {
	lists := 0
	_, err := oasetup.RemoveServices(context.Background(), oasetup.HostServiceName, func() ([]string, error) {
		lists++
		if lists == 1 {
			return []string{"existing"}, nil
		}
		return []string{"existing", "new-login"}, nil
	}, func(context.Context, string) (bool, error) { return true, nil })
	if err == nil || lists != 2 {
		t.Fatal("new clone was not detected", lists, err)
	}
}
