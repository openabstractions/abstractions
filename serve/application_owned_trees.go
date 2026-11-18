package main

import (
	"context"
	"errors"
	"log/slog"
)

// heldTree is one process tree in an application's hold; cancel ends the
// wait that lets go of it once it is empty.
type heldTree struct {
	launch *ownedLaunch
	cancel context.CancelFunc
}

// holdTrees keeps the process trees of sessions whose host is replaced in
// the application's hold. The replaced host ends itself when its channel
// closes; what it started keeps running in its tree until the tree is empty
// or the person turns the application off. The wait for an empty tree lasts
// as long as the gateway.
func (g *applicationV3Gateway) holdTrees(sessions []*ownedApplicationSession) {
	for _, s := range sessions {
		if s == nil || !s.launch.keep() {
			continue
		}
		application := s.bindingValue().application
		ctx, cancel := context.WithCancel(g.life)
		h := &heldTree{launch: s.launch, cancel: cancel}
		g.mu.Lock()
		if g.held == nil {
			g.held = map[string][]*heldTree{}
		}
		g.held[application] = append(g.held[application], h)
		g.mu.Unlock()
		go func() {
			if h.launch.tree.WaitTree(ctx) == nil {
				g.releaseHeld(application, h)
			}
		}()
	}
}

// releaseHeld lets go of one held tree that holds no process.
func (g *applicationV3Gateway) releaseHeld(application string, h *heldTree) {
	g.mu.Lock()
	trees := g.held[application]
	found := false
	for i, t := range trees {
		if t == h {
			trees = append(trees[:i:i], trees[i+1:]...)
			found = true
			break
		}
	}
	if len(trees) == 0 {
		delete(g.held, application)
	} else {
		g.held[application] = trees
	}
	g.mu.Unlock()
	if found {
		h.cancel()
		h.launch.drop()
	}
}

// followTurnOff makes the person's Turn off of an application in d end
// every process tree the application holds.
func (g *applicationV3Gateway) followTurnOff(d *applicationDirectory) {
	d.stopTrees = g.stopApplicationTrees
}

// stopApplicationTrees ends every process tree application holds: those of
// its replaced hosts and those of its running sessions.
func (g *applicationV3Gateway) stopApplicationTrees(application string) {
	g.mu.Lock()
	held := g.held[application]
	delete(g.held, application)
	var live []*ownedLaunch
	for _, s := range g.owned {
		if s.bindingValue().application == application && s.launch.keep() {
			live = append(live, s.launch)
		}
	}
	g.mu.Unlock()
	for _, h := range held {
		h.cancel()
		live = append(live, h.launch)
	}
	var err error
	for _, l := range live {
		err = errors.Join(err, l.stop())
		l.drop()
	}
	if err != nil {
		slog.Warn("applications: Turn off could not end every process of the app", "app", application, "error", err)
	}
}

// releaseAllHeld lets go of every held tree; their processes keep running.
func (g *applicationV3Gateway) releaseAllHeld() {
	g.mu.Lock()
	held := g.held
	g.held = nil
	g.mu.Unlock()
	for _, trees := range held {
		for _, h := range trees {
			h.cancel()
			h.launch.drop()
		}
	}
}
