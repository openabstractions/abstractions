package main

import (
	"context"
	"log/slog"
	"strings"
)

// reconcileSetupModelHost keeps the person's hosted chat models served at
// Presenter start. The installed package that serves chat stages and checks
// its own engine at its start, and the runtime moves an earlier version's
// registration to it. When the account hosts chat models and no installed
// package serves chat, the default chat package is installed by the one
// engine installer, local copy first. The parts a Setup Finish chose and
// that are neither added nor failed continue. The Presenter's lifetime
// bounds it.
func reconcileSetupModelHost(lifetime context.Context) {
	p := new(servicePanel)
	go p.finishWantedPackages(lifetime)
	go resumeSetupAdd(lifetime)
	p.reconcileModelHost(lifetime)
}

// finishWantedPackages runs the one engine installer once for the wanted
// packages and those a waiting registration needs. A download that waits for
// the network keeps waiting in the runtime's Download service until the
// Presenter ends; the next start asks once more. A failure writes one log
// line.
func (p *servicePanel) finishWantedPackages(lifetime context.Context) {
	if _, err := p.modelHostOpenAbstractions(lifetime, "engine", "install", "--wanted", "--json"); err != nil && lifetime.Err() == nil {
		slog.Warn("finishing the wanted packages: {cause}", "component", "engine packages", "cause", strings.ReplaceAll(err.Error(), "\n", ", "))
	}
}

// reconcileModelHost is reconcileSetupModelHost for p's installation. A
// failure writes one log line with the reason.
func (p *servicePanel) reconcileModelHost(lifetime context.Context) {
	if err := p.refreshModelHost(lifetime); err != nil && lifetime.Err() == nil {
		slog.Warn("model hosting failed", "component", "model hosting", "cause", strings.ReplaceAll(err.Error(), "\n", ", "))
	}
}

// refreshModelHost makes the chat package ready when a chat model is
// hosted. With no hosted chat model, or with a chat package installed and
// registered, it changes nothing.
func (p *servicePanel) refreshModelHost(ctx context.Context) error {
	hosted, err := p.modelHostHosted(ctx)
	if err != nil || len(hosted) == 0 {
		return err
	}
	_, err = p.ensureChatPackage(ctx)
	return err
}
