package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

func TestSetupStepsOnlyAcceptsTheRegisteredRuntimeLocator(t *testing.T) {
	installed := filepath.Join(t.TempDir(), "openabstractions.exe")
	if err := os.WriteFile(installed, []byte("runtime image fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "openabstractions.exe")
	if err := os.Link(installed, alias); err != nil {
		t.Fatal(err)
	}
	if !identity.SameSubjectProgram(installed, alias) {
		t.Fatal("test alias does not carry the same image file identity")
	}
	selectInstalled := func(context.Context) (bootstrap.Selection, error) {
		return bootstrap.Selection{Endpoint: "installed", Server: listen.ServerExpectation{Program: identity.CanonicalProgramPath(installed)}}, nil
	}
	endpoint := unreachableEndpoint(t)
	for _, useEnvironment := range []bool{false, true} {
		options := serviceOptions{endpoint: endpoint, runtimeProgram: alias}
		if useEnvironment {
			t.Setenv(runtimeEndpointVar, endpoint)
			options.endpoint = ""
		}
		machine, _, panel, err := setupRuntime(t.Context(), options, io.Discard, selectInstalled)
		var usage *oasetup.ExitError
		if !errors.As(err, &usage) || usage.Code != oasetup.ExitUsage || machine != nil || panel != "" {
			t.Fatalf("unregistered alias selected an emitter: %q %v", panel, err)
		}
		options.runtimeProgram = installed
		machine, _, panel, err = setupRuntime(t.Context(), options, io.Discard, selectInstalled)
		want := identity.NormalizeSubjectProgram(filepath.Join(filepath.Dir(installed), oasetup.OaProgramFiles([]string{oasetup.OaPanelProgramStem})[0]))
		if err != nil || machine == nil || panel != want {
			t.Fatalf("registered runtime selected %q, want %q: %v", panel, want, err)
		}
	}
}

func TestSetupStepsPairsExactIDsAcrossCompleteActivityPages(t *testing.T) {
	accepted := func(id, component string) wire.Record {
		return wire.Record{Level: wire.LevelInfo, Time: "2026-11-30T12:00:00Z", Msg: "setup step accepted",
			Attrs: map[string]string{"setup_step": id, "action": "repair", "component": component}}
	}
	const endedAt = "2026-11-30T12:03:00Z"
	var out bytes.Buffer
	err := writeSetupSteps(&out, func(cursor string) (wire.CompleteLogPage, error) {
		switch cursor {
		case "":
			return wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomePage, Next: "next",
				Records: []wire.Record{accepted("step-a", "opencode"), accepted("step-b", "modelhost")}}, nil
		case "next":
			return wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomePage, Next: "end", AtEnd: true,
				Records: []wire.Record{
					{Level: wire.LevelInfo, Msg: "unrelated Panel activity"},
					{Level: wire.LevelInfo, Time: endedAt, Msg: "setup step ended", Attrs: map[string]string{"setup_step": "step-b", "outcome": "failed"}},
				}}, nil
		default:
			t.Fatalf("unexpected setup cursor %q", cursor)
			return wire.CompleteLogPage{}, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	var steps []setupStepReceipt
	if err := json.Unmarshal(out.Bytes(), &steps); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[0].StepID != "step-a" || steps[0].Outcome != "running" || steps[0].EndedAt != "" ||
		steps[1].StepID != "step-b" || steps[1].Outcome != "failed" || steps[1].EndedAt != endedAt {
		t.Fatalf("setup steps %+v", steps)
	}
}

func TestSetupStepsRefusesAnUnpairedEndOrIncompleteRead(t *testing.T) {
	for _, page := range []wire.CompleteLogPage{
		{Outcome: wire.CompleteLogOutcomeIncomplete},
		{Outcome: wire.CompleteLogOutcomePage, Next: "end", AtEnd: true, Records: []wire.Record{
			{Level: wire.LevelInfo, Msg: "setup step ended", Attrs: map[string]string{"setup_step": "orphan", "outcome": "succeeded"}},
		}},
	} {
		var out bytes.Buffer
		err := writeSetupSteps(&out, func(string) (wire.CompleteLogPage, error) { return page, nil })
		if err == nil || out.Len() != 0 {
			t.Fatalf("invalid or incomplete setup ended as %s, %v", out.Bytes(), err)
		}
	}
}
