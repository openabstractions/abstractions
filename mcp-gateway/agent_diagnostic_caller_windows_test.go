package main

import (
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

func TestAgentDiagnosticCreatingCallerRetainsNetworkDriveRefusal(t *testing.T) {
	dir, program := diagnosticCallerFixture(t)
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 || volume[1] != ':' {
		t.Fatal("fixture state has no native drive letter", volume)
	}
	restore := fileid.TreatDriveAsNetwork(volume[0])
	defer restore()
	if d := newAgentDiagnostic(testCaller(t), dir, program); d != nil {
		d.close()
		t.Fatal("creating caller bypassed network-drive refusal")
	}
}
