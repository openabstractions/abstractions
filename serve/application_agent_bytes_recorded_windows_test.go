//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
)

// An unsigned enrollment from an earlier version, without recorded bytes,
// records the bytes of its image at its first match, with no question and
// no lost permission, and holds for those bytes from then on.
func TestAnEarlierUnsignedEnrollmentRecordsItsBytesAtItsFirstMatch(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", 0)
	editMarks(t, r.run, func(marks map[string]selfMark) {
		m := marks["native-agent"]
		agent := *m.Agent
		agent.ImageHash = ""
		m.Agent, m.Trusted, m.Publisher = &agent, false, ""
		marks["native-agent"] = m
	})
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the earlier enrollment was not admitted")
	}
	var recorded string
	editMarks(t, r.run, func(marks map[string]selfMark) { recorded = marks["native-agent"].Agent.ImageHash })
	exe := testProgram(t)
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if want := hex.EncodeToString(sum[:]); recorded != want {
		t.Fatalf("the enrollment recorded %q; want the image's bytes %q", recorded, want)
	}
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the enrollment no longer holds for its recorded bytes")
	}
}
