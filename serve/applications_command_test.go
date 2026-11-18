package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const applicationCommandAnnouncerArg = "-oa-applications-command-announcer"

func init() {
	if len(os.Args) == 3 && os.Args[1] == applicationCommandAnnouncerArg {
		os.Exit(runApplicationCommandAnnouncer(os.Args[2]))
	}
}

func runApplicationCommandAnnouncer(endpoint string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	apps, err := announcerMachine(endpoint).ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return 2
	}
	result, err := apps.WithContext(ctx).Announce(wire.ApplicationPresence{Application: "editor", LeaseMs: 60000,
		Interfaces: []wire.ApplicationInterface{{Name: "tools", Protocol: "mcp", Contract: "example/tools@1"}},
		Contexts:   []wire.ApplicationContext{{Name: "document-1", Title: "Example document", Revision: "r1"}}})
	if err != nil || result.Outcome != wire.ApplicationOutcomeApplied {
		return 3
	}
	return 0
}

func setApplicationCommandRule(t *testing.T, options runtimeFlags, program, action, resource string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListPolicyContext(ctx, "", 1)
	if err != nil || page.Outcome.String() != "page" {
		t.Fatalf("policy revision: %+v %v", page, err)
	}
	rule := rights.PolicyRule{Subject: rights.Subject{Account: probeSelf().Account, Program: filepath.Clean(program)}, Action: action, Resource: resource, Permit: true}
	edit, err := operator.SetRuleContext(ctx, page.Revision, rule)
	if err != nil || edit.Outcome.String() != "applied" {
		t.Fatalf("set %s for %s: %+v %v", action, program, edit, err)
	}
}

func TestApplicationsCommandListsFilteredMetadataAndReusesReadyPresence(t *testing.T) {
	options := gatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	apps, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	program := copyTestBinary(t, "oa-applications-command-fixture")
	descriptor := wire.ApplicationDescriptor{Name: "editor", Title: "Example editor", Program: program, StartGuidance: "private guidance",
		Activation: &wire.ApplicationActivationRecipe{Arguments: []string{"--must-not-launch"}, Readiness: wire.ApplicationInterface{Name: "tools", Protocol: "mcp", Contract: "example/tools@1"}, ReadinessTimeoutMs: 5000}}
	// The person allowed the editor's name for its program: an operator's
	// registration of another program meets the receiver-name check.
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	rightsOperator, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	policyPage, err := rightsOperator.ListPolicyContext(ctx, "", 1)
	if err != nil || policyPage.Outcome != rights.PolicyPageOutcomePage {
		t.Fatalf("list policy: %+v %v", policyPage, err)
	}
	name := rights.PolicyRule{Subject: rights.Subject{Account: account.Uid, Program: identity.NormalizeSubjectProgram(program)}, Action: grants.ApplicationReceiveAction, Resource: "app:editor", Permit: true}
	if edit, err := rightsOperator.SetRuleContext(ctx, policyPage.Revision, name); err != nil || edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatalf("allow the editor's name: %+v %v", edit, err)
	}
	if change, err := apps.WithContext(ctx).Register(descriptor); err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v %v", change, err)
	}

	var hidden bytes.Buffer
	if err := applicationsCommand(withRuntimeProgram(t, []string{"list", "--endpoint", options.endpoint, "--json", "--timeout", "10s"}), &hidden, io.Discard); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hidden.String(), "editor") || strings.Contains(hidden.String(), program) {
		t.Fatalf("permission-filtered listing disclosed editor: %s", hidden.String())
	}

	var denied bytes.Buffer
	err = applicationsCommand(withRuntimeProgram(t, []string{"activate", "editor", "--endpoint", options.endpoint, "--json", "--timeout", "10s"}), &denied, io.Discard)
	assertExit(t, err, oasetup.ExitRefusedCall, "applications activate without a grant")
	if !strings.Contains(denied.String(), `"outcome":"forbidden"`) {
		t.Fatalf("typed activation refusal missing: %s %v", denied.String(), err)
	}
	if !applicationTransportProvesSession(t) {
		t.Skip("application session proof unavailable on this host")
	}

	setApplicationCommandRule(t, options, program, ActionApplicationAnnounce, "app:editor")
	cmd := exec.Command(program, applicationCommandAnnouncerArg, options.endpoint)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("announcer: %v\n%s", err, output)
	}
	self := probeSelf().Program
	setApplicationCommandRule(t, options, self, ActionApplicationRead, "app:editor")
	setApplicationCommandRule(t, options, self, ActionApplicationActivate, "app:editor")

	var listed bytes.Buffer
	if err := applicationsCommand(withRuntimeProgram(t, []string{"list", "--endpoint", options.endpoint, "--json", "--timeout", "10s"}), &listed, io.Discard); err != nil {
		t.Fatal(err)
	}
	var page applicationListOutput
	if err := json.Unmarshal(listed.Bytes(), &page); err != nil || len(page.Applications) != 1 || len(page.Applications[0].Instances) != 1 {
		t.Fatalf("list: %v %s", err, listed.String())
	}
	if page.Applications[0].Name != "editor" || page.Applications[0].Instances[0].Contexts[0].Title != "Example document" {
		t.Fatalf("projected list: %+v", page)
	}
	if strings.Contains(listed.String(), program) || strings.Contains(listed.String(), "private guidance") || strings.Contains(listed.String(), "must-not-launch") {
		t.Fatalf("listing disclosed operator-only fields: %s", listed.String())
	}

	var activated bytes.Buffer
	if err := applicationsCommand(withRuntimeProgram(t, []string{"activate", "editor", "--endpoint", options.endpoint, "--json", "--timeout", "10s"}), &activated, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result applicationActivationOutput
	if err := json.Unmarshal(activated.Bytes(), &result); err != nil || result.Outcome != "ready" || result.Started || result.Instance == "" {
		t.Fatalf("activate reused presence: %+v %v %s", result, err, activated.String())
	}
}

func TestApplicationsCommandUsageAndAbsentRuntime(t *testing.T) {
	for _, args := range [][]string{{"unknown"}, {"list", "extra"}, {"activate"}, {"activate", "editor", "extra"}, {"remove"}, {"remove", "editor", "extra"}, {"list", "--timeout", "-1s"}} {
		err := applicationsCommand(withRuntimeProgram(t, args), io.Discard, io.Discard)
		assertExit(t, err, oasetup.ExitUsage, strings.Join(args, " "))
	}
	var help bytes.Buffer
	if err := applicationsCommand([]string{"--help"}, &help, io.Discard); err != nil || !strings.Contains(help.String(), "activate <name>") || !strings.Contains(help.String(), "remove <name>") {
		t.Fatalf("help: %v %s", err, help.String())
	}
	err := applicationsCommand(withRuntimeProgram(t, []string{"list", "--endpoint", unreachableEndpoint(t), "--timeout", "2s"}), io.Discard, io.Discard)
	assertExit(t, err, oasetup.ExitNotResolved, "applications list without runtime")
	// activate's argument format is not checked client-side (item 1, round
	// 5): exactly one argument of any shape, including one that looks like a
	// path, reaches the runtime's own not-ready/unknown outcome instead of a
	// usage mistake.
	err = applicationsCommand(withRuntimeProgram(t, []string{"activate", "../editor", "--endpoint", unreachableEndpoint(t), "--timeout", "2s"}), io.Discard, io.Discard)
	assertExit(t, err, oasetup.ExitNotResolved, "applications activate ../editor without runtime")
}

// TestApplicationsActivateArgumentCount is item 1's own test: one argument
// reaches the runtime's own outcome, whatever its format; zero or two are
// still the usage mistake, unchanged.
func TestApplicationsActivateArgumentCount(t *testing.T) {
	endpoint := unreachableEndpoint(t)
	// Exactly one argument, even one no registered application could be
	// named (mixed case; providerName, the registry's own format, is
	// lowercase-only): the runtime decides unknown, not this command.
	err := applicationsCommand(withRuntimeProgram(t, []string{"activate", "SingleName", "--endpoint", endpoint, "--timeout", "2s"}), io.Discard, io.Discard)
	assertExit(t, err, oasetup.ExitNotResolved, "activate SingleName")
	err = applicationsCommand(withRuntimeProgram(t, []string{"remove", "editor", "--endpoint", endpoint, "--timeout", "2s"}), io.Discard, io.Discard)
	assertExit(t, err, oasetup.ExitNotResolved, "remove editor without runtime")
	for _, args := range [][]string{{"activate"}, {"activate", "one", "two"}, {"remove"}, {"remove", "one", "two"}} {
		err := applicationsCommand(withRuntimeProgram(t, append(args, "--endpoint", endpoint, "--timeout", "2s")), io.Discard, io.Discard)
		assertExit(t, err, oasetup.ExitUsage, strings.Join(args, " "))
	}
}

func TestApplicationsRemoveDeletesARegisteredApplicationAndReportsAnUnknownOne(t *testing.T) {
	options := gatedRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	apps, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	program := copyTestBinary(t, "oa-applications-remove-fixture")
	descriptor := wire.ApplicationDescriptor{Name: "editor", Title: "Example editor", Program: program}
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	if change, err := registerAllowingName(t, ctx, machine, descriptor.Name, func() (wire.ApplicationChange, error) { return apps.WithContext(ctx).Register(descriptor) }); err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v %v", change, err)
	}

	var removed bytes.Buffer
	if err := applicationsCommand(withRuntimeProgram(t, []string{"remove", "editor", "--endpoint", options.endpoint, "--timeout", "10s"}), &removed, io.Discard); err != nil {
		t.Fatal(err)
	}
	if removed.String() != "removed editor\n" {
		t.Fatalf("removal sentence: %q", removed.String())
	}

	var again bytes.Buffer
	err = applicationsCommand(withRuntimeProgram(t, []string{"remove", "editor", "--endpoint", options.endpoint, "--json", "--timeout", "10s"}), &again, io.Discard)
	assertExit(t, err, oasetup.ExitUncertain, "applications remove of an already removed application")
	var result applicationRemovalOutput
	if err := json.Unmarshal(again.Bytes(), &result); err != nil || result.Outcome != "unknown" || result.Application != "editor" {
		t.Fatalf("typed removal refusal: %+v %v %s", result, err, again.String())
	}
	err = applicationsCommand(withRuntimeProgram(t, []string{"remove", "never-registered", "--endpoint", options.endpoint, "--timeout", "10s"}), io.Discard, io.Discard)
	assertExit(t, err, oasetup.ExitUncertain, "applications remove of an unknown application")
}

func TestCredentialAndInferenceHelpNameCurrentHostedRequirements(t *testing.T) {
	var credentialsHelp bytes.Buffer
	if err := credentialsCommand([]string{"--help"}, strings.NewReader(""), &credentialsHelp, io.Discard); err != nil ||
		!strings.Contains(credentialsHelp.String(), "abstraction.router/router@1") {
		t.Fatalf("credentials help: %v\n%s", err, credentialsHelp.String())
	}
	var inferenceHelp bytes.Buffer
	if err := inferenceCommand([]string{"--help"}, &inferenceHelp, io.Discard); err != nil ||
		!strings.Contains(inferenceHelp.String(), "image, live") || !strings.Contains(inferenceHelp.String(), "all six") {
		t.Fatalf("inference help: %v\n%s", err, inferenceHelp.String())
	}
}

// The command line lists an app's title as DisplayTitle shows it: a title
// with a platform mark whose program no vendor signed reads as its file name.
func TestApplicationsListShowsTitlesAsPeopleReadThem(t *testing.T) {
	marks := identity.TitleMarks()
	if len(marks) == 0 {
		t.Skip("no vendor owns a title mark on this platform")
	}
	program := filepath.Join(t.TempDir(), "notes.exe")
	if err := os.WriteFile(program, []byte("unsigned"), 0o600); err != nil {
		t.Fatal(err)
	}
	page := wire.ApplicationPage{Applications: []wire.ApplicationEntry{{Descriptor: wire.ApplicationDescriptor{
		Name: "example.notes", Program: program, Title: marks[0].Word + " Security"}}}}
	out := projectApplications(page)
	if len(out.Applications) != 1 || !strings.HasPrefix(out.Applications[0].Title, "notes") {
		t.Fatalf("listed %+v, want the file name notes", out.Applications)
	}
}

// announcerMachine is the announcer child's resolver, over XPC expecting
// this test program as the server.
func announcerMachine(endpoint string) *client.Machine {
	if server := fixtureServer(endpoint); server != nil {
		return client.NewVerified(endpoint, *server)
	}
	return client.New(endpoint)
}
