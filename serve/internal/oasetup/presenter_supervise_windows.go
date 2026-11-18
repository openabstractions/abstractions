package oasetup

import (
	"os"
	"path/filepath"

	clicommand "github.com/openabstractions/abstractions/serve/command"
	"golang.org/x/sys/windows"
)

// InstalledPresenterAlive reports whether this account's installed
// presenter runs in this session.
func InstalledPresenterAlive() bool { return PresenterClaims{}.Alive() }

// PresenterClaims reads the claims a presenter of this account holds for
// endpoint ("" is the installed runtime) without holding them.
type PresenterClaims struct {
	Endpoint string
	// owner reads whose an existing claim is; nil reads the object's owner.
	Owner func(string) clicommand.ClaimOwner
	// running reports whether a presenter of this account runs in this
	// session without its claim; nil scans the session's processes.
	Running func() bool
	Logf    func(string, ...any)
	// logged keeps the last case logged for each claim, so each is logged
	// once until it changes.
	Logged map[string]clicommand.ClaimOwner
}

// Alive reports whether a presenter of this account holds its claim, or
// the earlier claim that names no account, as an older presenter of this
// account does during an update. A claim of another account, or one whose
// owner cannot be read, counts as no presenter: the supervisor then starts
// this account's own, and the case is logged once. While such a claim
// stands, a presenter process of this account in this session counts as
// running: the one started beside the claim runs without holding it.
func (c PresenterClaims) Alive() bool {
	owner := c.Owner
	if owner == nil {
		owner = clicommand.ReadClaimOwner
	}
	account, err := clicommand.CurrentAccount()
	if err != nil {
		c.note("this account", clicommand.ClaimUnreadable)
		return false
	}
	taken := false
	for _, name := range []string{clicommand.QuestionPresenterClaim(account, c.Endpoint), clicommand.EarlierQuestionPresenterClaim(c.Endpoint)} {
		got := owner(name)
		c.note(name, got)
		if got == clicommand.ClaimOwn {
			return true
		}
		taken = taken || got == clicommand.ClaimForeign || got == clicommand.ClaimUnreadable
	}
	if !taken {
		return false
	}
	if c.Running != nil {
		return c.Running()
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	handles := clicommand.AccountProcesses(filepath.Join(filepath.Dir(self), PresenterImage))
	for _, h := range handles {
		windows.CloseHandle(h)
	}
	return len(handles) > 0
}

func (c PresenterClaims) note(name string, owner clicommand.ClaimOwner) {
	if c.Logf == nil || c.Logged == nil || c.Logged[name] == owner {
		return
	}
	previous, seen := c.Logged[name]
	c.Logged[name] = owner
	if owner == clicommand.ClaimForeign || owner == clicommand.ClaimUnreadable {
		c.Logf("presenter claim %s is %s; it does not count as this account's presenter", name, owner)
	} else if seen && (previous == clicommand.ClaimForeign || previous == clicommand.ClaimUnreadable) {
		c.Logf("presenter claim %s is %s now", name, owner)
	}
}
