package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// stepPictureFixture runs the setup step's preparation, as the installer's
// Finish (no requester) and an app's sign-in request for pictures do, with
// open standing in for the provider's reads. It answers the step's picture
// owner and the log the step wrote.
func stepPictureFixture(t *testing.T, requester *setup.StepRequester, open func(context.Context) error) (*setup.StepPictures, string) {
	t.Helper()
	personFolders(t)
	setup.UseUserState()
	reconcile := setupReconcileProviderRecords
	setupReconcileProviderRecords = func(context.Context) error { return nil }
	opener := stepOpenPictureModel
	stepOpenPictureModel = func(_ *servicePanel, ctx context.Context, _ setup.AppID) (setup.ModelController, error) {
		if err := open(ctx); err != nil {
			return setup.ModelController{}, err
		}
		return setup.ModelController{}, nil
	}
	var logged bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() {
		setupReconcileProviderRecords, stepOpenPictureModel = reconcile, opener
		log.SetOutput(writer)
	})
	p := &servicePanel{setupFeatureCheck: func() (setup.FeatureStatus, error) {
		return setup.FeatureStatus{Installed: true, Available: true}, nil
	}}
	step, err := p.setupStep(t.Context(), nil, requester)
	if err != nil {
		t.Fatalf("setup step: %v", err)
	}
	return step.Owners.Pictures, logged.String()
}

var stepPictureRequesters = map[string]*setup.StepRequester{
	"finish":  nil,
	"sign-in": {App: "Example", Use: setup.UseImage},
}

// A provider that never answers holds neither step: each read ends at its
// limit, pictures are not offered, and the log says the provider was late.
func TestSetupStepPictureReadsEndWhenTheProviderNeverAnswers(t *testing.T) {
	for name, requester := range stepPictureRequesters {
		t.Run(name, func(t *testing.T) {
			pictures, logged := stepPictureFixture(t, requester, func(ctx context.Context) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("the provider read has no end")
				}
				<-ctx.Done()
				return ctx.Err()
			})
			assertPicturesLate(t, pictures)
			if !strings.Contains(logged, "pictures are not offered") || !strings.Contains(logged, errProviderLate.Error()) {
				t.Fatalf("log: %s", logged)
			}
		})
	}
}

// assertPicturesLate checks the step offers no pictures and says the
// provider was late.
func assertPicturesLate(t *testing.T, pictures *setup.StepPictures) {
	t.Helper()
	if pictures == nil || pictures.Offer == nil {
		t.Fatal("the step lost the late provider's reason")
	}
	if offer, err := pictures.Offer(t.Context()); err != nil || offer.Reason != setup.PictureProviderLate {
		t.Fatalf("offer = %+v, %v", offer, err)
	}
}

// The provider opens in time and its offer read never answers: the offer
// read ends at its limit, no pictures are offered and the log says so.
func TestSetupStepPictureOfferReadEndsWhenTheProviderNeverAnswers(t *testing.T) {
	for name, requester := range stepPictureRequesters {
		t.Run(name, func(t *testing.T) {
			// A sign-in offer first names a reviewed picture package for
			// this computer; those packages are reviewed for Windows.
			if requester != nil && runtime.GOOS != "windows" {
				t.Skip("not run: no reviewed picture package for this platform")
			}
			offerRead := stepOfferModel
			stepOfferModel = func(_ stepPictureOwners, ctx context.Context, _ setup.StepPictureOffer) (setup.StepPictureOffer, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("the offer read has no end")
				}
				<-ctx.Done()
				return setup.StepPictureOffer{}, ctx.Err()
			}
			t.Cleanup(func() { stepOfferModel = offerRead })
			pictures, _ := stepPictureFixture(t, requester, func(context.Context) error { return nil })
			if pictures == nil || pictures.Offer == nil {
				t.Fatal("pictures were not prepared")
			}
			var logged bytes.Buffer
			writer := log.Writer()
			log.SetOutput(&logged)
			defer log.SetOutput(writer)
			offer, err := pictures.Offer(t.Context())
			if err != nil || offer.Reason != setup.PictureProviderLate {
				t.Fatalf("offer = %+v, %v", offer, err)
			}
			if !strings.Contains(logged.String(), "pictures are not offered") || !strings.Contains(logged.String(), errProviderLate.Error()) {
				t.Fatalf("log: %s", logged.String())
			}
		})
	}
}

// A step whose provider never answered returns and releases the session's
// step claim: the next step takes it as usual.
func TestSetupStepClaimIsFreeAfterALateProvider(t *testing.T) {
	name := fmt.Sprintf("OpenAbstractions.SetupStep.late-test-%d", os.Getpid())
	release, acquired, err := claimNamed(name)
	if err != nil || !acquired {
		t.Fatalf("first claim = %v, %v", acquired, err)
	}
	pictures, _ := stepPictureFixture(t, nil, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	assertPicturesLate(t, pictures)
	release()
	again, acquired, err := claimNamed(name)
	if err != nil || !acquired {
		t.Fatalf("the next step was told a step runs: %v, %v", acquired, err)
	}
	again()
}

// A provider that answers within the limit has pictures offered.
func TestSetupStepPictureReadsWaitForASlowProvider(t *testing.T) {
	for name, requester := range stepPictureRequesters {
		t.Run(name, func(t *testing.T) {
			pictures, logged := stepPictureFixture(t, requester, func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Error("the provider read has no end")
					return nil
				}
				select {
				case <-time.After(time.Until(deadline) / 4):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			if pictures == nil {
				t.Fatalf("pictures were not offered; log: %s", logged)
			}
		})
	}
}
