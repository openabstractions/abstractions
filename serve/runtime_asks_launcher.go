package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// Answering through a connector (RULING-2026-11-28-asks-answering-over-mcp,
// asks ASK-R15). An OpenAbstractions connector, the shared MCP gateway or an
// agent app's helper, is a program any process of the account can start, so
// it never answers as itself. Its answers are those of the app that started
// it: the runtime finds that launcher in its own process snapshot, pinned and
// created before the connector (identity ID-S2), and the launcher's own
// subject is the answering subject. A launcher whose signature names its
// publisher (identity ID-G1), or whose package Windows proves while its image
// runs no foreign code, is identified by that; any other launcher, one that
// is itself a connector, one of another account and one that cannot be read
// cannot be bound. The responder-wait diagnostic still records the reason
// when binding fails. The answerer gate then refuses all connector-bound calls.

// launcher is a connector's proven launcher.
type launcher struct {
	subject   rwire.Subject
	publisher asks.Publisher
	peer      *identity.Peer
	// pinned is a launcher identified by its signer or its package.
	pinned bool
}

// answererOf binds who answers for a responder call from peer: peer itself,
// or for a connector its proven launcher.
func (a *runtimeAsks) answererOf(_ context.Context, peer *identity.Peer) (answerer, error) {
	return a.bindAnswerer(peer, false)
}

func (a *runtimeAsks) bindAnswerer(peer *identity.Peer, responderWait bool) (answerer, error) {
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != a.rights.owner {
		return answerer{}, asksservice.ErrResponderForbidden
	}
	who := answerer{subject: subject, publisher: peerPublisher(peer)}
	if !a.connector(subject.Program, who.publisher) {
		return who, nil
	}
	l, err := launchers.read(peer, time.Now())
	bound, refusal := a.bindLauncher(who, l, err)
	if refusal != "" {
		if responderWait {
			parent, reason := l.refusalDiagnostic(subject.Account, refusal)
			a.launcherRefusals.record(peer, parent, reason)
		}
		return answerer{}, asksservice.ErrResponderForbidden
	}
	return bound, nil
}

// bindLauncher keeps the existing eligibility checks in order and returns
// which one refused the launcher for the runtime's diagnostic.
func (a *runtimeAsks) bindLauncher(connector answerer, l launcher, readErr error) (answerer, string) {
	switch {
	case readErr != nil:
		return answerer{}, launcherUnread
	case !l.pinned:
		return answerer{}, launcherUnidentified
	case l.subject.Account != connector.subject.Account:
		return answerer{}, launcherAccount
	case l.subject.Program == "":
		return answerer{}, launcherUnread
	case a.connector(l.subject.Program, l.publisher):
		return answerer{}, launcherConnector
	}
	return answerer{subject: l.subject, publisher: l.publisher, connector: connector.subject.Program}, ""
}

// refusalDiagnostic names an optional launcher only after its proven account
// matched the connector's. For a failed signer/package check on that
// launcher, the ordinary image classifiers can supply a more specific code.
func (l launcher) refusalDiagnostic(connectorAccount, refusal string) (*identity.Peer, string) {
	if connectorAccount == "" || l.subject.Account != connectorAccount || l.peer == nil {
		return nil, refusal
	}
	if refusal == launcherUnidentified {
		path, err := l.peer.Path.AtLeast(identity.ProofBound)
		code, _ := l.peer.Code.Get()
		if err == nil && filepath.IsAbs(path) &&
			(identity.ClassifyProgram(path, code).RunsForeignCode || identity.ScriptHostProgram(path, code)) {
			refusal = launcherForeignCode
		}
	}
	return l.peer, refusal
}

// launcherIdentified reports a launcher its signer names (a publisher
// subject, which a program that runs foreign code never has) or a packaged
// launcher whose image runs no foreign code and is no script host.
var launcherIdentified = func(parent *identity.Peer, program string) bool {
	if _, signed := identity.PublisherSubjectOf(parent); signed {
		return true
	}
	if !strings.HasPrefix(program, identity.PackagedProgramPrefix) {
		return false
	}
	path, err := parent.Path.AtLeast(identity.ProofBound)
	if err != nil || !filepath.IsAbs(path) {
		return false
	}
	code, _ := parent.Code.Get()
	return !identity.ClassifyProgram(path, code).RunsForeignCode && !identity.ScriptHostProgram(path, code)
}

// readLauncher reads peer's launcher through identity (ID-S2).
func readLauncher(peer *identity.Peer) (launcher, error) {
	parent, err := identity.LauncherOf(peer, nil)
	if err != nil {
		return launcher{}, err
	}
	s, err := identity.SubjectOf(parent, identity.Launcher)
	if err != nil {
		return launcher{}, err
	}
	return launcher{subject: rwire.Subject{Account: s.Account, Program: s.Program}, publisher: peerPublisher(parent), pinned: launcherIdentified(parent, s.Program), peer: parent}, nil
}

// launcherReuse is how long one connection's launcher read serves: a
// responder call checks each record and option with the same peer.
const launcherReuse = 2 * time.Second

// launcherCache keeps each connection's last launcher read for
// launcherReuse.
type launcherCache struct {
	mu      sync.Mutex
	entries map[*identity.Peer]launcherRead
}

type launcherRead struct {
	at  time.Time
	l   launcher
	err error
}

var launchers launcherCache

func (c *launcherCache) read(peer *identity.Peer, now time.Time) (launcher, error) {
	c.mu.Lock()
	if e, ok := c.entries[peer]; ok && !now.Before(e.at) && now.Sub(e.at) < launcherReuse {
		c.mu.Unlock()
		return e.l, e.err
	}
	c.mu.Unlock()
	l, err := readLauncher(peer)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[*identity.Peer]launcherRead{}
	}
	for p, e := range c.entries {
		if now.Sub(e.at) >= launcherReuse || now.Before(e.at) {
			delete(c.entries, p)
		}
	}
	if len(c.entries) < 256 {
		c.entries[peer] = launcherRead{at: now, l: l, err: err}
	}
	return l, err
}

// sharedGatewayNames are the shared MCP gateway's file names.
var sharedGatewayNames = []string{"openabstractions-mcp.exe", "openabstractions-mcp"}

// connector reports an OpenAbstractions connector: a program named as an
// agent helper or the shared gateway is, a helper copy Setup moved aside, or
// a program signed by the runtime's own trusted signer that is neither the
// runtime nor an operator program.
func (a *runtimeAsks) connector(program string, publisher asks.Publisher) bool {
	if program == "" || strings.HasPrefix(program, identity.PackagedProgramPrefix) || strings.HasPrefix(program, identity.PublisherSubjectPrefix) {
		return false
	}
	base := filepath.Base(program)
	if nativecli.AgentApplicationName(base) != "" || nativecli.DarwinAgentApplicationName(base) != "" {
		return true
	}
	if _, moved := nativecli.MovedAgentImage(program); moved {
		return true
	}
	if slices.ContainsFunc(sharedGatewayNames, func(name string) bool { return identity.SamePathName(base, name) }) {
		return true
	}
	if !publisher.Trusted || publisher.Subject == "" {
		return false
	}
	own, ok := runtimeSigner()
	if !ok || publisher.Subject != own {
		return false
	}
	rule := a.answererRule()
	return !identity.SameSubjectProgram(program, rule.Runtime) && !slices.ContainsFunc(rule.Operators, func(operator string) bool { return identity.SameSubjectProgram(program, operator) })
}

// A failed runtime signer read is tried again after signerRetry. A successful
// read is tied to the image held during that check.
var signer struct {
	mu     sync.Mutex
	failed time.Time
}

const signerRetry = 30 * time.Second

func runtimeSigner() (string, bool) {
	signer.mu.Lock()
	defer signer.mu.Unlock()
	if !signer.failed.IsZero() && time.Since(signer.failed) < signerRetry {
		return "", false
	}
	subject, ok := readRuntimeSigner()
	if !ok {
		signer.failed = time.Now()
		return "", false
	}
	signer.failed = time.Time{}
	return subject, true
}

// connectorCaller reports a connector of the runtime's account by its
// identity alone. A connector never answers. On a responder wait it also
// binds the connector's launcher, which records a refused launcher's
// diagnostic.
func (a *runtimeAsks) connectorCaller(peer *identity.Peer, waiting bool) bool {
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != a.rights.owner || !a.connector(subject.Program, peerPublisher(peer)) {
		return false
	}
	if waiting {
		_, _ = a.bindAnswerer(peer, true)
	}
	return true
}

// refuseConnectorAnswerer checks the original binding before enrollment,
// question disclosure or an effect (Q32, section 12A).
func refuseConnectorAnswerer(who answerer) error {
	if who.connector != "" {
		return asks.ErrAnswererForbidden
	}
	return nil
}

// connectorTarget keeps questions about a connector with the person.
func (a *runtimeAsks) connectorTarget(p asks.Parties) error {
	if a.connector(p.Target, asks.Publisher{Subject: p.Publisher, Trusted: p.PublisherTrusted}) {
		return asks.ErrAnswererForbidden
	}
	return nil
}
