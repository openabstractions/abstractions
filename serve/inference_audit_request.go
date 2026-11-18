package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"

	"os"
	"os/user"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/client"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// inferenceAuditAction and inferenceAuditResource name the rule that lets a
// program read the account's model-use audit.
const (
	inferenceAuditAction   = "abstraction.inference/audit.read"
	inferenceAuditResource = "account"
)

// requestAuditRead asks the person, in a popup, to let this program read the
// account's model-use audit. It waits as long as a rights grant does and
// returns nil once the rule applies.
func requestAuditRead(machine *client.Machine, source endpointSource, w *waiting, command string, diagnostics io.Writer) error {
	account, err := user.Current()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: account unavailable: %w", command, err)}
	}
	self, err := os.Executable()
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: this program's path is unavailable: %w", command, err)}
	}
	call, done := w.call()
	operator, err := whileNotReady(call, func(ctx context.Context) (*rights.Operator, error) {
		return machine.ResolveRightsOperator(ctx, client.Requirements{})
	})
	done()
	if err != nil {
		return notResolved(command, source, err)
	}
	rule := rights.PolicyRule{Subject: rights.Subject{Account: account.Uid, Program: filepath.Clean(self)},
		Action: inferenceAuditAction, Resource: inferenceAuditResource, Permit: true}
	noteNoQuestionWindow(diagnostics)
	state, err := requestChange(operator, rightswire.PolicyChange{Kind: rightswire.ChangeKindSetRule, Rule: &rule}, untilSettled, timeoutOf(func() (context.Context, context.CancelFunc) {
		ctx, cancel := w.call()
		return ctx, context.CancelFunc(cancel)
	}))
	if err != nil {
		return changeUncertain(command, err)
	}
	return changeFailure(command, state)
}

// auditRefused is the outcome word of an audit page that refused.
type auditRefused string

func (r auditRefused) Error() string { return string(r) }

// readAudit reads audit pages from cursor until limit entries (0: all) or the
// end. A gap on the first page moves past it. A forbidden first read calls ask
// once, which asks the person for the read, and reads again.
func readAudit(cursor int64, limit int, read func(int64) (iclient.AuditPage, error), ask func() error) ([]iclient.AuditEntry, int64, error) {
	entries := []iclient.AuditEntry{}
	next := cursor
	asked := false
	for limit == 0 || len(entries) < limit {
		page, err := read(next)
		if err != nil {
			return nil, next, err
		}
		if page.Outcome == iclient.AuditOutcomeGap && next == cursor {
			next = page.Next
			continue
		}
		if page.Outcome == iclient.AuditOutcomeForbidden && !asked && len(entries) == 0 {
			asked = true
			if err := ask(); err != nil {
				return nil, next, err
			}
			continue
		}
		if page.Outcome != iclient.AuditOutcomePage {
			return nil, next, auditRefused(page.Outcome.String())
		}
		entries = append(entries, page.Entries...)
		next = page.Next
		if page.AtEnd || len(page.Entries) == 0 {
			break
		}
	}
	return entries, next, nil
}
