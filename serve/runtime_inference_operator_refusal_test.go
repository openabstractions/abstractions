package main

import (
	"context"
	"strings"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
)

// A caller the operator gate refuses leaves one line naming the action, the
// proven caller and the missing expectation; the answer stays forbidden.
func TestOperatorGateRefusalLogsItsCause(t *testing.T) {
	var lines []string
	o := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: &runtimeRights{}}, report: func(err error) { lines = append(lines, err.Error()) }}
	o.credentials.owner = "501"
	for _, c := range []struct {
		caller inference.Subject
		cause  string
	}{
		{inference.Subject{Program: "/p"}, "account is unproven"},
		{inference.Subject{Account: "501"}, "program is unproven"},
		{inference.Subject{Account: "502", Program: "/p"}, "not this runtime's account 501"},
	} {
		lines = nil
		if word := o.gate(context.Background(), c.caller, ActionProviderManage); word != "forbidden" {
			t.Fatalf("%+v: %q, want forbidden", c.caller, word)
		}
		if len(lines) != 1 || !strings.Contains(lines[0], ActionProviderManage) || !strings.Contains(lines[0], c.cause) {
			t.Fatalf("%+v logged %q, want one line naming %q", c.caller, lines, c.cause)
		}
	}
	// A read that asks which rows the caller may see writes nothing.
	lines = nil
	if reads, err := o.OperatorReads(context.Background(), inference.Subject{Account: "502", Program: "/p"}); err != nil || reads != (inferenceservice.OperatorReads{}) || len(lines) != 0 {
		t.Fatalf("reads %+v, %v, logged %q, want none", reads, err, lines)
	}
}
