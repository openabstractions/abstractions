package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A default factory reset keeps the saved registrations and leaves its own
// backups and lock files beside the provider declarations. The next start
// reads the completed reset as a new account and has permissions. Without
// that reset's record the same files are an account that lost its policy,
// and a policy lost after the reset is refused too.
func TestStartAfterACompletedFactoryReset(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	const stamp = "20200101T000000.000000000Z"
	for _, tc := range []struct {
		name string
		// keepRecord is the 0.9.0 reset, which left the integrity record.
		keepRecord bool
		// leave changes what the reset left before the next start.
		leave func(t *testing.T, policy, record string)
		lost  bool
	}{
		{name: "completed"},
		{name: "completed by 0.9.0", keepRecord: true},
		{name: "no reset record", lost: true, leave: func(t *testing.T, policy, _ string) {
			resetRemove(t, policy+resetBackupInfix+stamp+resetManifestSuffix)
		}},
		{name: "no policy backup", lost: true, leave: func(t *testing.T, policy, _ string) {
			resetRemove(t, policy+resetBackupInfix+stamp)
		}},
		{name: "no integrity record backup", lost: true, leave: func(t *testing.T, _, record string) {
			resetRemove(t, record+resetBackupInfix+stamp)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, _ := isolatedRuntime(t)
			state := options.stateDir
			record := integrityRecordPath(state)
			var subject rwire.Subject
			var policy string
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				subject, policy = r.self(), r.path
				if err := r.policy.Set(subject, host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
					t.Fatal(err)
				}
			})
			// The registrations a real 0.8.1 account saved stay in place.
			old := t.TempDir()
			copyUpgradeState(t, upgrade081State, old)
			if err := os.MkdirAll(nativeRegistrationPath(state), 0o700); err != nil {
				t.Fatal(err)
			}
			kept, err := os.ReadDir(nativeRegistrationPath(old))
			if err != nil || len(kept) == 0 {
				t.Fatalf("the fixture has no saved registrations: %v", err)
			}
			for _, file := range kept {
				data, err := os.ReadFile(filepath.Join(nativeRegistrationPath(old), file.Name()))
				if err != nil {
					t.Fatal(err)
				}
				writeStateFile(t, filepath.Join(nativeRegistrationPath(state), file.Name()), string(data))
			}
			declaration := filepath.Join(state, providersDir, "picture-engine.json")
			writeStateFile(t, declaration, "{}")
			writeStateFile(t, declaration+".lock", "")
			inventory := []string{}
			for _, path := range fixedSettingsPaths(state, "") {
				if path != record || !tc.keepRecord {
					inventory = append(inventory, path)
				}
			}
			// The policy is the reset's first saved file, so its folder holds
			// the journal.
			inventory = append(inventory, declaration)
			if err := os.RemoveAll(filepath.Join(state, "config")); err != nil {
				t.Fatal(err)
			}
			if err := moveSettings(t.Context(), inventory, stamp, os.Rename, io.Discard); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(policy + resetBackupInfix + stamp + resetManifestSuffix); err != nil {
				t.Fatalf("the reset journal is not beside the policy: %v", err)
			}
			if tc.leave != nil {
				tc.leave(t, policy, record)
			}
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				if r.policyOutage != tc.lost {
					t.Fatalf("permissions off = %t, want %t", r.policyOutage, tc.lost)
				}
				if tc.lost {
					return
				}
				if r.automaticReceipts.adoptionPending.Load() {
					t.Fatal("the reset account still waits for an earlier account's records")
				}
				if err := r.policy.Set(subject, host.ConfigEditAction, host.ConfigEditResource, true); err != nil {
					t.Fatal(err)
				}
				if got := r.policy.Decide(subject, host.ConfigEditAction, host.ConfigEditResource); got.Outcome != rwire.DecisionOutcomePermitted {
					t.Fatalf("a new permission after the reset: %+v", got)
				}
			})
			if tc.lost {
				return
			}
			// The new policy, its marker and its integrity record are lost.
			for _, path := range []string{policy, filepath.Join(filepath.Dir(policy), defaultsMarkerFile), record} {
				resetRemove(t, path)
			}
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				if !r.policyOutage {
					t.Fatal("the earlier reset let a later loss start a new account")
				}
			})
		})
	}
}

func resetRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
