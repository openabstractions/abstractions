package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// pictureModelFake is the picture-model controller's status and its
// prepare verbs.
type pictureModelFake struct {
	setup.ModelController
	status      setup.ModelStatus
	configures  int
	reconciles  int
	configureTo setup.ModelStatus
}

func (f *pictureModelFake) Status(context.Context) (setup.ModelStatus, error) { return f.status, nil }
func (f *pictureModelFake) Configure(context.Context, bool, func(int64, int64) error) (setup.ModelStatus, error) {
	f.configures++
	f.status = f.configureTo
	return f.status, nil
}
func (f *pictureModelFake) ReconcileProvider(context.Context) (setup.ModelStatus, error) {
	f.reconciles++
	f.status = f.configureTo
	return f.status, nil
}

// Prepare follows the Setup page's Prepare: a prepared engine needs
// nothing, otherwise it prepares (Configure resolves a preparing marker).
func TestSetupStepPictureConfigure(t *testing.T) {
	ctx := context.Background()
	ready := setup.ModelStatus{Approved: true, ProviderConfigured: true, Ready: true}
	model := &pictureModelFake{configureTo: ready}
	o := stepPictureOwners{model: model}
	if err := o.prepare(ctx); err != nil || model.configures != 1 || model.reconciles != 0 {
		t.Fatalf("prepare = %v configures %d reconciles %d", err, model.configures, model.reconciles)
	}
	model.status = setup.ModelStatus{ProviderConfiguring: true}
	if err := o.prepare(ctx); err != nil || model.reconciles != 0 || model.configures != 2 {
		t.Fatalf("preparing = %v configures %d reconciles %d", err, model.configures, model.reconciles)
	}
	if err := o.prepare(ctx); err != nil || model.configures != 2 || model.reconciles != 0 {
		t.Fatalf("prepared = %v configures %d reconciles %d", err, model.configures, model.reconciles)
	}
	model.status, model.configureTo = setup.ModelStatus{}, setup.ModelStatus{ProviderConfiguring: true}
	if err := o.prepare(ctx); err == nil {
		t.Fatal("an unprepared engine read as prepared")
	}
	// The owner's 2026-11-09 report: a recorded preparation whose engine
	// check fails is a failure, never a step on to Ready.
	model.status = setup.ModelStatus{Approved: true, ProviderConfigured: true}
	if err := o.prepare(ctx); err == nil {
		t.Fatal("a model the engine does not serve was prepared")
	}
	model.status.Ready = true
	var routed []string
	o.live = func(_ context.Context, engine setup.AppID, name string) error {
		routed = append(routed, string(engine)+" "+name)
		return errors.New("the runtime cannot route the picture model yet")
	}
	if err := o.prepare(ctx); err == nil || !strings.Contains(err.Error(), "cannot route") {
		t.Fatalf("a model the runtime cannot route was prepared: %v", err)
	}
	if len(routed) != 1 || routed[0] != "lemonade "+setup.BF16ModelID {
		t.Fatalf("live check = %q", routed)
	}
	o.live = func(context.Context, setup.AppID, string) error { return nil }
	if err := o.prepare(ctx); err != nil {
		t.Fatalf("a served model = %v", err)
	}
}

// A fresh Lemonade preparation routes only once the runtime inventory has
// hashed the new files: prepare keeps asking the router until it routes.
func TestSetupStepPictureConfigureWaitsForTheRoute(t *testing.T) {
	ctx := context.Background()
	ready := setup.ModelStatus{Approved: true, ProviderConfigured: true, Ready: true}
	o := stepPictureOwners{model: &pictureModelFake{configureTo: ready}}
	answers := []string{"not-here", "not-here", "would-load"}
	o.live = func(context.Context, setup.AppID, string) error {
		verdict := answers[0]
		answers = answers[1:]
		if verdict != "would-load" {
			return errors.New("the runtime cannot route the picture model yet: " + verdict)
		}
		return nil
	}
	waits := 0
	o.routeWait = func(context.Context) func(context.Context) error {
		return func(context.Context) error { waits++; return nil }
	}
	if err := o.prepare(ctx); err != nil || waits != 2 || len(answers) != 0 {
		t.Fatalf("prepare = %v waits %d", err, waits)
	}
	// At the deadline the last answer is the failure.
	o.live = func(context.Context, setup.AppID, string) error { return errors.New("not-here") }
	o.routeWait = func(context.Context) func(context.Context) error {
		n := 0
		return func(context.Context) error {
			if n++; n > 3 {
				return errors.New("deadline")
			}
			return nil
		}
	}
	if err := o.prepare(ctx); err == nil || err.Error() != "not-here" {
		t.Fatalf("an unrouted model was prepared: %v", err)
	}
}

// A step run's offer reads only cheap state: the engine's deep check
// (verify-setup, engine check) runs once, in prepare.
func TestSetupStepPictureOfferRunsNoDeepCheck(t *testing.T) {
	ctx := context.Background()
	ready := setup.ModelStatus{Approved: true, ProviderConfigured: true, Ready: true}
	o := stepPictureOwners{model: &pictureModelFake{status: ready, configureTo: ready}}
	checks := 0
	o.check = func(context.Context, setup.AppID) error { checks++; return nil }
	if offer, err := o.offerModel(ctx, setup.StepPictureOffer{Engine: setup.SelectionEngine}); err != nil || !offer.Configured || checks != 0 {
		t.Fatalf("offer = %+v, %v, checks %d", offer, err, checks)
	}
	if err := o.prepare(ctx); err != nil || checks != 1 {
		t.Fatalf("prepare = %v, checks %d", err, checks)
	}
	o.check = func(context.Context, setup.AppID) error { return errors.New("the picture engine's check did not pass") }
	if err := o.prepare(ctx); err == nil {
		t.Fatal("a failed engine check prepared")
	}
}

// An app's picture request picks a routed account default, and the served
// model only on an account with no picture default.
func TestInstalledPictureChoiceKeepsThePersonsDefault(t *testing.T) {
	routed := func(models ...string) func(string) error {
		return func(model string) error {
			if slices.Contains(models, model) {
				return nil
			}
			return errors.New("not routed")
		}
	}
	for _, row := range []struct {
		name     string
		defaults []string
		served   string
		routed   []string
		want     string
	}{
		{"routed default", []string{"hosted", "local"}, "served", []string{"local", "served"}, "local"},
		{"unrouted default keeps it", []string{"hosted"}, "served", []string{"served"}, ""},
		{"no default takes the served model", nil, "served", []string{"served"}, "served"},
		{"nothing routed", nil, "served", nil, ""},
	} {
		if got := installedPictureChoice(row.defaults, row.served, routed(row.routed...)); got != row.want {
			t.Errorf("%s: chose %q, want %q", row.name, got, row.want)
		}
	}
}
