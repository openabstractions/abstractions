package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	facade "github.com/openabstractions/abstraction-facade/go"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// huggingFaceHost and downloadConsumer scope the credential the gated
// Lightricks files are fetched with.
const (
	huggingFaceHost  = "huggingface.co"
	downloadConsumer = "abstraction.download/http-execution@1"
)

// stepVideo is the step's video part: the first video offer of the
// installed engine packages, nil where none offers video.
func (p *servicePanel) stepVideo() *setup.StepVideo {
	offer, ok := product.FirstInstalledOffer("video")
	if !ok {
		return nil
	}
	return &setup.StepVideo{Offer: offer,
		Served: func(ctx context.Context) (bool, error) { return stepVideoRouted(ctx, offer.Model, true) },
		Get: func(ctx context.Context) error {
			return p.modelHostDeclare(ctx, stepVideoArgs(offer.Model, stepVideoCredential(ctx, listCredentials))...)
		},
		// A served video set is the one apps get; Setup writes no
		// default.
		AccountSelected: func(context.Context) (bool, error) { return true, nil },
		SelectAccount: func(ctx context.Context) error {
			wait := stepRouteWait(ctx)
			for {
				served, err := stepVideoRouted(ctx, offer.Model, true)
				if err != nil {
					return err
				}
				if served {
					return nil
				}
				if err := wait(ctx); err != nil {
					return fmt.Errorf("the runtime cannot route %s for video: %w", offer.Model, err)
				}
			}
		},
	}
}

// stepVideoArgs is the command that gets a video set ready:
// openabstractions models host --video-model SET --get, with the person's
// Hugging Face credential when one is registered.
func stepVideoArgs(set, credential string) []string {
	args := []string{"models", "host", "--video-model", set, "--get"}
	if credential != "" {
		args = append(args, "--credential", credential)
	}
	return args
}

// stepVideoRouted reports whether the runtime's router serves model for
// video on this PC: a host here holds it or has it installed.
func stepVideoRouted(ctx context.Context, model string, fresh bool) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	router, err := panelMachine().ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return false, err
	}
	pick, err := router.WithContext(ctx).Pick(routerclient.PickRequest{Model: model, Profile: "video", Fresh: fresh})
	if err != nil {
		return false, err
	}
	return slices.Contains([]string{"resident", "would-load"}, pick.Decision.Verdict), nil
}

// listCredentials reads one page of the account's credential names.
func listCredentials(ctx context.Context, cursor string) (cwire.MetadataPage, error) {
	holder, err := panelMachine().ResolveCredentialsHolder(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return cwire.MetadataPage{}, err
	}
	return holder.WithContext(ctx).List(cursor, 32)
}

// stepVideoCredential is the name of the person's active credential for
// Hugging Face downloads, the first by name; "" when none is registered or
// the list cannot be read (display data: the download then runs without
// one and a gated file stops it).
func stepVideoCredential(ctx context.Context, list func(context.Context, string) (cwire.MetadataPage, error)) string {
	var names []string
	cursor := ""
	for range 16 {
		page, err := list(ctx, cursor)
		if err != nil || page.Outcome != cwire.PageOutcomePage {
			slog.Warn("the credential list: {cause} {outcome}", "component", "setup video", "cause", err, "outcome", page.Outcome)
			break
		}
		for _, r := range page.Records {
			if r.State == cwire.StateActive && slices.Contains(r.Scope.Targets, huggingFaceHost) && slices.Contains(r.Scope.Consumers, downloadConsumer) {
				names = append(names, r.Name)
			}
		}
		if page.Complete || page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(names) == 0 {
		return ""
	}
	return slices.Min(names)
}

// stepVideoSet is the model an app's request for video sets up: the first
// video offer of the installed engine packages.
func stepVideoSet() string {
	offer, _ := product.FirstInstalledOffer("video")
	return offer.Model
}
