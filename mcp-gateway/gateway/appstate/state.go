// Package appstate is the closed list of states an app has in one account,
// and the facts the runtime decides them from.
package appstate

import (
	"time"
)

// State is one row's state. The list is closed.
type State string

const (
	Connected     State = "connected"       // the app's settings start the installed helper, and a chat attached since
	NeedsRestart  State = "needs_restart"   // the settings start the helper; the app ran at the update and no chat attached since
	Connecting    State = "connecting"      // a connection is in progress or waits for an answer
	CouldntCheck  State = "couldnt_check"   // the helper did not answer the check; the last known connection stands
	Failed        State = "failed"          // the last connection failed; Reason is the failing call's sentence
	TurnedOff     State = "turned_off"      // the person turned it off for this install
	NotTurnedOn   State = "not_turned_on"   // on this computer, not yet on in this account
	AppMissing    State = "app_missing"     // the integration is installed and the app it connects is not
	WaitingForYou State = "waiting_for_you" // the app's program changed since the person allowed it; the new version waits for the person's yes
)

// States lists every State in display order.
var States = []State{Connected, NeedsRestart, WaitingForYou, Connecting, CouldntCheck, Failed, TurnedOff, NotTurnedOn, AppMissing}

// Facts are what the runtime knows about one app in one account.
type Facts struct {
	AppInstalled bool      // the app the integration connects is on this computer
	TurnedOff    bool      // a removal record names the current install
	EverOn       bool      // the account turned the app on, or its install did
	InProgress   bool      // a connection runs or waits for an answer
	ChangeWaits  bool      // the app's program changed and the new version waits for the person's yes
	Checked      bool      // the helper answered the last check
	Connected    bool      // the last answered check found the settings start the helper
	Failure      string    // the last connection's failure sentence, or ""
	UpdatedAt    time.Time // the last successful connection.update
	RunningAtUpd bool      // the app ran when that update was written
	AttachedAt   time.Time // the start of the newest helper a chat attached
	Running      bool
	Chats        int
}

// Decide gives the one state the facts name. Order matters: the person's
// Turn off and a missing app come before any connection fact, and an
// unanswered check keeps the last known connection.
func Decide(f Facts) State {
	switch {
	case f.TurnedOff:
		return TurnedOff
	case !f.AppInstalled:
		return AppMissing
	case f.InProgress:
		return Connecting
	case f.ChangeWaits:
		return WaitingForYou
	case f.Failure != "":
		return Failed
	case !f.EverOn:
		return NotTurnedOn
	case !f.Checked:
		return CouldntCheck
	case !f.Connected:
		return NotTurnedOn
	case f.RunningAtUpd && f.AttachedAt.Before(f.UpdatedAt):
		return NeedsRestart
	}
	return Connected
}
