package main

import (
	"log/slog"
	"sync"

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

// notTurnedOnLogged holds the app and program pairs whose refusal for a
// missing enrollment is already in the log.
var notTurnedOnLogged sync.Map

// logNotTurnedOn writes one warning per app and program whose inbox open
// finds no enrollment: the app is not turned on in this account. A chat
// retries; the log names the cause once.
func logNotTurnedOn(application, program string) {
	if _, seen := notTurnedOnLogged.LoadOrStore(application+"\x00"+program, struct{}{}); seen {
		return
	}
	slog.Warn("presence: a chat's inbox stays closed: its app is not turned on in this account", "app", application, "program", program)
}
