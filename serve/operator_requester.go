package main

import (
	"path/filepath"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// requester is who a question names for a call: its words, the program they name, and the programs the
// call passed through, outermost first. It is evidence of who ran the
// command and never authority: no rule is written for it.
type requester struct {
	words, program string
	via            []string
	// launcher is the bound launcher the words name, nil when they name
	// the caller itself or an unknown program; passed are the programs the
	// call passed through, the command line first.
	launcher *identity.Peer
	passed   []string
}

// unknownRequester names a command line whose launcher cannot be bound.
const unknownRequester = "an unknown program"

// commandLineWords names the command line in a requester's via.
const commandLineWords = "the OpenAbstractions command line"

// maxLauncherWalk bounds the launcher walk past script hosts; a chain this
// deep names an unknown program.
const maxLauncherWalk = 16

// requesterOf names the requester of a call from peer bound as by. An
// operator program's call is the command line's: the requester is the
// program that started it, past every script host (identity's LauncherOf). At
// the desktop shell the requester is the outermost script host, the one the
// person typed in. Any other caller names itself.
func (c *rightsChanges) requesterOf(peer *identity.Peer, by rwire.Subject) requester {
	if c == nil {
		return requester{words: asks.AskerDisplay(by.Program), program: by.Program}
	}
	if !c.r.isOperator(by.Program) || peer == nil {
		return requester{words: c.requesterWords(c.ctx, by.Program), program: by.Program}
	}
	launcherOf := c.launcherOf
	if launcherOf == nil {
		launcherOf = readLauncherStep
	}
	via, passed := []string{commandLineWords}, []string{by.Program}
	var outer requester
	p := peer
	for range maxLauncherWalk {
		parent, path, account, code, ok := launcherOf(p)
		// A launcher of another account cannot be told apart from a
		// stranger: the requester reads as unknown.
		if !ok || account != by.Account {
			break
		}
		if identity.ScriptHostProgram(path, code) {
			outer = requester{words: asks.ScriptHostName(path), program: path, launcher: parent}
			via = append([]string{outer.words}, via...)
			p = parent
			passed = append(passed, path)
			continue
		}
		if desktopShell(path) {
			if outer.program == "" {
				break
			}
			outer.via, outer.passed = via[1:], passed[:len(passed)-1]
			return outer
		}
		return requester{words: c.appWords(c.ctx, path), program: path, via: via, launcher: parent, passed: passed}
	}
	return requester{words: unknownRequester, program: by.Program, via: via}
}

// readLauncherStep reads p's launcher through identity's LauncherOf: its bound
// path, the account it runs as and its code.
func readLauncherStep(p *identity.Peer) (*identity.Peer, string, string, identity.Code, bool) {
	parent, err := identity.LauncherOf(p, nil)
	if err != nil || parent == nil {
		return nil, "", "", identity.Code{}, false
	}
	path, err := parent.Path.AtLeast(identity.ProofBound)
	if err != nil || !filepath.IsAbs(path) {
		return nil, "", "", identity.Code{}, false
	}
	s, err := identity.SubjectOf(parent, identity.Launcher)
	if err != nil {
		return nil, "", "", identity.Code{}, false
	}
	code, _ := parent.Code.Get()
	return parent, path, s.Account, code, true
}

// asker is the program and publisher a question records as its asker, and
// what it saw of the call: the launcher it names with the programs passed
// through, or the runtime itself.
func (c *rightsChanges) asker(q requester) (string, asks.Publisher, listen.Seen) {
	seen := listen.Seen{Why: "runtime-owned rights change request"}
	if q.launcher == nil {
		return c.r.self().Program, asks.Publisher{}, seen
	}
	seen.Notes = "via " + strings.Join(q.passed, ", ")
	return q.program, peerPublisher(q.launcher), seen
}

// through is the details line naming what the call passed through, "" when
// it passed through nothing.
func (q requester) through() string {
	if len(q.via) == 0 {
		return ""
	}
	return "Through: " + strings.Join(q.via, ", then ")
}

