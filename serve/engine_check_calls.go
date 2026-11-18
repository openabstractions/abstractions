package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferencejob "github.com/openabstractions/abstraction-inference/go/abstraction/inference/job"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// embedCall is the embed@1 case: one text embedded by the package through
// the runtime's embed@1, which relays the frame to the engine over OA IPC.
func (c *engineCheck) embedCall(ctx context.Context) {
	contract := inference.EmbedContract
	embedder, err := c.machine.ResolveInferenceEmbed(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(contract, engineIncomplete, "the runtime's embed@1: %v", err)
		return
	}
	reply, err := embedder.WithContext(ctx).Embed(iwire.EmbedRequest{Model: c.manifest.Name, Inputs: []string{"Hello from engine check."},
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
	c.lastCall = time.Now()
	switch {
	case err != nil:
		c.set(contract, engineFail, "%v", err)
	case reply.Outcome != iwire.EmbedOutcomeCompleted:
		c.set(contract, engineFail, "embed ended %s: %s", reply.Outcome, reply.Reason)
	case len(reply.Vectors) != 1 || reply.Dimensions < 1:
		c.set(contract, engineFail, "embed completed with %d vectors of %d dimensions for one input", len(reply.Vectors), reply.Dimensions)
	case reply.Host != c.provider:
		c.set(contract, engineFail, "the embedding was computed by %q, not %s", reply.Host, c.provider)
	default:
		c.set(contract, enginePass, "the runtime's embed@1 answered one vector of %d dimensions, computed by %s", reply.Dimensions, reply.Host)
	}
}

// preloadCall is the preload@1 case: the runtime's preload@1 has the
// package load its model and evaluate a conversation's prefix.
func (c *engineCheck) preloadCall(ctx context.Context) {
	contract := inference.PreloadContract
	preloader, err := c.machine.ResolveInferencePreload(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(contract, engineIncomplete, "the runtime's preload@1: %v", err)
		return
	}
	reply, err := preloader.WithContext(ctx).Preload(iwire.Request{Model: c.manifest.Name,
		// A prefix is the text a conversation opens with; it ends before the
		// person's first turn.
		Messages:   []iwire.Message{{Role: iwire.RoleSystem, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "You answer in one short sentence."}}}},
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
	c.lastCall = time.Now()
	switch {
	case err != nil:
		c.set(contract, engineFail, "%v", err)
	case reply.Outcome != iwire.PreloadOutcomeEvaluated && reply.Outcome != iwire.PreloadOutcomeLoaded:
		c.set(contract, engineFail, "preload ended %s: %s", reply.Outcome, reply.Reason)
	case reply.Host != c.provider:
		c.set(contract, engineFail, "the model was preloaded by %q, not %s", reply.Host, c.provider)
	default:
		c.set(contract, enginePass, "the runtime's preload@1 answered %s with %d tokens evaluated by %s", reply.Outcome, reply.Tokens, reply.Host)
	}
}

// videoCall is the video@1 case: one short video as an inference job of
// profile video, which the runtime runs on the package's video@1 (INF-G5).
// The job completes only after the runtime read the video's bytes through
// modelhost's content-reader@1, where the relay copied them from the
// engine's.
func (c *engineCheck) videoCall() {
	const command = "engine check"
	contract := inference.VideoContract
	request := inferencejob.Request{Profile: inferencejob.ProfileVideo, DurationMs: 1000, Image: inferencejob.ImageRequest{Model: c.manifest.Name,
		Mode: inferencejob.ModeGenerate, Prompt: "A red apple turning on a white table.", Size: "256x256", Count: 1,
		Guarantees: []inferencejob.RequestGuarantee{inferencejob.RequestGuaranteeLocalOnly}}}
	required := []string{inference.RecoverableUpstreamGuarantee}
	var key [12]byte
	//unchecked: crypto/rand.Read never fails on supported platforms
	_, _ = rand.Read(key[:])
	submission := api.Submission{Kind: inference.InferenceJobKind, Spec: inferencejob.Encode(&inferencejob.Document{Request: &request}),
		RequiredGuarantees: required, Label: "engine check video"}
	jobs, err := resolveAcceptanceRequiring(c.w, command, endpointExplicit, c.machine, required)
	if err != nil {
		c.set(contract, engineIncomplete, "the runtime's jobs: %v", err)
		return
	}
	call, done := c.w.call()
	window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(call).GetHistoryWindow()
	done()
	if err != nil {
		c.set(contract, engineIncomplete, "the runtime's job history: %v", err)
		return
	}
	submission.Identity = api.RequestIdentity{HistoryEpoch: window.HistoryEpoch, Key: "engine-check-video-" + hex.EncodeToString(key[:])}
	if _, err := submit(c.w, command, jobs, submission); err != nil {
		c.set(contract, engineFail, "video job: %v", err)
		return
	}
	snapshot, err := follow(c.w, command, operationsFollower{jobs}, submission.Identity, nil)
	c.lastCall = time.Now()
	if err == nil {
		err = terminalExit(command, snapshot)
	}
	switch {
	case err != nil:
		c.set(contract, engineFail, "video job: %v", err)
	case snapshot.State != api.WorkStateComplete:
		c.set(contract, engineFail, "the video job ended %s", snapshot.State)
	default:
		c.set(contract, enginePass, "the runtime's video job completed on %s's video@1, its bytes read through modelhost's content-reader@1", c.provider)
	}
}
