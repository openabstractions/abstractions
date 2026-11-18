package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

func TestActivityCompletesAnAdvancingStream(t *testing.T) {
	var out bytes.Buffer
	var cursors []string
	err := writeActivity(&out, func(cursor string) (wire.CompleteLogPage, error) {
		cursors = append(cursors, cursor)
		result := wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomePage}
		switch cursor {
		case "":
			result.Next = "empty-progress"
		case "empty-progress":
			result.Next = "end-cursor"
			result.AtEnd = true
			result.Records = []wire.Record{{
				Schema: 1, Time: "2026-11-30T12:00:00Z", Level: 4, Msg: "retained row",
			}}
		default:
			t.Fatalf("unexpected cursor %q", cursor)
		}
		return result, nil
	})
	if err != nil || !slices.Equal(cursors, []string{"", "empty-progress"}) {
		t.Fatalf("cursor chain %v, err %v", cursors, err)
	}
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte{'\n'})
	if len(lines) != 4 {
		t.Fatalf("activity stream %s", out.Bytes())
	}
	var first, last activityPage
	if err := json.Unmarshal(lines[0], &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(lines[1], &last); err != nil {
		t.Fatal(err)
	}
	if first != (activityPage{Kind: "page", Next: "empty-progress"}) ||
		last != (activityPage{Kind: "page", Cursor: "empty-progress", Next: "end-cursor", Records: 1}) {
		t.Fatalf("page frames %+v %+v", first, last)
	}
	record, err := wire.DecodeRecord(lines[2])
	if err != nil || record.Msg != "retained row" {
		t.Fatalf("canonical record %+v, %v", record, err)
	}
	if string(lines[3]) != `{"kind":"end","cursor":"end-cursor"}` {
		t.Fatalf("end marker %s", lines[3])
	}
}

func TestActivityRefusedOrIncompleteStreamHasNoEndMarker(t *testing.T) {
	for _, tc := range []struct {
		name string
		last wire.CompleteLogPage
		err  error
	}{
		{name: "not permitted", last: wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomeNotPermitted}},
		{name: "withheld row", last: wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomeIncomplete}},
		{name: "retention gap", last: wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomeGap}},
		{name: "failed connection", err: errors.New("runtime closed")},
		{name: "missing end cursor", last: wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomePage, AtEnd: true}},
		{name: "loop", last: wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomePage, Next: "continued"}},
		{name: "terminal cursor repeated with records", last: wire.CompleteLogPage{
			Outcome: wire.CompleteLogOutcomePage, Next: "continued", AtEnd: true, Records: []wire.Record{{Schema: 1}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := writeActivity(&out, func(cursor string) (wire.CompleteLogPage, error) {
				if cursor == "" {
					return wire.CompleteLogPage{Outcome: wire.CompleteLogOutcomePage, Next: "continued"}, nil
				}
				return tc.last, tc.err
			})
			if err == nil || bytes.Contains(out.Bytes(), []byte(`"kind":"end"`)) {
				t.Fatalf("incomplete stream succeeded: %s, %v", out.Bytes(), err)
			}
		})
	}
}

func TestActivityRequiresProofForNamedEndpoint(t *testing.T) {
	program := testProgram(t)
	endpoint := unreachableEndpoint(t)
	t.Setenv(runtimeEndpointVar, endpoint)
	for _, testFlags := range [][]string{nil, {"--endpoint", endpoint}} {
		var out, diagnostics bytes.Buffer
		args := append([]string{"--app", program, "--json"}, testFlags...)
		err := activityCommand(withRuntimeProgram(t, args), &out, &diagnostics)
		var usage *oasetup.ExitError
		if !errors.As(err, &usage) || usage.Code != oasetup.ExitUsage || out.Len() != 0 ||
			!bytes.Contains(diagnostics.Bytes(), []byte("requires --runtime-program")) {
			t.Fatalf("named endpoint without proof: %v, %s, %s", err, diagnostics.Bytes(), out.Bytes())
		}
	}
}
