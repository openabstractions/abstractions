package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// digestReadsWithdrawn is the marker beside the defaults marker that records
// the one withdrawal pass of installed content.read rules on digests.
const digestReadsWithdrawn = "operator-digest-reads-withdrawn"

// withdrawInstalledDigestReads revokes, once, every content.read permit on a
// sha256: resource that an earlier installation wrote for an operator
// program: operators read records through the storage operator@1 and never
// a model file's bytes by installation. A rule the person wrote or answered
// stays. The pass asks nothing, logs each rule it revokes, and records
// itself done only after it read every rule.
func (r *runtimeRights) withdrawInstalledDigestReads(options host.Options) error {
	if options.StorageOperatorPolicy == nil || r.marker == "" || r.policy == nil {
		return nil
	}
	done := filepath.Join(filepath.Dir(r.marker), digestReadsWithdrawn)
	if _, err := os.Stat(done); err == nil {
		return nil
	}
	// Every operator program the installation gives operator.read must
	// already read records through operator@1; otherwise the pass changes
	// nothing and the next start tries again.
	operatorRead := []installationRule{{storageservice.OperatorReadAction, storageservice.OperatorResource}}
	for _, program := range r.operators {
		if len(r.permissionRules(program, operatorRead)) == 0 {
			continue
		}
		subject := rwire.Subject{Account: r.owner, Program: program}
		if d := r.policy.Decide(subject, storageservice.OperatorReadAction, storageservice.OperatorResource); d.Outcome != rwire.DecisionOutcomePermitted {
			slog.Info("The installed content.read rules on model files stay until operator.read is in place", "program", program, "outcome", d.Outcome.String())
			return nil
		}
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		return err
	}
	var errs []error
	for _, rule := range snapshot.Rules {
		if rule.Action != contentReadAction || !strings.HasPrefix(rule.Resource, "sha256:") || !rule.Permit ||
			rule.Subject.Account != r.owner || !r.isOperator(rule.Subject.Program) {
			continue
		}
		read := r.policy.ReadRule(rule.Subject, rule.Action, rule.Resource)
		switch read.Outcome {
		case rwire.RuleReadOutcomeFound:
		case rwire.RuleReadOutcomeUnknown, rwire.RuleReadOutcomeExpired:
			continue
		default:
			errs = append(errs, errors.New("rights: the installed digest read on "+rule.Resource+" read "+read.Outcome.String()))
			continue
		}
		if read.Record == nil || !r.installedRule(*read.Record) {
			continue
		}
		if err := r.policy.Revoke(rule.Subject, rule.Action, rule.Resource); err != nil {
			errs = append(errs, err)
			continue
		}
		slog.Info("An installed content.read rule on a model file was withdrawn; operators read records through the storage operator listing", "program", rule.Subject.Program, "resource", rule.Resource)
	}
	if len(errs) == 0 {
		errs = append(errs, os.WriteFile(done, []byte("withdrawn\n"), 0o600))
	}
	return errors.Join(errs...)
}
