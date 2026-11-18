package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/grants"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rights "github.com/openabstractions/abstraction-rights/go"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestConnectActivityRequiresTheCompleteUndo(t *testing.T) {
	receipt := strings.Repeat("a", 48)
	origin := "editor/" + receipt
	key := func(i int) wire.SelectorRuleKey {
		return wire.SelectorRuleKey{
			Subject: wire.Subject{Account: "person", Program: fmt.Sprintf("C:/%s/%d.exe", strings.Repeat("a", 2000), i)},
			Origin:  origin,
			Selection: wire.PermissionSelection{
				Permission: wire.PermissionKey{Action: "example.native/read", ResourceProfile: rights.LegacyExactResourceProfile},
				Selector:   wire.ResourceSelector{Kind: wire.ResourceSelectorKindOne, Target: []byte(`"account"`)},
			},
		}
	}
	now := time.Now().UTC()
	ref := connectUndoRef{at: now.UnixMilli(), line: receipt}
	history := newConnectUndoHistory()
	record := func(event, digest string) {
		history.observe(logwire.Record{Time: now.Format(time.RFC3339Nano), Attrs: map[string]string{
			"oa_event": event, "line": receipt, "count": "1",
			grants.ConnectActivityOrigin: origin,
			grants.ConnectActivityDigest: digest,
		}})
	}
	observe := func(piece map[string]string) {
		piece["oa_event"] = grants.ConnectActivityPieceEvent
		history.observe(logwire.Record{Attrs: piece})
	}
	digest, pieces, err := grants.ConnectActivityPieces([]wire.SelectorRuleKey{key(0)})
	if err != nil || len(pieces) < 2 {
		t.Fatalf("digest %q, %d pieces, %v", digest, len(pieces), err)
	}
	record(grants.ConnectActivityEvent, digest)
	for _, piece := range pieces[1:] {
		observe(piece)
	}
	if keys, reason := history.keys(ref); keys != nil || reason != connectUndoIncomplete {
		t.Fatalf("incomplete record returned %d keys, %q", len(keys), reason)
	}
	observe(pieces[0])
	if keys, reason := history.keys(ref); len(keys) != 1 || reason != "" || keys[0].Subject != key(0).Subject {
		t.Fatalf("complete record returned %d keys, %q", len(keys), reason)
	}
	moved := make([]wire.SelectorRuleKey, rights.MaxConnectRules)
	for i := range moved {
		moved[i] = key(i + 1)
	}
	digest, pieces, err = grants.ConnectActivityPieces(moved)
	if err != nil {
		t.Fatal(err)
	}
	for _, piece := range pieces {
		observe(piece)
	}
	record(grants.ConnectActivityMoveEvent, digest)
	if keys, reason := history.keys(ref); keys != nil || reason != connectUndoTooMany {
		t.Fatalf("overflow returned %d keys, %q", len(keys), reason)
	}
}

// Activity offers Undo only on an app's latest Connect: a later Connect
// replaced the earlier one's receipt.
func TestActivityOffersUndoOnlyOnTheStandingConnect(t *testing.T) {
	history := newConnectUndoHistory()
	at := time.Now().UTC()
	refs := map[string]connectUndoRef{}
	for i, receipt := range []string{strings.Repeat("a", 48), strings.Repeat("b", 48)} {
		when := at.Add(time.Duration(i) * time.Second)
		history.observe(logwire.Record{Time: when.Format(time.RFC3339Nano), Attrs: map[string]string{
			"oa_event": grants.ConnectActivityEvent, "line": receipt, "count": "1",
			grants.ConnectActivityOrigin: "editor/" + receipt, grants.ConnectActivityDigest: "digest",
		}})
		refs[receipt[:1]] = connectUndoRef{at: when.UnixMilli(), line: receipt}
	}
	if _, reason := history.keys(refs["a"]); reason != connectUndoReplaced {
		t.Fatalf("the replaced Connect's Undo: %q", reason)
	}
	if _, reason := history.keys(refs["b"]); reason == connectUndoReplaced {
		t.Fatal("the standing Connect's Undo was refused as replaced")
	}
}
