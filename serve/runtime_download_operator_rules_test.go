package main

import (
	"slices"
	"testing"

	downloadoperators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// composedDownloadExecutor is the job executor the runtime composes for the
// native download backend: the download execution, given the credentials
// applier, under the inference job executor.
func composedDownloadExecutor(t *testing.T) acceptanceprovider.Executor {
	t.Helper()
	base := newDownloadExecutor(nil)
	var credentials *runtimeCredentials
	return &runtimeInferenceJobExecutor{base: credentials.executor(base), inference: inference.NewJobExecution(nil, nil, nil)}
}

// Beside a composed job executor that serves the download operator, every
// operator program holds both download actions on
// abstraction.download/operator@1 by installation, and the runtime enforces
// the operator's catalogue beside the job's. Without the operator neither
// appears (DL-O1, ruling 2026-11-23 Rights).
func TestInstallationRulesGiveOperatorsTheDownloadOperator(t *testing.T) {
	want := []installationRule{
		{host.DownloadOperatorReadAction, host.DownloadOperatorResource},
		{host.DownloadScheduleRaiseAction, host.DownloadOperatorResource},
	}
	o := host.Options{JobRoot: t.TempDir(), JobExecutor: composedDownloadExecutor(t)}
	if server, ok := o.JobExecutor.(acceptanceprovider.KindOperatorServer); !ok || server.KindOperatorContract() != host.DownloadOperatorResource {
		t.Fatal("the composed job executor serves no download operator")
	}
	rules := installationRules(o, nil)
	for _, rule := range want {
		if !slices.Contains(rules, rule) {
			t.Fatalf("installation rules lack %s on %s: %+v", rule.Action, rule.Resource, rules)
		}
	}
	actions := runtimeComposedActions(o)
	for _, action := range append(append([]string{}, jobapi.ResourceActions...), downloadoperators.ResourceActions...) {
		if !slices.Contains(actions, action) {
			t.Fatalf("composed actions lack %s: %q", action, actions)
		}
	}
	// Each operator program holds both rules once installed.
	r := testRights(t, t.TempDir())
	if err := r.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	for _, program := range r.operators {
		subject := rwire.Subject{Account: r.owner, Program: program}
		for _, rule := range want {
			read := r.policy.ReadRule(subject, rule.Action, rule.Resource)
			if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy {
				t.Fatalf("%s rule %s on %s: %+v", program, rule.Action, rule.Resource, read)
			}
		}
	}

	// A job executor without the download operator composes neither.
	without := host.Options{JobRoot: t.TempDir(), JobExecutor: &runtimeInferenceJobExecutor{base: &preservedJobExecutor{}, inference: inference.NewJobExecution(nil, nil, nil)}}
	for _, rule := range installationRules(without, nil) {
		if rule.Resource == host.DownloadOperatorResource {
			t.Fatalf("an executor without the operator installs %s", rule.Action)
		}
	}
	for _, action := range runtimeComposedActions(without) {
		if slices.Contains(downloadoperators.ResourceActions, action) {
			t.Fatalf("an executor without the operator composes %s", action)
		}
	}
}

// An account a 0.9.0 runtime set up holds the operator's read and raise.
// The next start of this version adds Try again for every operator program
// and Delete partial file for the Panel alone, keeping what was there.
func TestUpdatedAccountGetsTryAgainAndDeletePartial(t *testing.T) {
	o := host.Options{JobRoot: t.TempDir(), JobExecutor: composedDownloadExecutor(t)}
	actions, rules := runtimeComposedActions(o), installationRules(o, nil)
	old := func(action string) bool {
		return action == host.DownloadRestartAction || action == host.DownloadPartialDeleteAction
	}
	state := t.TempDir()
	before := testRights(t, state)
	before.panels.imagePaths = []string{before.operators[1]}
	if err := before.install(slices.DeleteFunc(slices.Clone(actions), old), slices.DeleteFunc(slices.Clone(rules), func(r installationRule) bool { return old(r.Action) })); err != nil {
		t.Fatal(err)
	}
	after := testRights(t, state)
	after.panels.imagePaths = []string{after.operators[1]}
	if err := after.install(actions, rules); err != nil {
		t.Fatal(err)
	}
	runtimeImage, panel := after.operators[0], after.operators[1]
	holds := func(program, action string) bool {
		read := after.policy.ReadRule(rwire.Subject{Account: after.owner, Program: program}, action, host.DownloadOperatorResource)
		return read.Outcome == rwire.RuleReadOutcomeFound && read.Record.Rule.Permit
	}
	for _, c := range []struct {
		program, action string
		want            bool
	}{
		{panel, host.DownloadOperatorReadAction, true},
		{panel, host.DownloadRestartAction, true},
		{panel, host.DownloadPartialDeleteAction, true},
		{runtimeImage, host.DownloadRestartAction, true},
		{runtimeImage, host.DownloadPartialDeleteAction, false},
	} {
		if got := holds(c.program, c.action); got != c.want {
			t.Errorf("after the update %s holds %s: %v, want %v", c.program, c.action, got, c.want)
		}
	}
}
