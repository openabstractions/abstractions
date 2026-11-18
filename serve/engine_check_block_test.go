package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	inference "github.com/openabstractions/abstraction-inference/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// A person's Block on the check's history.read rule stops the check with its
// plain message, and the Block stays in place.
func TestEngineCheckLogReadStopsAtABlock(t *testing.T) {
	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	deadline, _ := ctx.Deadline()
	machine := client.NewVerified(person.endpoint, runtimeExpectation(t))
	operator, err := machine.ResolveRightsOperatorV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(t.TempDir(), "check.exe")
	subject := rights.Subject{Account: probeSelf().Account, Program: self}
	modelhostd := filepath.Join(t.TempDir(), "modelhostd.exe")
	selection := logReadSelection(modelhostd)
	// The runtime's own records, such as the test program's image pin, can
	// move the revision between the read and the edit.
	for attempt := 0; ; attempt++ {
		read, err := operator.ReadSelectorRuleContext(ctx, subject, selection)
		if err != nil {
			t.Fatal(err)
		}
		edit, err := operator.SetSelectorRuleContext(ctx, read.Revision, rightswire.SelectorRule{Subject: subject, Selection: selection, Permit: false}, 0, "the person's Block")
		if err == nil && edit.Outcome == rightswire.PolicyEditOutcomeApplied {
			break
		}
		if err != nil || edit.Outcome != rightswire.PolicyEditOutcomeConflict || attempt+1 >= engineCheckEditAttempts {
			t.Fatalf("the Block: %+v %v", edit, err)
		}
	}

	c := &engineCheck{w: newWaiting(time.Until(deadline)), machine: machine, self: self, account: subject.Account}
	if err := c.permitLogRead(modelhostd); !errors.Is(err, errEngineCheckBlock) {
		t.Fatalf("permitLogRead under a Block: %v", err)
	}
	after, err := operator.ReadSelectorRuleContext(ctx, subject, selection)
	if err != nil || after.Outcome != rightswire.RuleReadOutcomeFound || after.Record == nil || after.Record.Rule.Permit {
		t.Fatalf("the Block did not stay: %+v %v", after, err)
	}
}

// blockAfterRead writes a Block through the real operator right after the
// writer's first read, so the writer's edit meets a moved revision.
type blockAfterRead struct {
	*rights.Operator
	block func()
}

func (b *blockAfterRead) ReadRuleContext(ctx context.Context, subject rights.Subject, action, resource string) (rightswire.RuleRead, error) {
	read, err := b.Operator.ReadRuleContext(ctx, subject, action, resource)
	if b.block != nil {
		b.block()
		b.block = nil
	}
	return read, err
}

type blockAfterSelectorRead struct {
	*rights.SelectorOperator
	block func()
}

func (b *blockAfterSelectorRead) ReadSelectorRuleContext(ctx context.Context, subject rights.Subject, selection rightswire.PermissionSelection) (rightswire.SelectorRuleRead, error) {
	read, err := b.SelectorOperator.ReadSelectorRuleContext(ctx, subject, selection)
	if b.block != nil {
		b.block()
		b.block = nil
	}
	return read, err
}

// retryBlock writes the person's Block, reading again when the runtime's own
// records, such as the test program's image pin, moved the revision.
func retryBlock(t *testing.T, write func() (rightswire.PolicyEditOutcome, error)) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		outcome, err := write()
		if err == nil && outcome == rightswire.PolicyEditOutcomeApplied {
			return
		}
		if err != nil || outcome != rightswire.PolicyEditOutcomeConflict || attempt+1 >= engineCheckEditAttempts {
			t.Errorf("the Block: %v %v", outcome, err)
			return
		}
	}
}

// A Block that arrives between a writer's read and its edit stops both
// writers, and the Block stays.
func TestEngineCheckWritersStopAtABlockBetweenReadAndEdit(t *testing.T) {
	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	machine := client.NewVerified(person.endpoint, runtimeExpectation(t))
	local := client.Requirements{Scope: client.ScopeLocal}
	subject := rights.Subject{Account: probeSelf().Account, Program: filepath.Join(t.TempDir(), "check.exe")}

	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	action, resource := inference.ActionComplete, inference.ResourceHost(engineCheckProvider("block"))
	legacy := &blockAfterRead{Operator: operator, block: func() {
		retryBlock(t, func() (rightswire.PolicyEditOutcome, error) {
			read, err := operator.ReadRuleContext(ctx, subject, action, resource)
			if err != nil {
				return 0, err
			}
			edit, err := operator.SetRuleForContext(ctx, read.Revision, rights.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: false}, 0, "the person's Block")
			return edit.Outcome, err
		})
	}}
	if err := writeEngineCheckRule(ctx, legacy, subject, action, resource); !errors.Is(err, errEngineCheckBlock) {
		t.Fatalf("exact rule writer under a late Block: %v", err)
	}
	if after, err := operator.ReadRuleContext(ctx, subject, action, resource); err != nil || after.Record == nil || after.Record.Rule.Permit {
		t.Fatalf("the exact Block did not stay: %+v %v", after, err)
	}

	selectors, err := machine.ResolveRightsOperatorV2(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	selection := logReadSelection(filepath.Join(t.TempDir(), "modelhostd.exe"))
	selector := &blockAfterSelectorRead{SelectorOperator: selectors, block: func() {
		retryBlock(t, func() (rightswire.PolicyEditOutcome, error) {
			read, err := selectors.ReadSelectorRuleContext(ctx, subject, selection)
			if err != nil {
				return 0, err
			}
			edit, err := selectors.SetSelectorRuleContext(ctx, read.Revision, rightswire.SelectorRule{Subject: subject, Selection: selection, Permit: false}, 0, "the person's Block")
			return edit.Outcome, err
		})
	}}
	if err := writeEngineCheckLogRead(ctx, selector, subject, selection); !errors.Is(err, errEngineCheckBlock) {
		t.Fatalf("history.read writer under a late Block: %v", err)
	}
	if after, err := selectors.ReadSelectorRuleContext(ctx, subject, selection); err != nil || after.Record == nil || after.Record.Rule.Permit {
		t.Fatalf("the history.read Block did not stay: %+v %v", after, err)
	}
}
