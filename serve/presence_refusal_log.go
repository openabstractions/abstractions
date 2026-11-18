package main

import (
	"log/slog"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
)

// logPresenceRefusal writes one line for a refused announce or inbox open:
// the call, the application or instance, the caller, the outcome and the
// check that refused it.
func logPresenceRefusal(call, target string, peer *identity.Peer, outcome, rule string, cause error) {
	account, program := "", ""
	if peer != nil {
		if subject, err := credservice.SubjectFromPeer(peer); err == nil {
			account, program = subject.Account, subject.Program
		}
	}
	slog.Info("presence: refused", presenceRefusalAttrs(call, target, account, program, outcome, rule, cause)...)
}

func presenceRefusalAttrs(call, target, account, program, outcome, rule string, cause error) []any {
	attrs := []any{"call", call, "target", target, "account", account, "program", program, "outcome", outcome, "rule", rule}
	if cause != nil {
		attrs = append(attrs, "cause", cause.Error())
	}
	return attrs
}
