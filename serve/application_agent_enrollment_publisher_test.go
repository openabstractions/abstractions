package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
)

// An enrolled helper overwritten in place keeps its file key. Where the
// platform proves the signature, the enrollment holds only for the same
// publisher's image, or for an unsigned image's same bytes.
func TestAgentEnrollmentHoldsOnlyForTheEnrolledPublisher(t *testing.T) {
	signed := selfMark{Publisher: "Example Software Ltd", Trusted: true, Agent: &applicationAgentMark{}}
	unsigned := selfMark{Agent: &applicationAgentMark{ImageHash: "aa"}}
	older := selfMark{Agent: &applicationAgentMark{}}
	same := applicationAgentImage{Hash: "bb", Publisher: asks.Publisher{Subject: "Example Software Ltd", Trusted: true}}
	other := applicationAgentImage{Hash: "cc", Publisher: asks.Publisher{Subject: "Microsoft Windows", Trusted: true}}
	bare := applicationAgentImage{Hash: "dd"}
	offline := applicationAgentImage{Hash: "ee", publisherNotRead: true, revocationNotRead: true, unreadSubject: "Example Software Ltd"}
	offlineOther := applicationAgentImage{Hash: "ee", publisherNotRead: true, revocationNotRead: true, unreadSubject: "Microsoft Windows"}
	unbuilt := applicationAgentImage{Hash: "ee", publisherNotRead: true}
	for _, c := range []struct {
		name  string
		m     selfMark
		image applicationAgentImage
		want  bool
	}{
		{"same publisher", signed, same, true},
		{"another publisher written in place", signed, other, false},
		{"signature removed", signed, bare, false},
		{"revocation not answered, same signer", signed, offline, true},
		{"revocation not answered, another signer", signed, offlineOther, false},
		{"chain not built", signed, unbuilt, false},
		{"unsigned, revocation not answered", unsigned, offline, false},
		{"unsigned, same bytes", unsigned, applicationAgentImage{Hash: "aa"}, true},
		{"unsigned, other bytes", unsigned, bare, false},
		{"unsigned, signed bytes written in place", unsigned, other, false},
		{"older unsigned enrollment without bytes", older, bare, true},
	} {
		if got := agentImagePublisherMatch(c.m, c.image); got != c.want {
			t.Errorf("%s: match = %v; want %v", c.name, got, c.want)
		}
	}
}
