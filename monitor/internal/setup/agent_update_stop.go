package setup

import "errors"

// The kinds of stop a connection update can meet. Each error a connection
// update returns for one of these carries its kind, and the Panel reads the
// kind with errors.Is to word "Update stopped: <reason>".
var (
	// ErrAgentStopCheck: the new connector's bytes or image did not match
	// what was approved or installed.
	ErrAgentStopCheck = errors.New("the new connector failed its check")
	// ErrAgentStopChanged: a connection, enrollment or roster changed since
	// the question was asked.
	ErrAgentStopChanged = errors.New("a connection changed since the question")
	// ErrAgentStopSave: a service refused or stopped the update, or a part
	// it needs is unavailable.
	ErrAgentStopSave = errors.New("OpenAbstractions could not save the update")
	// ErrAgentChangeInProgress: another connection change is running.
	ErrAgentChangeInProgress = errors.New("another connection change is in progress")
	// ErrAgentUpdateRestartRequired is the Panel's word for an approved
	// update that waits for its apps to close.
	ErrAgentUpdateRestartRequired = errors.New("active connection image requires restart")
)

// agentStop is an error with its stop kind. Its text is the error's own.
type agentStop struct {
	kind, err error
}

func (s agentStop) Error() string   { return s.err.Error() }
func (s agentStop) Unwrap() []error { return []error{s.err, s.kind} }

// AgentStop marks err with kind, one of the ErrAgentStop* or
// ErrAgentChangeInProgress errors. The text stays err's.
func AgentStop(kind, err error) error {
	if err == nil {
		return nil
	}
	return agentStop{kind: kind, err: err}
}
