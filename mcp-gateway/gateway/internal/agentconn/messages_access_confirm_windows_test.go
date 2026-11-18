//go:build windows

package agentconn

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// gapThenListedInboxes answers the first listing gap, as the runtime does
// when the listing changes between its two reads, then lists the receiver.
type gapThenListedInboxes struct {
	nativeMessages
	lists atomic.Int64
}

func (g *gapThenListedInboxes) InboxesList(msg.InboxQuery) (msg.InboxPage, error) {
	if g.lists.Add(1) == 1 {
		return msg.InboxPage{Outcome: msg.OutcomeGap}, nil
	}
	mine := false
	return msg.InboxPage{Outcome: msg.OutcomePage, Inboxes: []msg.Inbox{{Program: "app:oa-claude-integration", Context: "chat-receiver", Mine: &mine}}}, nil
}

func TestMessagesAccessAllowWithinWaitReadsAllowed(t *testing.T) {
	book, policy, client, operator, _ := newMessageAccessFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var checks atomic.Int64
	var questionID atomic.Value
	inboxes := new(gapThenListedInboxes)
	backend := &messagesBackend{contextName: "active-native-call", permission: func(context.Context) (*askswire.PermissionApplicationClient, error) { return client, nil },
		native: func(context.Context) (nativeMessages, error) { return inboxes, nil }}
	backend.checkAccess = func(ctx context.Context, receiver string) (askswire.PermissionObservation, error) {
		checks.Add(1)
		return backend.checkMessageAccess(ctx, receiver, backend.resolveMessageReceiver, func(ctx context.Context, resource string) (rwire.Decision, error) {
			id, _ := questionID.Load().(string)
			record, found, err := book.ApplicationRecord(id)
			if err != nil || !found {
				return rwire.Decision{Outcome: rwire.DecisionOutcomeNotGranted}, err
			}
			projected, _, _ := grants.AgentMessageLegacyEffect(record.TypedPermission.Effect)
			decision := policy.CheckLegacyPermissionEffectContext(ctx, projected, "")
			if len(decision.Outcomes) == 1 && decision.Outcomes[0] == rwire.DecisionOutcomePermitted {
				return rwire.Decision{Outcome: rwire.DecisionOutcomePermitted, PolicyRevision: decision.Revision}, nil
			}
			return rwire.Decision{Outcome: rwire.DecisionOutcomeNotGranted, PolicyRevision: decision.Revision}, nil
		})
	}
	in := gateway.MessagesAccessInput{Receiver: "Claude", IdempotencyKey: "allow-within-wait"}
	started := time.Now()
	first, err := backend.MessagesRequestAccess(ctx, in)
	if err != nil || first.Outcome != askswire.PermissionOutcomePending || first.Answer == nil || time.Since(started) >= time.Second || checks.Load() != 0 {
		t.Fatal("pending was not returned at once", first, err, time.Since(started), checks.Load())
	}
	questionID.Store(first.Answer.ID)
	record, _, err := book.ApplicationRecord(first.Answer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := operator.AnswerPermissionIfPendingContext(ctx, first.Answer.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	projected, _, _ := grants.AgentMessageLegacyEffect(record.TypedPermission.Effect)
	revision, _, _ := policy.SelectorSnapshotContext(ctx)
	edit, err := policy.ApplyLegacyPermissionEffect(ctx, revision, projected, rights.RuleEdit{By: projected.Subject, Exact: true}, record.ID, []string{record.ID}, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(edit, err)
	}
	got, err := backend.MessagesRequestAccess(ctx, in)
	if err != nil || got.Outcome != askswire.PermissionOutcomePermitted || got.PolicyRevision == "" {
		t.Fatal("the saved permission did not read allowed at once", got, err)
	}
	if checks.Load() != 1 {
		t.Fatal("access was read more than once after its rule stood", checks.Load())
	}
	if inboxes.lists.Load() != 2 {
		t.Fatal("the gap listing was not listed again once", inboxes.lists.Load())
	}
}
