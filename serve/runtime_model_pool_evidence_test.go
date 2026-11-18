package main

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	model "github.com/openabstractions/abstraction-model/go"
	modelclient "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	router "github.com/openabstractions/abstraction-router/go"
)

// A graphics card the instrument does not list reads instrument none and
// held 0, Fit marks its pool as estimated, and the resources command says
// the card's use is not measured.
func TestUnmeasuredCardReadsEstimated(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("current Program proof limitation on the AF_UNIX fixture")
	}
	fixed := instrument.NewFixed()
	fixed.Set(instrument.Memory, instrument.FixedResource{Capacity: 64 << 30})
	table := resourceservice.NewTable(fixed, nil, runtimeWait)
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	o, _ := isolatedRuntime(t)
	modelEndpoint := o.endpoint + "-model"
	h, err := host.Listen(host.Options{
		Endpoint: o.endpoint, ConfigEndpoint: o.configEndpoint, LogEndpoint: o.logEndpoint, ConfigWithoutMachine: true,
		ModelRegistry: model.NewServiceRegistry(), ModelEndpoint: modelEndpoint, ModelCatalogue: chatCatalogueRead(nil),
		Router: router.New(), RouterEndpoint: o.endpoint + "-router", ResourceTable: table,
		ResourceTableEndpoint: o.endpoint + "-table", ResourceLeases: book,
		RouterPolicy: func(context.Context, *identity.Peer, string, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		h.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	state, err := table.Holders(instrument.Card0, false)
	if err != nil || state.Instrument != instrument.NameNone || state.Held != 0 {
		t.Fatalf("card:0 reads instrument %q held %d (%v), want none and 0", state.Instrument, state.Held, err)
	}
	c := modelclient.NewModelCatalogClient(listen.FrameClient{Endpoint: modelEndpoint, Server: fixtureServer(modelEndpoint)})
	fit, err := c.WithContext(ctx).Fit(modelclient.CatalogUseCode)
	if err != nil {
		t.Fatal(err)
	}
	if fit.Outcome != modelclient.FitOutcomeFitted || fit.PoolEvidence == nil || *fit.PoolEvidence != modelclient.PoolEvidenceEstimated {
		t.Fatalf("Fit answers %v with pool evidence %v, want fitted and estimated", fit.Outcome, fit.PoolEvidence)
	}
	var printed bytes.Buffer
	if err := printResources(&printed, resourcesOutput{Resources: []resourceOutput{projectResource(state)}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(printed.String(), "card:0  use not measured") {
		t.Fatalf("resources printed %q", printed.String())
	}
}
