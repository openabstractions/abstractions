package main

import (
	"context"
	"testing"

	router "github.com/openabstractions/abstraction-router/go"
)

// A source with no watch coverage is read again on the next demand survey.
// With nothing pending a survey asks for no refresh, and the loop arms no
// timer (run has no ticker).
func TestInventoryProvenanceRefreshesOnDemandSurvey(t *testing.T) {
	routes := router.New()
	p := newInventoryProvenance(&runtimeProviders{}, routes, func(error) {})
	ctx := context.Background()
	_ = routes.SurveyContext(ctx)
	select {
	case <-p.wake:
		t.Fatal("a survey with nothing pending asked for a refresh")
	default:
	}
	p.pending.Store(true)
	_ = routes.SurveyContext(ctx)
	select {
	case <-p.wake:
	default:
		t.Fatal("a demand survey did not refresh an uncovered source")
	}
	_ = routes.SurveyContext(ctx)
	select {
	case <-p.wake:
		t.Fatal("one pending refresh woke twice")
	default:
	}
}
