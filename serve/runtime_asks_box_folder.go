package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// boxFolderAsks is the runtime's owner of box.folder.change (ruling
// 2026-12-05 batch 2, item 7(b)). A box asks it for itself, and OA's own
// launcher asks it for a box a 0.8.x plugin runs in. Before the person is
// asked the runtime checks the folder as the box's own request, and the
// Book's record of the question pins its file identity; on the person's Allow it gives that folder, still that
// identity, to the asking box alone. Don't allow, expiry and withdrawal give
// nothing. The asker reads the answer once its effect is done.
type boxFolderAsks struct {
	mu sync.Mutex
	// asked pins the folder identity of each box's pending questions, by
	// box subject and folder (step 10b ruling S3). The Book's record of a
	// question pins its folder; the pin stays while any pending question
	// for that box and folder remains, and the first identity stands.
	asked map[string]map[string]*boxFolderPin
	// pinned counts the pins of every box.
	pinned int
	// effects holds each answered question's effect, by question ID, for
	// its asker's read; order keeps the newest boxFolderEffects.
	effects map[string]*boxFolderEffect
	order   []string
}

// boxFolderPin is one box's pinned folder: its file identity when the
// first pending question for it was recorded, and those questions' IDs.
type boxFolderPin struct {
	id        string
	questions map[string]bool
}

// boxFolderEffect is one answered question's effect: done closes when it
// ended, and err is why it gave nothing after an Allow.
type boxFolderEffect struct {
	done chan struct{}
	err  error
}

// Bounds of the owner's memory: the pins of all boxes, the pins of one box
// (step 10b ruling S3) and the effects kept for their askers.
const (
	boxFolderPending = 256
	boxFolderPerBox  = 16
	boxFolderEffects = 256
)

// full reports whether subject may pin no new folder; the caller holds mu.
func (f *boxFolderAsks) full(subject, folder string) bool {
	pins := f.asked[subject]
	return pins[folder] == nil && (len(pins) >= boxFolderPerBox || f.pinned >= boxFolderPending)
}

// admitBoxQuestion is the asks host's check of a question about a box
// before the person is asked (asks AdmitBoxQuestion). Only box.folder.change
// gives a box something here; other keys pass.
func (a *runtimeAsks) admitBoxQuestion(ctx context.Context, _ *identity.Peer, key string, slots map[string]string, display asks.BoxDisplay) error {
	if key != asks.BoxFolderChangeKey {
		return nil
	}
	folder := slots["folder"]
	if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || identity.LocalPath(folder) != nil {
		return errors.New("asks: box.folder.change names an absolute local folder")
	}
	stat, err := os.Lstat(folder)
	if err != nil || !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("asks: %s is not a plain folder: %v", folder, err)
	}
	app, workspace, err := a.boxWorkspace(display.Subject)
	if err != nil {
		return err
	}
	if err := box.CheckRequestedFolder(a.boxes, app, workspace, folder, sandbox.Modify, a.boxFolderProtected(ctx, app)); err != nil {
		if errors.Is(err, sandbox.ErrUnsupported) {
			return asksservice.ErrAskPolicyUnavailable
		}
		return err
	}
	if _, err := identity.FileKey(folder); err != nil {
		return err
	}
	// The Book's record of the question pins the folder (raisedBoxFolder):
	// a question the Book does not record pins nothing.
	f := &a.boxFolders
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.full(display.Subject, folder) {
		return asksservice.ErrAskPolicyUnavailable
	}
	return nil
}

// raisedBoxFolder pins the folder of one box.folder.change question the
// Book recorded pending. It runs under the Book's lock and calls nothing of
// the Book. A question past the bounds, or whose folder's identity cannot
// be read, pins nothing, and its Allow gives nothing.
func (a *runtimeAsks) raisedBoxFolder(r asks.Record) {
	if r.Key != asks.BoxFolderChangeKey || r.Content == nil || !r.Pending() {
		return
	}
	subject, folder := r.Content.Slots["box"], r.Content.Slots["folder"]
	f := &a.boxFolders
	f.mu.Lock()
	defer f.mu.Unlock()
	pin := f.asked[subject][folder]
	if pin == nil {
		if f.full(subject, folder) {
			a.reportBox(fmt.Errorf("asks: %s holds too many folder questions; %s is not pinned", subject, folder))
			return
		}
		id, err := identity.FileKey(folder)
		if err != nil {
			a.reportBox(fmt.Errorf("asks: the folder %s asked for %s has no identity: %w", folder, subject, err))
			return
		}
		if f.asked == nil {
			f.asked = map[string]map[string]*boxFolderPin{}
		}
		if f.asked[subject] == nil {
			f.asked[subject] = map[string]*boxFolderPin{}
		}
		pin = &boxFolderPin{id: id, questions: map[string]bool{}}
		f.asked[subject][folder] = pin
		f.pinned++
	}
	pin.questions[r.ID] = true
}

// boxWorkspace is the app and workspace of the box subject names, from its
// record under the box root (KIT-B7).
func (a *runtimeAsks) boxWorkspace(subject string) (string, string, error) {
	app, _, ok := identity.ParseBoxSubject(subject)
	if !ok || a.boxes == "" {
		return "", "", fmt.Errorf("asks: %s names no recorded box", subject)
	}
	workspaces, _, err := box.Workspaces(a.boxes)
	if err != nil {
		return "", "", err
	}
	workspace, found := workspaces[subject]
	if !found {
		return "", "", fmt.Errorf("asks: no box %s is recorded under the box root", subject)
	}
	return app, workspace, nil
}

// boxFolderProtected is what no folder a box asks for may reach beside the
// box kit's own refusals: OA's own folders and the app's registered program
// folder.
func (a *runtimeAsks) boxFolderProtected(ctx context.Context, app string) []string {
	protected := boxProtected(a.boxes)
	if d := a.rights.applications; d != nil && d.lock(ctx) {
		descriptor, ok := d.descriptors[app]
		d.unlock()
		if ok && filepath.IsAbs(descriptor.Program) {
			protected = append(protected, filepath.Dir(descriptor.Program))
		}
	}
	return protected
}

// settledBoxFolder takes one settled box.folder.change question from the
// Book's events. It runs under the Book's lock and calls nothing of the
// Book: an Allow's grant runs on its own.
func (a *runtimeAsks) settledBoxFolder(r asks.Record) {
	if r.Key != asks.BoxFolderChangeKey || r.Content == nil {
		return
	}
	subject, folder := r.Content.Slots["box"], r.Content.Slots["folder"]
	f := &a.boxFolders
	f.mu.Lock()
	defer f.mu.Unlock()
	pin := f.asked[subject][folder]
	pinned := pin != nil && pin.questions[r.ID]
	id := ""
	if pinned {
		id = pin.id
		delete(pin.questions, r.ID)
		if len(pin.questions) == 0 {
			delete(f.asked[subject], folder)
			f.pinned--
			if len(f.asked[subject]) == 0 {
				delete(f.asked, subject)
			}
		}
	}
	if r.Pending() {
		return
	}
	if f.effects == nil {
		f.effects = map[string]*boxFolderEffect{}
	}
	effect := &boxFolderEffect{done: make(chan struct{})}
	f.effects[r.ID] = effect
	f.order = append(f.order, r.ID)
	if len(f.order) > boxFolderEffects {
		delete(f.effects, f.order[0])
		f.order = f.order[1:]
	}
	if r.Option != "allow" || !r.Yes || r.AnsweredBy != asks.AnsweredByOperator || r.Answerer != "" {
		close(effect.done)
		return
	}
	go func() {
		defer close(effect.done)
		if !pinned {
			effect.err = errors.New("its folder was not checked when it was asked")
		} else {
			effect.err = a.giveBoxFolder(subject, folder, id)
		}
		if effect.err != nil {
			a.reportBox(fmt.Errorf("asks: the allowed folder %s was not given to %s: %w", folder, subject, effect.err))
		}
	}()
}

// giveBoxFolder gives folder, still of identity id, to the box subject
// names, through the box kit's request grant: a running box opens it at
// once.
func (a *runtimeAsks) giveBoxFolder(subject, folder, id string) error {
	app, workspace, err := a.boxWorkspace(subject)
	if err != nil {
		return err
	}
	if b, err := box.Locate(a.boxes, app, workspace); err != nil || b.Subject != subject {
		return errors.Join(fmt.Errorf("%s is not the box of %s", subject, workspace), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), decisionBudget)
	defer cancel()
	return box.GrantRequestedFolder(a.boxes, app, workspace, folder, sandbox.Modify, a.boxFolderProtected(ctx, app), id)
}

// awaitBoxAnswer holds an asker's read of an answered box.folder.change
// question until its effect is done (asks AwaitBoxAnswer). An Allow whose
// folder was not given reads unavailable.
func (a *runtimeAsks) awaitBoxAnswer(ctx context.Context, r asks.Record) error {
	if r.Key != asks.BoxFolderChangeKey {
		return nil
	}
	f := &a.boxFolders
	f.mu.Lock()
	effect := f.effects[r.ID]
	f.mu.Unlock()
	if effect == nil {
		// Answered before this runtime started: its effect ran then.
		return nil
	}
	select {
	case <-effect.done:
		return effect.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
