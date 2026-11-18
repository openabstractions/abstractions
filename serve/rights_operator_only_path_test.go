package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// TestRightsOperatorOnlyChild is the other program of
// TestRightsOnlyTheOperatorEditsPermissions. It lists the policy and grants
// itself a permission through the runtime the environment names, and prints
// both outcomes.
func TestRightsOperatorOnlyChild(t *testing.T) {
	endpoint, program := os.Getenv("OA_OPERATOR_ONLY_ENDPOINT"), os.Getenv("OA_OPERATOR_ONLY_RUNTIME")
	if endpoint == "" || program == "" {
		return
	}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	who, _, err := principal()
	if err != nil {
		t.Fatal(err)
	}
	operator, err := client.NewVerified(endpoint, listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(program)}).ResolveRightsOperator(ctx, local)
	if err != nil {
		fmt.Println("PROBE resolve refused")
		return
	}
	page, err := operator.ListPolicyContext(ctx, "", 1)
	list := page.Outcome.String()
	if err != nil {
		list = "error"
	}
	self := rightsclient.Subject{Account: probeSelf().Account, Program: testProgram(t)}
	edit, err := operator.SetRuleForContext(ctx, "fixture-revision", rightsclient.PolicyRule{Subject: self, Action: grants.NotificationPostAction, Resource: "account", Permit: true}, 0, "")
	set := edit.Outcome.String()
	if err != nil {
		set = "error"
	}
	fmt.Println("PROBE", list, set)
}

// TestRightsOnlyTheOperatorEditsPermissions starts the runtime and runs
// another program, a copy of this test binary under another name, against
// its rights operator. The other program can neither read nor edit the
// policy, and its permission stays unset; the runtime's operator reads it.
func TestRightsOnlyTheOperatorEditsPermissions(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startRevokeRuntime(t, options)
	other := copyTestBinaryTo(t, t.TempDir(), "Other App")
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, other, "-test.run=^TestRightsOperatorOnlyChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "OA_OPERATOR_ONLY_ENDPOINT="+options.endpoint, "OA_OPERATOR_ONLY_RUNTIME="+testProgram(t))
	out, err := cmd.CombinedOutput()
	var probe string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "PROBE ") {
			probe = strings.TrimSpace(line)
		}
	}
	if err != nil || probe == "" {
		t.Fatalf("the other program: %v\n%s", err, out)
	}
	if probe != "PROBE resolve refused" {
		fields := strings.Fields(probe)
		if len(fields) != 3 || fields[1] == rwire.PolicyPageOutcomePage.String() || fields[2] == rwire.PolicyEditOutcomeApplied.String() {
			t.Fatalf("the other program reached the policy: %s", probe)
		}
	}
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	subject := rightsclient.Subject{Account: probeSelf().Account, Program: identity.CanonicalProgramPath(filepath.Clean(other))}
	read, err := operator.ReadRuleContext(ctx, subject, grants.NotificationPostAction, "account")
	if err != nil || read.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("the other program's rule: %+v %v (%s)", read, err, probe)
	}
	t.Log(probe)
}
