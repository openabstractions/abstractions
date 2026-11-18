package agentconn

import (
	"context"
	"log"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// liveAgentNames holds the agent apps the runtime lists for this caller. The
// process reads the names once its chat is admitted, and again each time its
// connection is admitted again. Until they arrive, and when the read is
// unavailable, the table names no app and the instructions keep the generic
// words.
type liveAgentNames struct {
	once  sync.Once
	done  chan struct{}
	table atomic.Pointer[gateway.LiveAgentNames]
	// answered is set once a names read answered page: the runtime
	// resolves receiver words itself.
	answered atomic.Bool

	mu      sync.Mutex
	ctx     context.Context
	read    func(context.Context) (wire.AgentApplications, error)
	reading bool
	pending bool
	// settled closes when the reads in progress end.
	settled chan struct{}
}

func newLiveAgentNames() *liveAgentNames { return &liveAgentNames{done: make(chan struct{})} }

// start reads the names once, in the background. An unavailable answer, an
// unknown method or an error keeps the generic words and writes one log line.
func (n *liveAgentNames) start(ctx context.Context, read func(context.Context) (wire.AgentApplications, error)) {
	if n == nil {
		return
	}
	n.once.Do(func() {
		n.mu.Lock()
		n.ctx, n.read, n.reading, n.settled = ctx, read, true, make(chan struct{})
		n.mu.Unlock()
		go n.loop(true)
	})
}

// admitted reads the names again after an admission: after every
// readmission, and after the first admission when no read has answered page,
// as when the first read ran before its chat was admitted.
func (n *liveAgentNames) admitted(first bool) {
	if !first || !n.runtimeResolves() {
		n.readAgain()
	}
}

// readAgain reads the names again after the connection is admitted again.
// A read in progress reads once more when it ends. A table never started
// reads nothing.
func (n *liveAgentNames) readAgain() {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.read == nil {
		return
	}
	if n.reading {
		n.pending = true
		return
	}
	n.reading, n.settled = true, make(chan struct{})
	go n.loop(false)
}

func (n *liveAgentNames) loop(first bool) {
	for {
		n.mu.Lock()
		ctx, read := n.ctx, n.read
		n.mu.Unlock()
		n.readOnce(ctx, read)
		if first {
			close(n.done)
			first = false
		}
		n.mu.Lock()
		if !n.pending {
			n.reading = false
			close(n.settled)
			n.mu.Unlock()
			return
		}
		n.pending = false
		n.mu.Unlock()
	}
}

// readOnce keeps the table a page answers. Any other answer keeps the table
// as it stands and writes one log line.
func (n *liveAgentNames) readOnce(ctx context.Context, read func(context.Context) (wire.AgentApplications, error)) {
	out, err := read(ctx)
	if err != nil || out.Outcome != wire.OutcomePage {
		log.Printf("openabstractions-mcp: agent titles unavailable (outcome %v, err %v); instructions use generic words", out.Outcome, err)
		return
	}
	n.answered.Store(true)
	if len(out.AgentApplications) == 0 {
		log.Printf("openabstractions-mcp: the runtime lists no agent apps for this caller; instructions use generic words")
	}
	table := gateway.NewLiveAgentNames(out.AgentApplications)
	n.table.Store(&table)
}

// runtimeResolves reports a names read that answered page.
func (n *liveAgentNames) runtimeResolves() bool { return n != nil && n.answered.Load() }

// within returns the table once the names reads in progress end or ctx
// ends. A table never started returns at once.
func (n *liveAgentNames) within(ctx context.Context) gateway.AgentNames {
	if n == nil {
		return heldAgentNames
	}
	n.once.Do(func() { close(n.done) })
	select {
	case <-n.done:
	case <-ctx.Done():
		return n.current()
	}
	n.mu.Lock()
	settled := n.settled
	n.mu.Unlock()
	if settled != nil {
		select {
		case <-settled:
		case <-ctx.Done():
		}
	}
	return n.current()
}

// heldAgentNames is the table of a backend that holds no listing of its
// own: one that names no app.
var heldAgentNames gateway.AgentNames = noLiveAgentNames{}

func (n *liveAgentNames) current() gateway.AgentNames {
	if n == nil {
		return heldAgentNames
	}
	if table := n.table.Load(); table != nil {
		return *table
	}
	return noLiveAgentNames{}
}

type noLiveAgentNames struct{}

func (noLiveAgentNames) AgentTitles() []string            { return nil }
func (noLiveAgentNames) AgentTitle(string) (string, bool) { return "", false }

// admittedAgentApplications reads the agent names after this chat's
// admission. A refused or ended admission reads nothing. The wait and the
// read both end at the admission deadline, so a runtime that holds the read
// holds no later call of this chat.
func (b *messagesBackend) admittedAgentApplications(ctx context.Context) (wire.AgentApplications, error) {
	deadline := time.Now().Add(gateway.AdmissionWait(ctx, 0))
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if b.status != nil && b.status.admission != nil && !b.status.admission.Await(ctx, deadline) {
		return wire.AgentApplications{Outcome: wire.OutcomeUnavailable}, nil
	}
	c, err := b.native(ctx)
	if err != nil {
		return wire.AgentApplications{Outcome: wire.OutcomeUnavailable}, err
	}
	lister, ok := c.(agentApplicationsLister)
	if !ok {
		return wire.AgentApplications{Outcome: wire.OutcomeUnavailable}, nil
	}
	return lister.AgentApplicationsList()
}

// agentApplicationsLister is a messages client that reads the agent names.
type agentApplicationsLister interface {
	AgentApplicationsList() (wire.AgentApplications, error)
}

// AgentNamesWithin waits for the names read at most until ctx ends.
func (b *messagesBackend) AgentNamesWithin(ctx context.Context) gateway.AgentNames {
	return b.agentNames.within(ctx)
}

func (b *messagesBackend) CurrentAgentNames() gateway.AgentNames { return b.agentNames.current() }
func (b *messagesBackend) AgentTitles() []string                 { return b.agentNames.current().AgentTitles() }
func (b *messagesBackend) AgentTitle(app string) (string, bool) {
	return b.agentNames.current().AgentTitle(app)
}

// sessionAgentNames is the process's table: the stdio relay reads titles
// through it, and the dedicated session's backend fills it.
var sessionAgentNames = newLiveAgentNames()

// relayAgentNames lends sessionAgentNames to the stdio relay.
type relayAgentNames struct{}

func (relayAgentNames) AgentTitles() []string { return sessionAgentNames.current().AgentTitles() }
func (relayAgentNames) AgentTitle(app string) (string, bool) {
	return sessionAgentNames.current().AgentTitle(app)
}

// receiverProbeBody is the text of a Prepare that only resolves a receiver
// word. Prepare sends nothing.
const receiverProbeBody = "Which app does this receiver name reach?"

// ResolveReceiver asks the runtime's Prepare once which app a receiver word
// reaches, and answers its name or "". It asks only a runtime whose names
// read answered: an older runtime and a read not yet answered leave the word
// to the catalogue's receiver labels.
func (b *messagesBackend) ResolveReceiver(ctx context.Context, word string) string {
	if !b.agentNames.runtimeResolves() || gateway.ReceiverTooLong(word) {
		return ""
	}
	sender, ok := b.chatBoundBackend(ctx)
	if !ok {
		return ""
	}
	c, err := sender.native(ctx)
	if err != nil {
		return ""
	}
	note := wire.KindNote
	out, err := c.Prepare(sender.inboxInstance(), sender.contextName, wire.PrepareRequest{Receiver: b.prepareReceiver(word), Kind: &note, Body: receiverProbeBody})
	if err != nil {
		return ""
	}
	return preparedReceiver(out)
}

// preparedReceiver is the app a Prepare answer names: the prepared request's
// receiver, the app a permission refusal names, or the one program all of
// its choices share. Any other answer names none.
func preparedReceiver(out wire.PrepareResult) string {
	switch {
	case out.Outcome == wire.OutcomePage && out.SendRequest != nil:
		return strings.TrimPrefix(out.SendRequest.To, "app:")
	case out.Outcome == wire.OutcomeForbidden && strings.HasPrefix(out.Reason, "access:"):
		return strings.TrimPrefix(out.Reason, "access:")
	}
	name := ""
	for _, choice := range out.Choices {
		program, ok := strings.CutPrefix(choice.Program, "app:")
		if !ok || program == "" || name != "" && program != name {
			return ""
		}
		name = program
	}
	return name
}

// resolvedReceiverWord is a receiver word as app:<name> of the app it
// resolves to, or "" for no word.
func (b *messagesBackend) resolvedReceiverWord(ctx context.Context, word string) string {
	if strings.TrimSpace(word) == "" {
		return ""
	}
	return "app:" + b.turnReceiver(ctx, word)
}

// turnReceivers holds the names the words of one woken turn resolved to.
type turnReceivers struct {
	mu      sync.Mutex
	version uint64
	names   map[string]string
}

// turnReceiver resolves word once per woken turn: the refusal check, the
// thread lookup and the send of one turn share the name.
func (b *messagesBackend) turnReceiver(ctx context.Context, word string) string {
	t := b.turnBackend()
	word = strings.TrimSpace(word)
	_, version, _ := t.replyOnly.VersionedState()
	t.turnWords.mu.Lock()
	if t.turnWords.names == nil || t.turnWords.version != version {
		t.turnWords.names, t.turnWords.version = map[string]string{}, version
	}
	name, ok := t.turnWords.names[word]
	t.turnWords.mu.Unlock()
	if ok {
		return name
	}
	name = gateway.ResolvedReceiver(ctx, b, word)
	t.turnWords.mu.Lock()
	if t.turnWords.version == version && t.turnWords.names != nil {
		t.turnWords.names[word] = name
	}
	t.turnWords.mu.Unlock()
	return name
}

// prepareReceiver is the receiver field Prepare gets for a word: app:<word>,
// or the bare word when only that fits.
func (b *messagesBackend) prepareReceiver(word string) string {
	return gateway.ReceiverResource(b, prepareWord(word, b.agentNames.runtimeResolves(), runtime.GOOS))
}

// prepareWord is the word the helper sends to Prepare. A runtime whose names
// read answered page gets the word as written. Before that, and on an older
// runtime, a catalogue receiver word goes as its helper's name. On systems
// that publish versioned helper images (macOS and Linux) the runtime honours
// no helper as an agent host, so it matches no helper's declared words, and
// a catalogue receiver word always goes as its helper's name.
func prepareWord(word string, runtimeResolves bool, goos string) string {
	word = strings.TrimSpace(word)
	if strings.HasPrefix(word, "app:") || runtimeResolves && !nativecli.VersionedAgentImagesOn(goos) {
		return word
	}
	return integrations.ReceiverOf(word)
}
