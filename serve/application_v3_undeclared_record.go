package main

import (
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"time"
)

// The runtime's applications@3 Commands admits the commands an instance
// serves against the kept declaration. A served command the declaration
// does not name is left out of the listing, and the runtime writes one WARN
// record for it to its own log (architect ruling 2026-11-24 item 33).
// `openabstractions app check` reads these records.

// undeclaredCommandMessage is the record's message.
const undeclaredCommandMessage = "served command is not declared in the manifest"

// undeclaredCommandKey and undeclaredApplicationKey are the record's
// attributes: the command, and the application's registered name.
const (
	undeclaredCommandKey     = "command"
	undeclaredApplicationKey = "application"
)

// undeclaredCommandRecord is the record of one served, undeclared command.
func undeclaredCommandRecord(at time.Time, application, command string) logstore.Record {
	return logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(at), Level: logstore.LevelWarn, Msg: undeclaredCommandMessage,
		Attrs: map[string]string{undeclaredApplicationKey: application, undeclaredCommandKey: command}}
}

// recordUndeclared writes the record for command once per owned session,
// which serves one application, instance and manifest revision. A runtime
// without its own log writes nothing; a failed write is reported and is
// tried again on the next Commands.
func (g *applicationV3Gateway) recordUndeclared(s *ownedApplicationSession, application, command string) {
	if g.policy == nil || s == nil {
		return
	}
	s.undeclaredMu.Lock()
	defer s.undeclaredMu.Unlock()
	if s.undeclared[command] {
		return
	}
	g.policy.elevated.mu.Lock()
	sink := g.policy.elevated.logs
	g.policy.elevated.mu.Unlock()
	if sink == nil {
		return
	}
	if err := sink.Write(undeclaredCommandRecord(time.Now(), application, command)); err != nil {
		if g.report != nil {
			g.report(err)
		}
		return
	}
	if s.undeclared == nil {
		s.undeclared = map[string]bool{}
	}
	s.undeclared[command] = true
}
