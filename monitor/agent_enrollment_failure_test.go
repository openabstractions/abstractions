package main

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

func TestEnrollmentUnknownNativeReasonIsNotCopied(t *testing.T) {
	err := enrollmentFailureFor(applications.AgentEnrollmentResult{Outcome: applications.OutcomeUnavailable, Reason: "private/path SECRET"}).(*enrollmentFailure)
	if err.reason != "unknown" || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "SECRET") {
		t.Fatal(err)
	}
}
