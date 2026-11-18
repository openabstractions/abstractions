package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestPermissionAdoptionHandlesUnfinishedDefaultReset(t *testing.T) {
	for _, tc := range []struct {
		name           string
		alreadyAdopted bool
		badManifest    bool
	}{
		{name: "unfinished reset"},
		{name: "unreadable manifest", badManifest: true},
		{name: "unfinished reset with adoption entry", alreadyAdopted: true},
		{name: "unreadable manifest with adoption entry", alreadyAdopted: true, badManifest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, _ := isolatedRuntime(t)
			state := options.stateDir
			decisions := filepath.Join(state, "rights", "decisions.json")
			settings := filepath.Join(state, "inference", inferenceHostsFile)
			marker := filepath.Join(state, "rights", defaultsMarkerFile)
			const stamp = "20261201T090000.000000000Z"
			const saved = "saved policy from before the reset"
			const emptyHosts = `{"local":[]}`
			writeStateFile(t, decisions, saved)
			writeStateFile(t, settings, emptyHosts)
			if err := moveSettings(t.Context(), []string{decisions, settings}, stamp, os.Rename, io.Discard); err != nil {
				t.Fatal(err)
			}
			// The manifest is the reset owner's own output. Put the harmless
			// second file back to model an interruption before that move.
			if err := os.Rename(settings+".oa-reset-"+stamp, settings); err != nil {
				t.Fatal(err)
			}
			backup := decisions + ".oa-reset-" + stamp
			if tc.badManifest {
				writeStateFile(t, backup+".manifest.json", "{")
			}
			var markerBefore []byte
			if tc.alreadyAdopted {
				data, err := markerBytes(map[appliedRule]bool{automaticPermissionAdoption: true})
				if err != nil {
					t.Fatal(err)
				}
				markerBefore = data
				writeStateFile(t, marker, string(data))
			}
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				if !r.policyOutage || !r.policy.StateRequired {
					t.Fatal("startup with missing policy and an unfinished reset did not hold Rights")
				}
				if _, err := os.Lstat(decisions); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("startup made a policy during an unfinished reset: %v", err)
				}
				if tc.alreadyAdopted {
					if got, err := os.ReadFile(marker); err != nil || !bytes.Equal(got, markerBefore) {
						t.Errorf("startup changed the retained adoption marker: %v", err)
					}
				} else if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("startup made a marker during an unfinished reset: %v", err)
				}
				if !r.automaticReceipts.adoptionPending.Load() {
					t.Error("startup released the adoption hold")
				}
				subject := rwire.Subject{Account: r.owner, Program: r.operators[0]}
				if got := r.policy.ReadRule(subject, host.ConfigEditAction, host.ConfigEditResource); got.Outcome != rwire.RuleReadOutcomeUnavailable {
					t.Errorf("startup read a policy during an unfinished reset: %+v", got)
				}
			})
			resetRead(t, backup, saved)
		})
	}
}
