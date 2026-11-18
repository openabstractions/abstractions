package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type inertUpgradeProcess struct {
	cooperative, alive, unkillable bool
	exitsOnWait                    bool
	closeError, waitError          error
	terminateError, probeError     error
	events                         []string
}

func (p *inertUpgradeProcess) RequestClose() error {
	p.events = append(p.events, "request")
	if p.cooperative {
		p.alive = false
	}
	return p.closeError
}
func (p *inertUpgradeProcess) Wait(budget time.Duration) (bool, error) {
	if budget == 0 {
		p.events = append(p.events, "probe")
		return !p.alive, p.probeError
	}
	p.events = append(p.events, "wait")
	if contains(p.events, "fallback") {
		if p.exitsOnWait {
			p.alive = false
		}
		if p.probeError != nil {
			return !p.alive, p.probeError
		}
	}
	return !p.alive, p.waitError
}
func (p *inertUpgradeProcess) Terminate() error {
	p.events = append(p.events, "fallback")
	if !p.unkillable {
		p.alive = false
	}
	return p.terminateError
}
func (p *inertUpgradeProcess) Close() error { p.events = append(p.events, "release"); return nil }

func TestUpgradeStopCooperativeFallbackAndQuiescentRescan(t *testing.T) {
	for _, cooperative := range []bool{true, false} {
		p := &inertUpgradeProcess{cooperative: cooperative, alive: true}
		calls := 0
		err := oasetup.StopUpgradeProcesses(context.Background(), nil, func([]string) ([]oasetup.UpgradeStopProcess, error) {
			calls++
			if calls == 1 {
				return []oasetup.UpgradeStopProcess{p}, nil
			}
			return nil, nil
		})
		if err != nil || calls != 2 {
			t.Fatal(err, calls)
		}
		want := []string{"request", "wait", "release"}
		if !cooperative {
			want = []string{"request", "wait", "fallback", "wait", "release"}
		}
		if !reflect.DeepEqual(p.events, want) {
			t.Fatal(p.events, want)
		}
	}
}

func TestUpgradeStopConfirmsExitAfterTerminationAccessDenied(t *testing.T) {
	unknown := errors.New("inert exit probe failed")
	for _, tc := range []struct {
		name         string
		cause        error
		probeErr     error
		remainsAlive bool
		exitsLate    bool
		wantProbe    bool
		wantRescan   bool
	}{
		{name: "exited", cause: windows.ERROR_ACCESS_DENIED, wantProbe: true, wantRescan: true},
		{name: "still exiting", cause: windows.ERROR_ACCESS_DENIED, exitsLate: true, wantProbe: true, wantRescan: true},
		{name: "alive", cause: windows.ERROR_ACCESS_DENIED, remainsAlive: true, wantProbe: true},
		{name: "unknown", cause: windows.ERROR_ACCESS_DENIED, probeErr: unknown, remainsAlive: true, wantProbe: true},
		{name: "other termination error", cause: windows.ERROR_INVALID_HANDLE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := &oasetup.NativeUpgradeProcess{Pid: 42, Image: "OpenAbstractions Presenter.exe"}
			// The process can exit after the timed wait and before the native
			// termination call returns, leaving the retained handle signaled.
			retained := &inertUpgradeProcess{
				alive: true, unkillable: tc.remainsAlive || tc.exitsLate, exitsOnWait: tc.exitsLate,
				terminateError: native.Problem("terminate-owned", tc.cause), probeError: tc.probeErr,
			}
			scans := 0
			err := oasetup.StopUpgradeProcesses(context.Background(), nil, func([]string) ([]oasetup.UpgradeStopProcess, error) {
				scans++
				if scans == 1 {
					return []oasetup.UpgradeStopProcess{retained}, nil
				}
				return nil, nil
			})
			if tc.wantRescan {
				if err != nil || scans != 2 {
					t.Fatalf("confirmed exit: error %v, scans %d, want success and two scans", err, scans)
				}
			} else if !errors.Is(err, retained.terminateError) || scans != 1 {
				t.Fatalf("refused stop: error %v, scans %d, want original termination failure and one scan", err, scans)
			}
			if tc.probeErr != nil && !errors.Is(err, tc.probeErr) {
				t.Fatalf("refused stop lost the exit probe error: %v", err)
			}
			want := []string{"request", "wait", "fallback"}
			if tc.wantProbe {
				want = append(want, "wait")
			}
			want = append(want, "release")
			if !reflect.DeepEqual(retained.events, want) {
				t.Fatalf("retained handle calls %v, want %v", retained.events, want)
			}
		})
	}
}

func TestUpgradeStopClosesLateInstanceBeforeEmptyCensus(t *testing.T) {
	first := &inertUpgradeProcess{alive: true, cooperative: true}
	late := &inertUpgradeProcess{alive: true, cooperative: true}
	calls := 0
	err := oasetup.StopUpgradeProcesses(context.Background(), nil, func([]string) ([]oasetup.UpgradeStopProcess, error) {
		calls++
		if calls == 1 {
			return []oasetup.UpgradeStopProcess{first}, nil
		}
		if calls == 2 {
			return []oasetup.UpgradeStopProcess{late}, nil
		}
		return nil, nil
	})
	if err != nil || calls != 3 || first.alive || late.alive {
		t.Fatal(err, calls, first.alive, late.alive)
	}
}

func TestEarlyUpgradeStopEvidenceDistinguishesAdmissionAndHeldRescans(t *testing.T) {
	x := newTestExclusion(t)
	holder := holderFor(77)
	x.alive[holder.PID] = true
	folders := []string{testFolder}
	report := oasetup.EarlyUpgradeStop{Folders: len(folders)}
	ops, events := inertUpgradeCensusOps()
	core := oasetup.UpgradeCandidate{PID: 42, Name: "OpenAbstractions.exe"}
	ops.List = func() ([]oasetup.UpgradeCandidate, error) { return []oasetup.UpgradeCandidate{core}, nil }
	admitted := &inertUpgradeProcess{alive: true, cooperative: true}
	if err := oasetup.HoldAndStopUpgradeAdmission("machine", folders, holder, x.env,
		func(ctx context.Context, folders []string) error {
			return oasetup.ReadOnlyUpgradeCensus(ctx, folders, ops, report.Admission.Observe)
		}, func(ctx context.Context, folders []string) error {
			return oasetup.StopUpgradeProcesses(ctx, folders, func([]string) ([]oasetup.UpgradeStopProcess, error) {
				report.Scans++
				if report.Scans == 1 {
					report.Held.Observe(oasetup.UpgradeCensusObservation{UpgradeCandidate: core, Stage: "installed-stop-admitted"})
					return []oasetup.UpgradeStopProcess{admitted}, nil
				}
				report.Held.Observe(oasetup.UpgradeCensusObservation{UpgradeCandidate: core, Stage: "unrelated-file"})
				return nil, nil
			})
		}); err != nil {
		t.Fatal(err)
	}
	report.Guard, report.HolderPID = oasetup.EarlyUpgradeGuard(x.env, "machine", folders)
	if admitted.alive || report.Guard != "active" || report.HolderPID != holder.PID || report.Scans != 2 ||
		report.Admission != (oasetup.EarlyUpgradeCensus{Named: 1, Admitted: 1}) ||
		report.Held != (oasetup.EarlyUpgradeCensus{Named: 2, Admitted: 1, Unrelated: 1}) {
		t.Fatalf("unexpected early-stop evidence %s", report.Summary())
	}
	if !strings.Contains(strings.Join(*events, ","), "close:1,close:2") {
		t.Fatalf("read-only admission retained handles: %v", *events)
	}
	x.alive[holder.PID] = false
	if guard, pid := oasetup.EarlyUpgradeGuard(x.env, "machine", folders); guard != "inactive" || pid != holder.PID {
		t.Fatalf("dead holder reported %s pid %d", guard, pid)
	}
}

func TestUpgradeStopRetainsExclusionAndRefusesReactivation(t *testing.T) {
	x := newTestExclusion(t)
	holder := holderFor(77)
	x.alive[holder.PID] = true
	var stopped bool
	err := holdAndStopUpgrade("user", []string{testFolder}, holder, x.env, func(ctx context.Context, folders []string) error {
		stopped = true
		if x.env.Refusal(filepath.Join(testFolder, "tools", "openabstractionsw.exe")) == nil {
			t.Fatal("activation admitted during stop")
		}
		if !reflect.DeepEqual(folders, []string{testFolder}) {
			t.Fatal(folders)
		}
		return errors.New("inert survivor")
	})
	if !stopped || err == nil {
		t.Fatal(stopped, err)
	}
	if x.env.Refusal(filepath.Join(testFolder, "tools", "openabstractionsw.exe")) == nil {
		t.Fatal("failed stop released exclusion")
	}
	stopCalls := 0
	x.env.Write = func(string, string, []byte) error { return errors.New("inert exclusion failure") }
	if err := holdAndStopUpgrade("user", []string{testFolder}, holder, x.env, func(context.Context, []string) error { stopCalls++; return nil }); err == nil || stopCalls != 0 {
		t.Fatal(err, stopCalls)
	}
}

// A begin-upgrade whose stop fails after it took the exclusion leaves it
// held; the rollback start the installer scheduled before begin
// (abstraction.wxs, test_shutdown_gate.py
// test_each_rollback_start_is_scheduled_before_its_begin) releases it, so
// activation works again before msiexec ends.
func TestUpgradeStopFailureIsReleasedByTheRollbackStart(t *testing.T) {
	x := newTestExclusion(t)
	holder := holderFor(78)
	x.alive[holder.PID] = true
	image := filepath.Join(testFolder, "tools", "openabstractionsw.exe")
	err := holdAndStopUpgrade("user", []string{testFolder}, holder, x.env, func(context.Context, []string) error {
		return errors.New("installed OA process did not exit before file replacement")
	})
	if err == nil || x.env.Refusal(image) == nil {
		t.Fatalf("a failed stop must fail begin and keep the exclusion: %v", err)
	}
	// What `service start --related` / `--machine` does first.
	x.env.Release("user")
	if err := x.env.Refusal(image); err != nil {
		t.Fatalf("the rollback start left activation refused: %v", err)
	}
}

func TestUpgradeStopCollectsFailuresAndRefusesUnknownOrRespawningProcesses(t *testing.T) {
	first := &inertUpgradeProcess{alive: true, unkillable: true}
	second := &inertUpgradeProcess{alive: true, cooperative: true}
	if err := oasetup.StopUpgradeProcesses(context.Background(), nil, func([]string) ([]oasetup.UpgradeStopProcess, error) {
		return []oasetup.UpgradeStopProcess{first, second}, nil
	}); err == nil {
		t.Fatal("survivor accepted")
	}
	if first.events[len(first.events)-1] != "release" || second.events[len(second.events)-1] != "release" {
		t.Fatal(first.events, second.events)
	}
	p := &inertUpgradeProcess{alive: true, waitError: errors.New("inert unknown wait")}
	if err := oasetup.StopUpgradeProcesses(context.Background(), nil, func([]string) ([]oasetup.UpgradeStopProcess, error) { return []oasetup.UpgradeStopProcess{p}, nil }); err == nil {
		t.Fatal("unknown wait accepted")
	}
	if reflect.DeepEqual(p.events, []string{"request", "wait", "fallback", "wait", "release"}) {
		t.Fatal("unknown wait fell back")
	}
	count := 0
	if err := oasetup.StopUpgradeProcesses(context.Background(), nil, func([]string) ([]oasetup.UpgradeStopProcess, error) {
		count++
		return []oasetup.UpgradeStopProcess{&inertUpgradeProcess{alive: true, cooperative: true}}, nil
	}); err == nil || count != 3 {
		t.Fatal(err, count)
	}
}

func TestUpgradeStopAdmitsInstalledFileIdentityAndRetainsForeignImages(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	if err := os.Mkdir(tools, 0700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(tools, "openabstractionsw.exe")
	if err := os.WriteFile(image, []byte("inert image"), 0600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(t.TempDir(), "openabstractionsw.exe")
	if err := os.WriteFile(foreign, []byte("inert image"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		image   string
		want    bool
		missing bool
	}{{image, true, false}, {foreign, false, false}, {filepath.Join(t.TempDir(), "Codex.exe"), false, true}, {filepath.Join(t.TempDir(), "openabstractions-mcp.exe"), false, true}} {
		got, err := oasetup.InstalledUpgradeImage(row.image, []string{root})
		if (row.missing && !errors.Is(err, os.ErrNotExist)) || (!row.missing && err != nil) || got != row.want {
			t.Fatal(row.image, got, err)
		}
	}
}
