package main

import (
	"context"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestAttachedInventoryFollowWakesAndRetiresGeneration(t *testing.T) {
	s := &providerSupervisor{p: &runtimeProviders{changes: make(chan struct{})},
		file: providerFile{Generation: "fixture", Declaration: providerDeclaration{Name: "fixture"}}}
	if s.inventoryObserveNative() {
		t.Fatal("an absent endpoint description advertised native coverage")
	}
	description := providerEndpoint2Fixture()
	description.Services[0].Service = storageInventorySource
	description.Services[0].Readiness = wire.ServiceReadinessReady
	description.Services[0].Reason = ""
	description.Services[0].Capabilities = map[string]string{"observe": "native"}
	legacy, observed, err := providerDescribeEndpoint(&providerEndpointFrames{next: providerEndpoint2Answer{value: description}})
	if err != nil {
		t.Fatal(err)
	}
	s.recordEndpoint(t.Context(), legacy.Services, nil, observed)
	if !s.inventoryObserveNative() {
		t.Fatal("an admitted native endpoint description was not retained")
	}
	for _, test := range []struct {
		name        string
		reply       content.SourcePage
		revoke      bool
		wantChanged bool
		wantLost    bool
	}{
		{name: "change", reply: content.SourcePage{Outcome: content.SourcePageOutcomePage, Cursor: "cursor:2", Complete: true,
			Changes: []content.SourceChange{{Kind: content.SourceChangeKindAdded, Target: "new-object"}}}, wantChanged: true},
		{name: "coverage-lost", reply: content.SourcePage{Outcome: content.SourcePageOutcomeUnavailable}, wantChanged: true, wantLost: true},
		{name: "premature-unchanged", reply: content.SourcePage{Outcome: content.SourcePageOutcomePage, Cursor: "cursor:1", Complete: true}, wantChanged: true, wantLost: true},
		{name: "rights-retired-during-call", reply: content.SourcePage{Outcome: content.SourcePageOutcomePage, Cursor: "cursor:2", Complete: true,
			Changes: []content.SourceChange{{Kind: content.SourceChangeKindAdded, Target: "old-authority"}}}, revoke: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			follow := newAttachedInventoryFollow(ctx)
			defer follow.close()
			rights := make(chan struct{})
			generation := inventoryGeneration{rights: rights, native: follow.changed}
			type request struct {
				cursor string
				waitMs int64
			}
			entered := make(chan request, 1)
			release, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				follow.follow(generation, s, "cursor:1", func(ctx context.Context, cursor string, waitMs int64) (content.SourcePage, error) {
					entered <- request{cursor: cursor, waitMs: waitMs}
					select {
					case <-ctx.Done():
						return content.SourcePage{}, ctx.Err()
					case <-release:
						return test.reply, nil
					}
				})
			}()
			got := awaitPublicationTest(t, ctx, entered, "the native wait")
			if got.cursor != "cursor:1" || got.waitMs != int64(watch.MaxWait/time.Millisecond) {
				t.Fatalf("native follow used the wrong cursor or wire bound: %+v", got)
			}
			if test.revoke {
				close(rights)
			}
			close(release)
			awaitPublicationTest(t, ctx, done, "the native wait result")
			select {
			case <-follow.changed:
				if !test.wantChanged || generation.current() || (follow.lost == s) != test.wantLost {
					t.Fatalf("unexpected native invalidation: current=%t lost=%t", generation.current(), follow.lost == s)
				}
			default:
				if test.wantChanged || generation.current() {
					t.Fatal("a response with retired authority woke or retained the inventory generation")
				}
			}
		})
	}
	description.Services[0].Capabilities["observe"] = "none"
	legacy, observed, err = providerDescribeEndpoint(&providerEndpointFrames{next: providerEndpoint2Answer{value: description}})
	if err != nil {
		t.Fatal(err)
	}
	s.recordEndpoint(t.Context(), legacy.Services, nil, observed)
	if s.inventoryObserveNative() {
		t.Fatal("retained none mode continued to advertise native coverage")
	}
}
