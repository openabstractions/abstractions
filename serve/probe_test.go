package main

import (
	"bytes"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	oaprobe "github.com/openabstractions/abstraction-facade/go/probe"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

func TestProbeRightsExitUsesEvaluatedOwner(t *testing.T) {
	for _, outcome := range []string{"permitted", "denied", "not_granted", "unknown_action", "invalid", "forbidden", "unavailable", "future", ""} {
		decision, _ := rightswire.ParseDecisionOutcome(outcome)
		err := probeExit(endpointInstalled, probeResult{Capability: "rights", Operation: "decide", Outcome: outcome})
		if (err == nil) != enforce.Evaluated(decision) {
			t.Fatalf("outcome %q: evaluated=%v err=%v", outcome, enforce.Evaluated(decision), err)
		}
	}
}

type probeResult = oaprobe.Result

// runProbe runs the probe command and decodes each JSON result it printed.
func runProbeCommand(t *testing.T, args ...string) ([]probeResult, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	err := probeCommand(withRuntimeProgram(t, append(args, "--json")), &out, &diagnostics)
	var results []probeResult
	decoder := json.NewDecoder(&out)
	for decoder.More() {
		var r probeResult
		if decodeErr := decoder.Decode(&r); decodeErr != nil {
			t.Fatalf("probe %v printed %q: %v", args, out.String(), decodeErr)
		}
		results = append(results, r)
	}
	return results, err
}

func runRightsCommand(t *testing.T, args ...string) (rightsReply, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	err := rightsCommand(withRuntimeProgram(t, append(args, "--json")), &out, &diagnostics)
	var reply rightsReply
	if out.Len() > 0 {
		if decodeErr := json.Unmarshal(out.Bytes(), &reply); decodeErr != nil {
			t.Fatalf("rights %v printed %q: %v", args, out.String(), decodeErr)
		}
	}
	return reply, err
}

func unreachableEndpoint(t *testing.T) string {
	if runtime.GOOS == "windows" {
		return testPipe("oa-probe-absent", "r")
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(shortSocketDir(t), "absent.sock")
	}
	return filepath.Join(t.TempDir(), "absent.sock")
}

// With no runtime every probe answers runtime_unavailable, as a result, and
// usage mistakes stop before anything is sent.
func TestProbeWithNoRuntimeIsRuntimeUnavailable(t *testing.T) {
	endpoint := unreachableEndpoint(t)
	for _, spec := range oaprobe.List() {
		args := []string{spec.Capability, spec.Operation}
		switch {
		case spec.Argument == "":
		case spec.Capability == "storage":
			args = append(args, "sha256:"+strings.Repeat("0", 64))
		case spec.Capability == "rights":
			args = append(args, host.ConfigEditAction, host.ConfigEditResource)
		case spec.Capability == "jobs":
			args = append(args, "http://127.0.0.1:9/probe")
		default:
			args = append(args, "hf:org/model")
		}
		results, err := runProbeCommand(t, append(args, "--endpoint", endpoint, "--timeout", "2s")...)
		assertExit(t, err, oasetup.ExitNotResolved, strings.Join(args, " "))
		if len(results) != 1 || results[0].Outcome != "runtime_unavailable" || results[0].Resolution != "runtime_unavailable" || results[0].Contract != spec.Contract {
			t.Fatalf("%v with no runtime: %+v", args, results)
		}
		if results[0].Subject.Program == "" || results[0].Subject.Account == "" {
			t.Fatalf("%v names no subject: %+v", args, results[0])
		}
	}
	// probe all on a dead runtime exits not-resolved with the plain
	// no-runtime message, after printing every result (backlog O-2).
	results, err := runProbeCommand(t, "all", "--endpoint", endpoint, "--timeout", "2s")
	exit := assertExit(t, err, oasetup.ExitNotResolved, "probe all")
	if msg := exit.Error(); !strings.Contains(msg, "probe all: no runtime listens at "+endpoint) {
		t.Fatalf("probe all with no runtime says %q", msg)
	}
	if !strings.Contains(strings.Join(strings.Fields(probeUsage()), " "), "probe all exits 1 when a call reached no runtime") {
		t.Fatal("probe help no longer states the probe all exit rule")
	}
	if len(results) < 8 {
		t.Fatalf("probe all with no runtime: %+v", results)
	}
	for _, r := range results {
		if r.Outcome != "runtime_unavailable" {
			t.Fatalf("probe all result %+v", r)
		}
	}
	for _, bad := range [][]string{
		{"nothing"}, {"config", "delete"}, {"storage", "read"}, {"jobs", "inventory", "extra"},
		{"rights", "decide", "only-action"}, {"config", "--runtime-program", `C:\x.exe`},
		{"config", "--endpoint", endpoint, "--runtime-program", "relative"}, {"config", "--timeout", "0s", "--endpoint", endpoint},
	} {
		_, err := runProbeCommand(t, bad...)
		assertExit(t, err, oasetup.ExitUsage, strings.Join(bad, " "))
	}
	// Help lists every probe of the shared list, and says which one writes.
	var help, diagnostics bytes.Buffer
	if err := probeCommand(nil, &help, &diagnostics); err != nil {
		t.Fatal(err)
	}
	for _, p := range oaprobe.List() {
		line := ""
		for _, l := range strings.Split(help.String(), "\n") {
			if f := strings.Fields(l); len(f) >= 2 && f[0] == p.Capability && strings.TrimSuffix(f[1], "*") == p.Operation {
				line = l
				break
			}
		}
		if line == "" || strings.Contains(line, "WRITES") != p.Writes || strings.Contains(line, p.Operation+"*") != p.Default {
			t.Fatalf("help line for %s %s: %q", p.Capability, p.Operation, line)
		}
	}
	defaulted, err := runProbeCommand(t, "config", "--endpoint", endpoint, "--timeout", "2s")
	assertExit(t, err, oasetup.ExitNotResolved, "config default")
	if len(defaulted) != 1 || defaulted[0].Operation != "read" {
		t.Fatalf("probe config ran %+v", defaulted)
	}
	dir := t.TempDir()
	if !probeClient(filepath.Join(dir, "openabstractions-probe")) || !probeClient(filepath.Join(dir, "openabstractions-probe.exe")) || probeClient(filepath.Join(dir, "openabstractions")) {
		t.Fatal("probe client name detection")
	}
	// The name compares as the file system compares names: another case is
	// the same program where names ignore case (Windows) and another name
	// elsewhere.
	upper := "OpenAbstractions-Probe.EXE"
	if got, want := probeClient(filepath.Join(dir, upper)), identity.SamePathName(upper, "openabstractions-probe.exe"); got != want {
		t.Fatalf("probe client %q detected %t, want %t", upper, got, want)
	}
}
