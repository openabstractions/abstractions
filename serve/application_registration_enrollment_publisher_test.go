package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
)

// Admission compares a helper image with the publisher of its enrollment,
// read from the registration record or, for a record saved without it, from
// the self mark of the same registration.
func TestRegistrationEnrollmentAdmitsByEnrolledPublisher(t *testing.T) {
	const revision, hash = "rev-1", "0123"
	signed := func(subject string) applicationAgentImage {
		return applicationAgentImage{Hash: hash, Publisher: asks.Publisher{Subject: subject, Trusted: true}}
	}
	unsigned := applicationAgentImage{Hash: hash}
	trustedMark := selfMark{RegistrationRevision: revision, Publisher: "Example Software Ltd", Trusted: true}
	for _, tc := range []struct {
		name   string
		record registrationEnrollment
		mark   selfMark
		marked bool
		image  applicationAgentImage
		admit  bool
	}{
		{name: "old record, trusted mark, signed helper", record: registrationEnrollment{RegistrationRevision: revision},
			mark: trustedMark, marked: true, image: signed("Example Software Ltd"), admit: true},
		{name: "record with publisher", record: registrationEnrollment{RegistrationRevision: revision, Publisher: "Example Software Ltd", Trusted: true},
			image: signed("Example Software Ltd"), admit: true},
		{name: "mark without publisher, signed helper", record: registrationEnrollment{RegistrationRevision: revision},
			mark: selfMark{RegistrationRevision: revision}, marked: true, image: signed("Example Software Ltd")},
		{name: "another publisher", record: registrationEnrollment{RegistrationRevision: revision},
			mark: trustedMark, marked: true, image: signed("Other Publisher")},
		{name: "unsigned after signed", record: registrationEnrollment{RegistrationRevision: revision},
			mark: trustedMark, marked: true, image: unsigned},
		{name: "mark of another registration", record: registrationEnrollment{RegistrationRevision: revision},
			mark: selfMark{RegistrationRevision: "rev-2", Publisher: "Example Software Ltd", Trusted: true}, marked: true, image: signed("Example Software Ltd")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.record.admissionMark(tc.mark, tc.marked)
			if got := agentImagePublisherMatch(m, tc.image); got != tc.admit {
				t.Fatalf("admitted %t, want %t (mark %+v)", got, tc.admit, m)
			}
		})
	}
}
