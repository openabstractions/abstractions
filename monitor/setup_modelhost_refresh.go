package main

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// reconcileSetupModelHost declares the hosted chat models again at Presenter
// start, with this installation's engine and programs. An upgrade changes
// what the model host's declaration says: the pinned engine's folder, the
// lender beside modelhostd (residencyd, --residency) and the prompt cache's
// key wrap. A declaration written by an earlier version keeps none of them
// until it is declared again, and Setup declares it only when a person adds
// a model. Here it is declared again once per start; a declaration that
// already says this writes nothing. The Presenter's lifetime bounds it;
// the declaration bounds its own call.
func reconcileSetupModelHost(lifetime context.Context) {
	new(servicePanel).reconcileModelHost(lifetime)
}

// reconcileModelHost is reconcileSetupModelHost for p's installation.
// Without an installed ModelHost feature it writes one log line with the
// reason.
func (p *servicePanel) reconcileModelHost(lifetime context.Context) {
	ctx := lifetime
	feature, err := p.modelHostFeatureStatus()
	if err == nil && !feature.Installed {
		reason := feature.Reason
		if reason == "" {
			reason = "the ModelHost feature is not installed"
		}
		log.Printf("model hosting: hosted models not declared again at start: %s", reason)
		return
	}
	var home setup.Home
	var programs modelHostPrograms
	var pin modelHostPin
	if err == nil {
		home, programs, pin, err = p.modelHostInstalled(ctx, false)
	}
	if err == nil {
		err = p.refreshModelHost(ctx, home, programs, pin)
		if mediaErr := p.setupMediaServer(ctx, home, programs); mediaErr != nil && lifetime.Err() == nil {
			log.Printf("model hosting: the picture server: %s", strings.ReplaceAll(mediaErr.Error(), "\n", ", "))
		}
	}
	if err != nil && lifetime.Err() == nil {
		log.Printf("model hosting: %s", strings.ReplaceAll(err.Error(), "\n", ", "))
	}
}

// refreshModelHost stages the installed pin's bundled engine when the saved
// one is an earlier pin's, then writes the plan of `models host` over the
// hosted models with that engine and this installation's modelhostd. With
// no hosted chat model it does nothing.
func (p *servicePanel) refreshModelHost(ctx context.Context, home setup.Home, programs modelHostPrograms, pin modelHostPin) error {
	hosted, err := p.modelHostHosted(ctx)
	if err != nil || len(hosted) == 0 {
		return err
	}
	engine := p.modelHostEngineState(ctx, home, programs.ModelHost, pin)
	if !engine.Staged {
		bundled := p.modelHostBundledArchive(ctx, programs, pin)
		if !bundled.Available {
			return errors.New(bundled.Reason)
		}
		if _, err := p.stageModelHostBundledEngine(ctx, home, programs, pin, modelHostBundledArchivePath(programs, pin)); err != nil {
			return err
		}
		if engine = p.modelHostEngineState(ctx, home, programs.ModelHost, pin); !engine.Staged {
			return errors.New(engine.Reason)
		}
	}
	return p.modelHostDeclare(ctx, "models", "host", "--engine", engine.Path, "--program", programs.ModelHost, "--json", "--timeout", "30s")
}
