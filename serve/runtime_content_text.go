package main

import (
	"context"
	"errors"
	"fmt"
	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	sapi "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"io"
	"log/slog"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage/go/blob"
	service "github.com/openabstractions/abstraction-storage/go/service"
)

// Chat text uploads. The text store is the writer's staging
// for every upload admitted on proof of its bytes, so nothing such an upload
// sends reaches the disk unsealed. At publication chat text stays in the
// text store as its writer's object; a picture or audio is opened once and
// published into the content store as before.

// textResource is the rights resource a Block on chat text uploads names.
var textResource = "input:" + textProfile

// textStoreStarted sees each text store a runtime opens; nil outside tests.
var textStoreStarted func(*textStore)

// enableText opens the text store beside the content store, with its keys
// wrapped by the runtime's credentials holder.
func (c *runtimeContent) enableText(dir string, keys textKeys) error {
	text, err := openTextStore(dir, c.rights.owner, keys)
	if err != nil {
		return err
	}
	text.blocked = c.textBlocked
	text.named = c.namedInputs
	c.text = text
	if textStoreStarted != nil {
		textStoreStarted(text)
	}
	return nil
}

// textBlocked reports a live Block on subject's chat text uploads: a decision
// that is anything but permitted or not granted, an outage included.
func (c *runtimeContent) textBlocked(ctx context.Context, subject inference.Subject) bool {
	return !enforce.PermittedOrNotGranted(c.decision(ctx, rwire.Subject{Account: subject.Account, Program: subject.Program}, contentWriteAction, textResource))
}

// textAdmits reports whether subject may upload chat text.
func (c *runtimeContent) textAdmits(ctx context.Context, subject rwire.Subject) bool {
	return c.text.admits(ctx, inference.Subject{Account: subject.Account, Program: subject.Program})
}

// textPublishes reports whether a publication of digest by subject is chat
// text staged sealed in the text store.
func (c *runtimeContent) textPublishes(ctx context.Context, subject rwire.Subject, digest string, head []byte) bool {
	return c.text != nil && c.text.staged(keyOf(inference.Subject{Account: subject.Account, Program: subject.Program}, digest))
}

// staging is the storage writer's StagingFor: every upload admitted on proof
// of its bytes stages sealed in the text store.
func (c *runtimeContent) staging(ctx context.Context, caller service.Caller, digest string, _ int64) service.Staging {
	subject, err := c.callerSubject(caller)
	if err != nil || c.text == nil {
		return nil
	}
	// The staging outlives the Begin that opens it: its sealing keeps the
	// call's values and ends with the staging, never with the call.
	t, err := c.text.stage(context.WithoutCancel(ctx), inference.Subject{Account: subject.Account, Program: subject.Program}, digest)
	if err != nil {
		c.reportErr(err)
		return refusedStaging{err}
	}
	t.toStore = c.publishOpened
	t.storeAllowed = func(ctx context.Context, head []byte) error {
		_, existing := c.store.Find(digest)
		err := c.authorizeProfilePublish(ctx, subject, digest, head, existing)
		if errors.Is(err, errContentDenied) {
			return fmt.Errorf("%w: %w", service.ErrPublishRefused, err)
		}
		return err
	}
	return t
}

// publishOpened publishes opened request input into the content store under
// the store lock, as an IPC upload's own staging would.
func (c *runtimeContent) publishOpened(ctx context.Context, digest string, size int64, src io.Reader) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.store.Find(digest); ok {
		return false, nil
	}
	_, err := blob.Put(ctx, c.store, digest, size, func(w io.Writer) error {
		_, err := io.Copy(w, src)
		return err
	})
	return err == nil, err
}

// storedText is the inference provider's reader of stored chat text; nil
// when the runtime stores none.
// holdStoredText holds the chat text a request names and answers sizes; nil
// without a text store.
func (c *runtimeContent) holdStoredText() func(inference.Subject, []string) ([]int64, func()) {
	if c == nil || c.text == nil {
		return nil
	}
	return c.text.holdSized
}

func (c *runtimeContent) storedText() inference.StoredTextReader {
	if c == nil || c.text == nil {
		return nil
	}
	return c.text.open
}

// makeRoom is the storage writer's RoomMaker: it frees chat text before an upload is refused at the disk's floor.
func (c *runtimeContent) makeRoom(ctx context.Context, caller service.Caller, need int64) {
	subject, err := c.callerSubject(caller)
	if err != nil || c.text == nil {
		return
	}
	c.text.makeRoom(programOf(keyOf(inference.Subject{Account: subject.Account, Program: subject.Program}, "")), need)
}

// diskRoom reports whether the text folder's disk keeps its floor after need
// more bytes of subject's staged input. Short of it, the text store frees
// idle text as it does before the storage writer refuses an upload,
// and the disk is read again.
func (c *runtimeContent) diskRoom(subject inference.Subject, need int64) bool {
	free, floor, ok := contentFloor(c.text.dir)
	if !ok || free-need >= floor {
		return true
	}
	c.text.makeRoom(programOf(keyOf(subject, "")), need-(free-floor))
	if free, floor, ok = contentFloor(c.text.dir); !ok || free-need >= floor {
		return true
	}
	slog.Warn(fmt.Sprintf("storage: not enough disk space: a chat input of %s needs %d more bytes and the disk has %d bytes free; OpenAbstractions keeps %d bytes free",
		subject.Program, need, free, floor))
	return false
}

// relayedText is the subject of a running chat request that names digest
// and was relayed to the model host peer is (inference RelayedInput); set
// once the inference provider exists.
func (c *runtimeContent) relayedText(peer *identity.Peer, digest string) (inference.Subject, bool) {
	relayed := c.relayed.Load()
	if c.text == nil || relayed == nil || peer == nil {
		return inference.Subject{}, false
	}
	return (*relayed)(peer, digest)
}

// textSourceFor is the storage reader's SourceFor: a model host reads chat
// text only for a running request the runtime relayed to it that names it.
func (c *runtimeContent) textSourceFor(_ context.Context, peer *identity.Peer, digest string) service.Source {
	subject, ok := c.relayedText(peer, digest)
	if !ok {
		return nil
	}
	if src := c.text.openAt(subject, digest); src != nil {
		return src
	}
	return nil
}

// relayedTo reports whether host is the model host peer is: the program the
// runtime expects the host's server to be, in the runtime's own account.
func (c *runtimeContent) relayedTo(peer *identity.Peer) func(*router.Host) bool {
	return func(h *router.Host) bool {
		transport, ok := h.NativeTransport()
		if !ok || transport.Server == nil {
			return false
		}
		subject, err := enforce.SubjectFromPeer(peer)
		return err == nil && subject.Account == c.rights.owner && identity.SameSubjectProgram(subject.Program, transport.Server.Program)
	}
}

// textPresent is the storage reader's PresentFor: the caller's own stored
// chat text answers Missing as present; another program's reads as missing.
func (c *runtimeContent) textPresent(ctx context.Context, caller service.Caller, digest string) (bool, bool) {
	subject, err := c.callerSubject(caller)
	if err != nil || c.text == nil {
		return false, false
	}
	own := inference.Subject{Account: subject.Account, Program: subject.Program}
	ctx = withCallerPeer(ctx, caller.Peer)
	if why := c.text.refusal(ctx, own); why != "" {
		if _, said := c.textRefused.LoadOrStore(keyOf(own, ""), true); !said {
			c.reportErr(fmt.Errorf("stored chat text refused for %s: %s; Missing answers for it under read rights only", subject.Program, why))
		}
		return false, false
	}
	return c.text.present(own, digest), true
}

// refusedStaging is an upload whose sealed staging could not start. It takes
// no byte, so nothing of it reaches the disk in plain form.
type refusedStaging struct{ err error }

func (r refusedStaging) Write([]byte) (int, error)                     { return 0, r.err }
func (r refusedStaging) Publish(context.Context, []byte) (bool, error) { return false, r.err }
func (refusedStaging) Discard() error                                  { return nil }

// stageInput is the gateway's InputStager: a stage in
// the text store for one input of a chat body the window reads as it
// arrives. Chat text is admitted as an upload of it is. A picture is
// admitted by the input profile its head names, and a program without that
// grant is refused with its first-use question admitted.
func (c *runtimeContent) stageInput(ctx context.Context, subject inference.Subject, profile string, head []byte) (gateway.InputStage, inference.ContentOutcome, string) {
	if c == nil || c.rights == nil || c.text == nil {
		return nil, inference.ContentUnavailable, ""
	}
	rsubject := rwire.Subject{Account: subject.Account, Program: subject.Program}
	if why := c.text.refusal(ctx, subject); why != "" {
		return nil, inference.ContentForbidden, "content:write:forbidden (this program may not store request input: " + why + ")"
	}
	if profile != textProfile {
		input := inference.InputProfileOf(head)
		if input == "" {
			return nil, inference.ContentUnknown, ""
		}
		switch c.profileGrants(ctx, rsubject, input) {
		case rwire.DecisionOutcomePermitted:
		case rwire.DecisionOutcomeUnavailable:
			return nil, inference.ContentUnavailable, ""
		default:
			// A rule naming one picture's digest cannot admit a picture
			// whose digest is known only once it has arrived.
			c.rights.askInput(ctx, subject, input)
			return nil, inference.ContentForbidden, "content:write:forbidden (this program holds no grant on " + inference.InputResource(input) +
				"; a grant for one picture's digest does not cover a picture the gateway stores as the request arrives)"
		}
	}
	// The staging outlives the call that opens it, as an upload's does.
	t, err := c.text.stageUnnamed(context.WithoutCancel(ctx), subject)
	if err != nil {
		c.reportErr(err)
		return nil, inference.ContentUnavailable, ""
	}
	t.toStore = c.publishOpened
	t.input = profile != textProfile
	t.room = func(need int64) bool { return c.diskRoom(subject, need) }
	t.storeAllowed = func(ctx context.Context, digest string, head []byte) error {
		_, existing := c.store.Find(digest)
		return c.authorizeProfilePublish(ctx, rsubject, digest, head, existing)
	}
	return &gatewayStage{t: t, c: c}, inference.ContentResolved, ""
}

// inputStager is stageInput, or nil when the runtime keeps no chat text:
// the window then reads chat bodies whole.
func (c *runtimeContent) inputStager() gateway.InputStager {
	if c == nil || c.text == nil {
		return nil
	}
	return c.stageInput
}

// gatewayStage is an unnamed staging as the gateway's InputStage.
type gatewayStage struct {
	t       *unnamedStaging
	c       *runtimeContent
	refused error
}

func (g *gatewayStage) Write(p []byte) (int, error) { return g.t.Write(p) }
func (g *gatewayStage) Discard()                    { g.t.Discard() }

// Refused is the store's refusal for good at Commit, else nil.
func (g *gatewayStage) Refused() error { return g.refused }

func (g *gatewayStage) Commit(ctx context.Context) (string, func(), inference.ContentOutcome) {
	digest, release, err := g.t.Commit(ctx)
	switch {
	case err == nil:
		return digest, release, inference.ContentResolved
	case errors.Is(err, errTextRefused), errors.Is(err, errContentDenied):
		return "", nil, inference.ContentForbidden
	case errors.Is(err, errTextNotText):
		return "", nil, inference.ContentUnknown
	case errors.Is(err, errTextTableFull):
		g.refused = fmt.Errorf("%w: %w", gateway.ErrStoreRefused, errTextTableFull)
		return "", nil, inference.ContentTooLarge
	}
	g.c.reportErr(fmt.Errorf("stored text: a staged request input was not committed: %w", err))
	return "", nil, inference.ContentUnavailable
}

// requestPieces is the inference host's store of the lists and long parts
// of a chat@4 Start that arrives in parts: each in
// its own sealed stage of the text store, written and admitted as the caller,
// as the gateway stores a chat body's. A program the store may not take
// text from is refused for good (inference.ErrPieceRefused); a program whose
// stored texts fill its share, and a full disk, are no such refusal: they
// say what the gateway says (inference.ErrPieceNoRoom). Nil when the runtime
// keeps no chat text.
func (c *runtimeContent) requestPieces() inference.PieceStore {
	if c == nil || c.text == nil {
		return nil
	}
	return func(ctx context.Context, subject inference.Subject) (inference.PieceStage, error) {
		stage, outcome, reason := c.stageInput(ctx, subject, textProfile, nil)
		switch outcome {
		case inference.ContentResolved:
			return requestPiece{stage.(*gatewayStage)}, nil
		case inference.ContentForbidden:
			return nil, fmt.Errorf("%w: %s", inference.ErrPieceRefused, reason)
		}
		if !c.text.roomInTable(subject) {
			return nil, fmt.Errorf("%w: %w: %w", inference.ErrPieceNoRoom, gateway.ErrStoreRefused, errTextTableFull)
		}
		return nil, fmt.Errorf("%w: the text store answered %s", inference.ErrPieceStore, outcome)
	}
}

// requestPiece is one sealed stage as the inference host's PieceStage.
type requestPiece struct{ g *gatewayStage }

func (p requestPiece) Discard() { p.g.Discard() }

func (p requestPiece) Write(b []byte) (int, error) {
	n, err := p.g.Write(b)
	if errors.Is(err, gateway.ErrStoreRefused) {
		err = fmt.Errorf("%w: %w", inference.ErrPieceNoRoom, err)
	}
	return n, err
}

// Commit names the piece and holds it for the request. A request that
// ends unused gives up its hold and takes the piece with it, unless the
// object was there before or another request holds or names it.
func (p requestPiece) Commit(ctx context.Context) (string, func(unused bool), error) {
	digest, release, outcome := p.g.Commit(ctx)
	switch {
	case outcome == inference.ContentResolved:
		return digest, func(unused bool) {
			release()
			if unused {
				p.g.t.dropFresh()
			}
		}, nil
	case p.g.Refused() != nil:
		return "", nil, fmt.Errorf("%w: %w", inference.ErrPieceNoRoom, p.g.Refused())
	case outcome == inference.ContentForbidden:
		return "", nil, fmt.Errorf("%w: the text store answered %s", inference.ErrPieceRefused, outcome)
	}
	return "", nil, fmt.Errorf("%w: the text store answered %s", inference.ErrPieceStore, outcome)
}

// pairedStorage is the storage reader and writer a paired key is served: the
// runtime's one writer, for the key's own subject, under the same floor,
// budget and request records as a local app. Nil while the runtime stores no
// chat text or its host does not listen yet.
func (c *runtimeContent) pairedStorage(ctx context.Context, account, program string) []fwire.ServedService {
	if c == nil || c.text == nil {
		return nil
	}
	servicesFor := c.storageFor.Load()
	if servicesFor == nil {
		return nil
	}
	served := (*servicesFor)(ctx, service.Caller{Subject: identity.Subject{Account: account, Program: program}})
	offered := make([]fwire.ServedService, 0, len(served))
	for _, s := range served {
		switch d := s.(type) {
		case *sapi.ContentReaderDispatcher:
			offered = append(offered, remoteTextReader{d})
		case *sapi.ContentWriterDispatcher:
			offered = append(offered, remoteTextWriter{d})
		}
	}
	return offered
}

// remoteTextReader and remoteTextWriter offer the content services to a
// paired key as calls. content.thrift publishes every storage method as
// local, and it stays local everywhere else: this listener alone offers a
// store to a paired key, for the chat input a relay writes before its Start.
// The storage contract's "Paired chat text" paragraph states it. The profile
// is set here, after the listener's own receiving decision and audit, and
// only for the methods remoteOfferedMethod names; each runs in the runtime's
// one storage writer as the key's own subject.
type remoteTextReader struct{ *sapi.ContentReaderDispatcher }

func (remoteTextReader) RemoteMethodProfile(contract, method string) (string, bool) {
	return remoteTextProfile(contract, method)
}

type remoteTextWriter struct{ *sapi.ContentWriterDispatcher }

func (remoteTextWriter) RemoteMethodProfile(contract, method string) (string, bool) {
	return remoteTextProfile(contract, method)
}

func remoteTextProfile(contract, method string) (string, bool) {
	if remoteOfferedMethod(contract, method) {
		return "call", true
	}
	return "local", true
}
