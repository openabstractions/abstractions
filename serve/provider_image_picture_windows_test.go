//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/providerhost"
	router "github.com/openabstractions/abstraction-router/go"
)

// This file is the one harness for a picture through a declared image
// provider built on the provider kit: the fixture provider below, the app
// that asks for the picture, and the test that runs both through a started
// runtime.

const (
	kitImageProviderArg = "-oa-kit-image-provider"
	kitImageAppArg      = "-oa-kit-image-app"
	kitImageModel       = "fixture-checkpoint"
)

func init() {
	if len(os.Args) == 6 && os.Args[1] == kitImageProviderArg {
		os.Exit(runKitImageProvider(os.Args[2], os.Args[3], os.Args[4], os.Args[5]))
	}
	if len(os.Args) == 4 && os.Args[1] == kitImageAppArg {
		os.Exit(runKitImageApp(os.Args[2], os.Args[3]))
	}
}

// upstreamEngine asks the ComfyUI at base for each picture: it reads the
// picture ComfyUI's /view answers. The test's fake ComfyUI serves one pixel.
type upstreamEngine struct{ base string }

func (upstreamEngine) Unsupported(req iwire.ImageRequest) string {
	if req.Mode != iwire.ImageModeGenerate || req.Count != 1 {
		return "image:request"
	}
	return ""
}

func (e upstreamEngine) Run(ctx context.Context, _ string, _ iwire.ImageRequest, _ map[string]inference.ImageInput, _ func(int64, string)) inference.ImageEngineReply {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.base+"/view?filename=oa.png&type=output", nil)
	if err != nil {
		return inference.ImageEngineReply{Outcome: iwire.ReplyOutcomeUnavailable, Reason: "engine:request"}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return inference.ImageEngineReply{Outcome: iwire.ReplyOutcomeCancelled, Reason: "caller"}
		}
		return inference.ImageEngineReply{Outcome: iwire.ReplyOutcomeUnavailable, Reason: "engine:unreachable"}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return inference.ImageEngineReply{Outcome: iwire.ReplyOutcomeUnavailable, Reason: "engine:view"}
	}
	return inference.ImageEngineReply{Outcome: iwire.ReplyOutcomeCompleted, Images: []inference.ImageOutput{{Data: data, MediaType: "image/png"}}}
}

// fakeComfyUI serves one pixel at /view on loopback, as ComfyUI serves a
// finished picture.
func fakeComfyUI(t *testing.T) string {
	t.Helper()
	pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
	pixel.Set(0, 0, color.RGBA{R: 200, G: 40, B: 40, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, pixel); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/view" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(buf.Bytes())
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// runKitImageProvider serves image@1 and models@1 at endpoint for the
// runtime program, as the ComfyUI image provider does, listing its model live
// and taking pictures from the ComfyUI at base.
func runKitImageProvider(endpoint, runtime, store, base string) int {
	host, err := router.NewImageEngine("kit-image", nil)
	if err != nil {
		return fixtureExit(3, "image host: %v", err)
	}
	host.ReportInventory(func(context.Context) ([]string, error) { return []string{kitImageModel}, nil })
	provider, err := providerhost.NewImage(providerhost.ImageConfig{Endpoint: endpoint, RuntimePrograms: []string{runtime}, Host: host,
		Engine: upstreamEngine{base: base}, StoreRoot: store, RecordPath: filepath.Join(store, "uploads.json")})
	if err != nil {
		return fixtureExit(3, "image provider: %v", err)
	}
	if err := provider.Serve(context.Background()); err != nil {
		return fixtureExit(4, "image provider serve: %v", err)
	}
	return 0
}

type kitImageResult struct {
	Start  string `json:"start"`
	Reason string `json:"reason"`
	End    string `json:"end"`
	Images int64  `json:"images"`
}

// runKitImageApp asks the runtime's image@1 at endpoint for one picture and
// records how it ended.
func runKitImageApp(endpoint, resultPath string) int {
	client := iwire.NewImageClient(listen.FrameClient{Endpoint: endpoint, Timeout: fixtureClientTimeout, MaxFrame: 1 << 20})
	var result kitImageResult
	admission, err := client.Start(iwire.ImageRequest{Model: kitImageModel, Mode: iwire.ImageModeGenerate, Prompt: "one red pixel", Size: "auto", Count: 1,
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
	if err != nil {
		return fixtureExit(10, "image Start: %v", err)
	}
	result.Start, result.Reason = admission.Outcome.String(), admission.Reason
	if admission.Outcome == iwire.StartOutcomeAccepted {
		for cursor := int64(0); result.End == ""; {
			page, err := client.Observe(admission.Operation, cursor, 256, 65536, 5000)
			if err != nil || page.Outcome != iwire.PageOutcomePage {
				return fixtureExit(11, "image Observe: %v %v", page.Outcome, err)
			}
			for _, delta := range page.Deltas {
				if delta.ImageEnd != nil {
					result.End, result.Reason, result.Images = delta.ImageEnd.Outcome.String(), delta.ImageEnd.Reason, delta.ImageEnd.Images
				}
			}
			if page.AtEnd && result.End == "" {
				return fixtureExit(12, "image Observe ended with no reply")
			}
			cursor = page.Next
		}
	}
	raw, _ := json.Marshal(result)
	if err := os.WriteFile(resultPath, raw, 0o600); err != nil {
		return fixtureExit(13, "result: %v", err)
	}
	return 0
}

// An image provider declared with image@1 and models@1 and no models is
// read once at the runtime's start, then answers an app's picture through
// the runtime.
func TestDeclaredImageProviderReturnsAPicture(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	program := copyTestBinary(t, "oa-kit-image-provider")
	app := copyTestBinary(t, "oa-kit-image-app")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	stop := startInferenceRuntime(t, options)
	defer stop()
	cliEndpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	const name = "kit-image"
	add := []string{"add", name, "--program", program, "--provider-endpoint", name, "--contract", inference.ImageContract, "--contract", modelsContract,
		"--profiles", "image", "--guarantee", fixtureGuarantee, "--arg", kitImageProviderArg, "--arg", "{endpoint}", "--arg", self, "--arg", t.TempDir(), "--arg", fakeComfyUI(t)}
	if out, err := runProvider(t, append(add, cliEndpoint...)...); err != nil {
		t.Fatalf("add image provider: %v\n%s", err, out)
	}
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	resolved, err := resolution.NewUnverifiedClient(options.endpoint, fixtureClientTimeout).Resolve(ctx, fwire.ResolveRequest{
		Capability: "abstraction.inference", Contracts: []string{inference.ImageContract}, Guarantees: []string{fixtureGuarantee}, Scope: fwire.ScopeLocal})
	if err != nil || resolved.Status != fwire.ResolutionStatusResolved || resolved.Reference == nil || resolved.Reference.Provider != name {
		t.Fatalf("image resolution: %+v %v; providers %+v", resolved, err, providerStates(t, cliEndpoint)[name])
	}
	setCompleteRule(t, options.endpoint, app, name, true)
	gwGrant(t, options, app, contentWriteAction, "output:image")
	gwGrant(t, options, app, contentReadAction, "output:image")
	var result kitImageResult
	eventuallyInTest(t, "a picture through the declared provider", func() bool {
		path := filepath.Join(t.TempDir(), "result.json")
		if output, err := exec.CommandContext(t.Context(), app, kitImageAppArg, resolved.Reference.Endpoint, path).CombinedOutput(); err != nil {
			t.Fatalf("image app: %v: %s", err, output)
		}
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, &result) != nil {
			t.Fatalf("image app result %q: %v", raw, err)
		}
		if result.Start == iwire.StartOutcomeAccepted.String() && result.End != iwire.ReplyOutcomeCompleted.String() {
			t.Fatalf("the accepted picture did not complete: %+v", result)
		}
		return result.End == iwire.ReplyOutcomeCompleted.String()
	})
	if result.Images != 1 {
		t.Fatalf("picture reply: %+v", result)
	}
}
