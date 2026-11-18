package gateway

import (
	"context"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func TestPictureEngineRefusalUsesOnlyReviewedLocalRequests(t *testing.T) {
	const named = "Z-Image-Turbo needs Diffusers Image, which isn't installed on this computer. Install it from the Catalog in OpenAbstractions Panel, then try again."
	const defaultModel = "Pictures need an engine, and none is installed on this computer. Install one from the Catalog in OpenAbstractions Panel, then try again."
	for _, test := range []struct {
		label, model, profile, hosting, reason, want string
		missing, implicit                            bool
	}{
		{"known model no host", "z-image-turbo", "image_batch", "local", "host:router:no-host", named, true, false},
		{"known title not here", "Z-Image-Turbo", "image_batch", "local", "router:not-here", named, true, false},
		{"implicit model", "z-image-turbo", "image_batch", "local", "host:router:not-here", defaultModel, true, true},
		{"no model", "", "image_batch", "local", "host:router:no-host", defaultModel, true, false},
		{"custom model", "user.Z-Image-Turbo", "image_batch", "local", "host:router:no-host", "", true, false},
		{"hosted", "z-image-turbo", "image_batch", "hosted", "host:router:no-host", "", true, false},
		{"video", "z-image-turbo", "video", "local", "host:router:no-host", "", true, false},
		{"pending question", "z-image-turbo", "image_batch", "local", "host:approval:pending", "", true, false},
		{"unknown presence", "z-image-turbo", "image_batch", "local", "host:router:no-host", "", false, false},
	} {
		t.Run(test.label, func(t *testing.T) {
			ctx := withSetupTool(context.Background(), true)
			if test.implicit {
				ctx = context.WithValue(ctx, pictureDefaultModelKey{}, true)
			}
			o := &OA{pictureEngineMissingAt: func(engine string) bool {
				if engine != "" && engine != product.DiffusersModelsHost {
					t.Fatalf("checked unexpected engine %q", engine)
				}
				return test.missing
			}}
			request := JobSubmitInput{Model: test.model, Profile: test.profile, Hosting: test.hosting}
			if got := o.pictureEngineRefusal(ctx, request, test.reason); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestPictureDefaultDoesNotDiagnoseTheIndividualEngine(t *testing.T) {
	f := newFakePictures(t)
	steps := f.steps()
	steps.model = func(context.Context, string) (string, *ImageOutput, error) {
		return "z-image-turbo", nil, nil
	}
	o := &OA{pictureEngineMissingAt: func(engine string) bool {
		return engine == product.DiffusersModelsHost
	}}
	steps.submit = func(ctx context.Context, request JobSubmitInput) (JobSubmitOutput, error) {
		const reason = "host:router:no-host"
		return JobSubmitOutput{Outcome: "invalid", Reason: reason, Message: o.pictureEngineRefusal(ctx, request, reason)}, nil
	}
	got, err := makePicture(context.Background(), steps, ImageInput{Prompt: "a fox"})
	want := "No picture model named z-image-turbo is served on this computer. Setup or Models installs one; leave model out for the person's picture model."
	if err != nil || got.Message != want {
		t.Fatalf("got %q, %v, want the existing refusal", got.Message, err)
	}
}
