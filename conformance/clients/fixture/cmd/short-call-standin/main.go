// Command short-call-standin serves the generated chat@4, image@2, speech@1,
// transcription@1, embed@1 and asks permission@1 dispatchers at one private
// endpoint, answering every call by the case of
// abstraction-inference/testdata/short-calls.json whose model the request
// names; an ObserveOwnQuestions call names it by its question, and the empty
// question by "-". It prints READY once listening and one line per call it
// receives, SERVED <method> <model>, with an ObserveOwnQuestions call's page
// number after the model, and serves until its standard input closes. A case
// with unknown_method answers every call as an OpenAbstractions that does not
// know it. It takes a request longer than one frame in parts (ipc IPC-S13);
// with --before-parts it answers as a 0.9.0 receiver, which takes none.
//
//	short-call-standin [--before-parts] <cases.json> <endpoint>
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// event is one scripted delta: a text part, a progress mark (a percent for a
// picture, a phase for a chat), an image index, an audio chunk's bytes, a
// transcript segment's text, or the end with its outcome.
// On an ObserveOwnQuestions page it is one question: its id and state, and
// the closing entry has no id.
type event struct {
	Part     *string     `json:"part"`
	Progress interface{} `json:"progress"`
	Image    *int64      `json:"image"`
	Audio    *string     `json:"audio"`
	Segment  *string     `json:"segment"`
	End      string      `json:"end"`
	ID       string      `json:"id"`
	State    string      `json:"state"`
}

type serve struct {
	Pages      [][]event `json:"pages"`
	HoldMs     int64     `json:"hold_ms"`
	Hold       bool      `json:"hold"`
	Refuse     string    `json:"refuse"`
	Reason     string    `json:"reason"`
	Vectors    []string  `json:"vectors"`
	Dimensions int64     `json:"dimensions"`
	// UnknownMethod answers as an OpenAbstractions older than the call.
	UnknownMethod bool `json:"unknown_method"`
}

type testCase struct {
	Name  string `json:"name"`
	Model string `json:"model"`
	Serve serve  `json:"serve"`
}

type standIn struct {
	cases map[string]testCase
	out   *bufio.Writer
	mu    sync.Mutex
	// ops maps a request or operation id to its case's model.
	ops map[string]string
}

func (s *standIn) served(method, model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.out, "SERVED %s %s\n", method, model)
	s.out.Flush()
}

func (s *standIn) caseOf(id string) (testCase, bool) {
	s.mu.Lock()
	model, ok := s.ops[id]
	s.mu.Unlock()
	if !ok {
		return testCase{}, false
	}
	c, ok := s.cases[model]
	return c, ok
}

func (s *standIn) admit(model string) (testCase, string, bool) {
	c, ok := s.cases[model]
	if !ok {
		return c, "", false
	}
	id := "op-" + strings.ReplaceAll(model, "/", "-")
	s.mu.Lock()
	s.ops[id] = model
	s.mu.Unlock()
	return c, id, true
}

// page is the scripted page at cursor, numbered by its events; cursor counts
// pages, and next is the page after it. A held case waits until the caller
// leaves or wait_ms ends and returns an empty page.
func (s *standIn) page(ctx context.Context, c testCase, cursor, waitMs int64) ([]event, int64, int64, bool) {
	if c.Serve.Hold {
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(waitMs) * time.Millisecond):
		}
		return nil, 0, cursor, false
	}
	if cursor < 0 || cursor >= int64(len(c.Serve.Pages)) {
		return nil, 0, cursor, false
	}
	if cursor > 0 && c.Serve.HoldMs > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(c.Serve.HoldMs) * time.Millisecond):
		}
	}
	var sequence int64
	for _, p := range c.Serve.Pages[:cursor] {
		sequence += int64(len(p))
	}
	return c.Serve.Pages[cursor], sequence, cursor + 1, cursor == int64(len(c.Serve.Pages))-1
}

type chat struct {
	*standIn
	ctx context.Context
}

func (h chat) GetHistoryWindow() (inference.ChatHistoryRead, error) {
	return inference.ChatHistoryRead{Outcome: inference.ChatHistoryOutcomeUnavailable}, nil
}

func (h chat) Start(request inference.RequestV4) (inference.ChatAdmission, error) {
	model := request.Target.Model
	h.served("Start", model)
	c, id, ok := h.admit(model)
	if !ok {
		return inference.ChatAdmission{Outcome: inference.ChatStartOutcomeNoHost, Reason: "no case names " + model}, nil
	}
	if c.Serve.UnknownMethod {
		return inference.ChatAdmission{}, inference.DispatchError("unknown_method")
	}
	if c.Serve.Refuse != "" {
		outcome, ok := inference.ParseChatStartOutcome(c.Serve.Refuse)
		if !ok {
			return inference.ChatAdmission{}, fmt.Errorf("case %s refuses with %q, which chat@4 does not know", c.Name, c.Serve.Refuse)
		}
		return inference.ChatAdmission{Outcome: outcome, Reason: c.Serve.Reason}, nil
	}
	return inference.ChatAdmission{Outcome: inference.ChatStartOutcomeAccepted, Request: id, Server: "stand-in", Model: model,
		RetentionMs: 60000, IdleMs: 10000, RetainedDeltas: 256}, nil
}

func (h chat) Observe(request string, cursor, maxDeltas, maxBytes, waitMs int64) (inference.ChatPage, error) {
	c, ok := h.caseOf(request)
	if !ok {
		return inference.ChatPage{Outcome: inference.PageOutcomeUnknown, Next: cursor}, nil
	}
	h.served("Observe", c.Model)
	events, sequence, next, last := h.page(h.ctx, c, cursor, waitMs)
	page := inference.ChatPage{Outcome: inference.PageOutcomePage, Events: []inference.ChatEvent{}, Next: next, AtEnd: last}
	for i, e := range events {
		ev := inference.ChatEvent{Sequence: sequence + int64(i)}
		switch {
		case e.Part != nil:
			ev.Kind, ev.Part = inference.ChatEventKindPart, &inference.ChatPart{Kind: inference.ChatPartKindText, Text: *e.Part}
		case e.Progress != nil:
			phase, _ := e.Progress.(string)
			ev.Kind, ev.Progress = inference.ChatEventKindProgress, &inference.ChatProgress{Phase: inference.ChatProgressPhase(phase)}
		case e.End != "":
			outcome, ok := inference.ParseChatResultOutcome(e.End)
			if !ok {
				return inference.ChatPage{}, fmt.Errorf("case %s ends %q, which chat@4 does not know", c.Name, e.End)
			}
			stop := inference.FinishReasonStop
			ev.Kind, ev.End = inference.ChatEventKindEnd, &inference.ChatResult{Outcome: outcome, FinishReason: &stop}
		default:
			return inference.ChatPage{}, fmt.Errorf("case %s has an event of no chat kind", c.Name)
		}
		page.Events = append(page.Events, ev)
	}
	return page, nil
}

func (h chat) Cancel(request string) (inference.ChatCancellation, error) {
	c, ok := h.caseOf(request)
	if !ok {
		return inference.ChatCancellation{Outcome: inference.CancelOutcomeUnknown}, nil
	}
	h.served("Cancel", c.Model)
	return inference.ChatCancellation{Outcome: inference.CancelOutcomeCancelled}, nil
}

type image struct {
	*standIn
	ctx context.Context
}

func (h image) StartWithGuarantees(request inference.ImageRequestV2, _ []inference.RequestGuarantee) (inference.AdmissionV2, error) {
	return h.Start(request)
}

func (h image) Start(request inference.ImageRequestV2) (inference.AdmissionV2, error) {
	model := request.Target.Model
	h.served("Start", model)
	c, id, ok := h.admit(model)
	if !ok {
		return inference.AdmissionV2{Outcome: inference.StartOutcomeNoHost, Reason: "no case names " + model}, nil
	}
	if c.Serve.Refuse != "" {
		outcome, ok := inference.ParseStartOutcome(c.Serve.Refuse)
		if !ok {
			return inference.AdmissionV2{}, fmt.Errorf("case %s refuses with %q, which image@2 does not know", c.Name, c.Serve.Refuse)
		}
		return inference.AdmissionV2{Outcome: outcome, Reason: c.Serve.Reason}, nil
	}
	return inference.AdmissionV2{Outcome: inference.StartOutcomeAccepted, Operation: id, Host: "stand-in", Model: model,
		RetentionMs: 60000, IdleMs: 10000, RetainedDeltas: 256}, nil
}

func (h image) Observe(operation string, cursor, maxDeltas, maxBytes, waitMs int64) (inference.DeltaPage, error) {
	c, ok := h.caseOf(operation)
	if !ok {
		return inference.DeltaPage{Outcome: inference.PageOutcomeUnknown, Deltas: []inference.Delta{}, Next: cursor}, nil
	}
	h.served("Observe", c.Model)
	events, sequence, next, last := h.page(h.ctx, c, cursor, waitMs)
	page := inference.DeltaPage{Outcome: inference.PageOutcomePage, Deltas: []inference.Delta{}, Next: next, AtEnd: last}
	images := int64(0)
	for _, p := range c.Serve.Pages {
		for _, e := range p {
			if e.Image != nil {
				images++
			}
		}
	}
	for i, e := range events {
		d := inference.Delta{Sequence: sequence + int64(i)}
		switch {
		case e.Image != nil:
			d.Kind, d.ImageResult = inference.DeltaKindImageResult, &inference.ImageResult{Index: *e.Image, Delivery: delivery(*e.Image)}
		case e.Progress != nil:
			percent, _ := e.Progress.(float64)
			d.Kind, d.ImageProgress = inference.DeltaKindImageProgress, &inference.ImageProgress{Percent: int64(percent), Message: "drawing"}
		case e.End != "":
			outcome, ok := inference.ParseReplyOutcome(e.End)
			if !ok {
				return inference.DeltaPage{}, fmt.Errorf("case %s ends %q, which image@2 does not know", c.Name, e.End)
			}
			reply := &inference.ImageReply{Outcome: outcome, Deliveries: []inference.Delivery{}, Host: "stand-in", Model: c.Model}
			if outcome == inference.ReplyOutcomeCompleted {
				reply.Images = images
				for n := int64(0); n < images; n++ {
					reply.Deliveries = append(reply.Deliveries, delivery(n))
				}
			}
			d.Kind, d.ImageEnd = inference.DeltaKindEnd, reply
		default:
			return inference.DeltaPage{}, fmt.Errorf("case %s has an event of no image kind", c.Name)
		}
		page.Deltas = append(page.Deltas, d)
	}
	return page, nil
}

func delivery(index int64) inference.Delivery {
	return inference.Delivery{Digest: fmt.Sprintf("sha256:%064x", index+1), MediaType: "image/png", Size: 64, Location: "local"}
}

func (h image) Cancel(operation string) (inference.Cancellation, error) {
	c, ok := h.caseOf(operation)
	if !ok {
		return inference.Cancellation{Outcome: inference.CancelOutcomeUnknown}, nil
	}
	h.served("Cancel", c.Model)
	return inference.Cancellation{Outcome: inference.CancelOutcomeCancelled}, nil
}

func (h image) GetTiming(string) (inference.TimingRead, error) {
	return inference.TimingRead{Outcome: inference.TimingOutcomeUnknown}, nil
}

// permission answers ObserveOwnQuestions by its case's pages, numbered by the
// cursor; past the last page it waits until wait_ms ends and returns no
// questions. Its other calls know no case.
type permission struct {
	*standIn
	ctx context.Context
}

func (h permission) Request(asks.PermissionIntent) (asks.PermissionObservation, error) {
	return asks.PermissionObservation{Outcome: asks.PermissionOutcomeUnavailable}, nil
}

func (h permission) Observe(string, int64) (asks.PermissionObservation, error) {
	return asks.PermissionObservation{Outcome: asks.PermissionOutcomeUnavailable}, nil
}

func (h permission) ObserveQuestion(string, int64) (asks.PendingQuestion, error) {
	return asks.PendingQuestion{Observation: asks.PermissionObservation{Outcome: asks.PermissionOutcomeUnavailable}}, nil
}

func (h permission) ObserveOwnQuestions(cursor string, waitMs int64, question string) (asks.OwnQuestionPage, error) {
	model := question
	if model == "" {
		model = "-"
	}
	index := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil {
			return asks.OwnQuestionPage{Outcome: asks.OwnQuestionOutcomeInvalid, Questions: []asks.OwnQuestion{}}, nil
		}
		index = n
	}
	h.served("ObserveOwnQuestions", model+" "+strconv.Itoa(index))
	c, ok := h.cases[model]
	if !ok {
		return asks.OwnQuestionPage{Outcome: asks.OwnQuestionOutcomeInvalid, Questions: []asks.OwnQuestion{}}, nil
	}
	if c.Serve.UnknownMethod {
		return asks.OwnQuestionPage{}, asks.DispatchError("unknown_method")
	}
	page := asks.OwnQuestionPage{Outcome: asks.OwnQuestionOutcomePage, Questions: []asks.OwnQuestion{}, Next: strconv.Itoa(index + 1)}
	if index >= len(c.Serve.Pages) {
		select {
		case <-h.ctx.Done():
		case <-time.After(time.Duration(waitMs) * time.Millisecond):
		}
		page.Next = cursor
		return page, nil
	}
	if index > 0 && c.Serve.HoldMs > 0 {
		select {
		case <-h.ctx.Done():
		case <-time.After(time.Duration(c.Serve.HoldMs) * time.Millisecond):
		}
	}
	for _, e := range c.Serve.Pages[index] {
		state, ok := asks.ParseOwnQuestionState(e.State)
		if !ok {
			return asks.OwnQuestionPage{}, fmt.Errorf("case %s has a question state %q, which permission@1 does not know", c.Name, e.State)
		}
		q := asks.OwnQuestion{ID: e.ID, State: state}
		if state == asks.OwnQuestionStatePending && e.ID != "" {
			q.PendingUntilMs = time.Now().Add(time.Minute).UnixMilli()
		}
		page.Questions = append(page.Questions, q)
	}
	return page, nil
}

// operation answers speech@1 and transcription@1, which share Admission,
// DeltaPage and Cancellation; deltas makes one page's deltas.
type operation struct {
	*standIn
	ctx      context.Context
	contract string
	deltas   func(c testCase, events []event, sequence, before int64) ([]inference.Delta, error)
}

func (h operation) start(model string) (inference.Admission, error) {
	h.served("Start", model)
	c, id, ok := h.admit(model)
	if !ok {
		return inference.Admission{Outcome: inference.StartOutcomeNoHost, Reason: "no case names " + model}, nil
	}
	if c.Serve.Refuse != "" {
		outcome, ok := inference.ParseStartOutcome(c.Serve.Refuse)
		if !ok {
			return inference.Admission{}, fmt.Errorf("case %s refuses with %q, which %s does not know", c.Name, c.Serve.Refuse, h.contract)
		}
		return inference.Admission{Outcome: outcome, Reason: c.Serve.Reason}, nil
	}
	return inference.Admission{Outcome: inference.StartOutcomeAccepted, Operation: id, Host: "stand-in", Model: model,
		RetentionMs: 60000, IdleMs: 10000, RetainedDeltas: 256}, nil
}

func (h operation) Observe(id string, cursor, maxDeltas, maxBytes, waitMs int64) (inference.DeltaPage, error) {
	c, ok := h.caseOf(id)
	if !ok {
		return inference.DeltaPage{Outcome: inference.PageOutcomeUnknown, Deltas: []inference.Delta{}, Next: cursor}, nil
	}
	h.served("Observe", c.Model)
	events, sequence, next, last := h.page(h.ctx, c, cursor, waitMs)
	var before int64
	if cursor > 0 && cursor <= int64(len(c.Serve.Pages)) {
		for _, p := range c.Serve.Pages[:cursor] {
			for _, e := range p {
				if e.Audio != nil || e.Segment != nil {
					before++
				}
			}
		}
	}
	deltas, err := h.deltas(c, events, sequence, before)
	if err != nil {
		return inference.DeltaPage{}, err
	}
	return inference.DeltaPage{Outcome: inference.PageOutcomePage, Deltas: deltas, Next: next, AtEnd: last}, nil
}

func (h operation) Cancel(id string) (inference.Cancellation, error) {
	c, ok := h.caseOf(id)
	if !ok {
		return inference.Cancellation{Outcome: inference.CancelOutcomeUnknown}, nil
	}
	h.served("Cancel", c.Model)
	return inference.Cancellation{Outcome: inference.CancelOutcomeCancelled}, nil
}

func endOutcome(c testCase, e event, contract string) (inference.ReplyOutcome, error) {
	outcome, ok := inference.ParseReplyOutcome(e.End)
	if !ok {
		return outcome, fmt.Errorf("case %s ends %q, which %s does not know", c.Name, e.End, contract)
	}
	return outcome, nil
}

type speech struct{ operation }

func (h speech) Start(request inference.SpeechRequest) (inference.Admission, error) {
	return h.start(request.Model)
}
func (h speech) StartByPolicy(_ string, request inference.SpeechRequest) (inference.Admission, error) {
	return h.start(request.Model)
}

func speechDeltas(c testCase, events []event, sequence, before int64) ([]inference.Delta, error) {
	deltas := []inference.Delta{}
	var audio []byte
	for _, p := range c.Serve.Pages {
		for _, e := range p {
			if e.Audio != nil {
				audio = append(audio, *e.Audio...)
			}
		}
	}
	for i, e := range events {
		d := inference.Delta{Sequence: sequence + int64(i)}
		switch {
		case e.Audio != nil:
			d.Kind, d.Audio = inference.DeltaKindAudio, &inference.AudioChunk{Index: before, Data: []byte(*e.Audio)}
			before++
		case e.End != "":
			outcome, err := endOutcome(c, e, "speech@1")
			if err != nil {
				return nil, err
			}
			d.Kind, d.SpeechEnd = inference.DeltaKindEnd, &inference.SpeechReply{Outcome: outcome, Host: "stand-in", Model: c.Model,
				Delivery: inference.Delivery{Digest: fmt.Sprintf("sha256:%064x", len(audio)), MediaType: "audio/wav", Size: int64(len(audio)), Location: "local"}}
		default:
			return nil, fmt.Errorf("case %s has an event of no speech kind", c.Name)
		}
		deltas = append(deltas, d)
	}
	return deltas, nil
}

type transcription struct{ operation }

func (h transcription) Start(request inference.TranscriptionRequest) (inference.Admission, error) {
	return h.start(request.Model)
}
func (h transcription) StartByPolicy(_ string, request inference.TranscriptionRequest) (inference.Admission, error) {
	return h.start(request.Model)
}

func transcriptionDeltas(c testCase, events []event, sequence, before int64) ([]inference.Delta, error) {
	deltas := []inference.Delta{}
	for i, e := range events {
		d := inference.Delta{Sequence: sequence + int64(i)}
		switch {
		case e.Segment != nil:
			d.Kind, d.Segment = inference.DeltaKindSegment, &inference.TranscriptSegment{Index: before, Kind: inference.TranscriptUnitKindSegment,
				StartMs: before * 1000, EndMs: before*1000 + 900, Text: *e.Segment}
			before++
		case e.End != "":
			outcome, err := endOutcome(c, e, "transcription@1")
			if err != nil {
				return nil, err
			}
			d.Kind, d.TranscriptionEnd = inference.DeltaKindEnd, &inference.TranscriptionReply{Outcome: outcome, Language: "en", Host: "stand-in", Model: c.Model}
		default:
			return nil, fmt.Errorf("case %s has an event of no transcription kind", c.Name)
		}
		deltas = append(deltas, d)
	}
	return deltas, nil
}

type embed struct{ *standIn }

func (h embed) Embed(request inference.EmbedRequest) (inference.Embeddings, error) {
	h.served("Embed", request.Model)
	c, ok := h.cases[request.Model]
	if !ok {
		return inference.Embeddings{Outcome: inference.EmbedOutcomeNoHost, Reason: "no case names " + request.Model, Vectors: []string{}}, nil
	}
	if c.Serve.Refuse != "" {
		outcome, ok := inference.ParseEmbedOutcome(c.Serve.Refuse)
		if !ok {
			return inference.Embeddings{}, fmt.Errorf("case %s refuses with %q, which embed@1 does not know", c.Name, c.Serve.Refuse)
		}
		return inference.Embeddings{Outcome: outcome, Reason: c.Serve.Reason, Vectors: []string{}}, nil
	}
	return inference.Embeddings{Outcome: inference.EmbedOutcomeCompleted, Vectors: c.Serve.Vectors, Dimensions: c.Serve.Dimensions,
		Usage: inference.Usage{Input: int64(len(request.Inputs))}, Host: "stand-in", Model: request.Model}, nil
}

func main() {
	args := os.Args[1:]
	parts := true
	if len(args) == 3 && args[0] == "--before-parts" {
		parts, args = false, args[1:]
	}
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: short-call-standin [--before-parts] <cases.json> <endpoint>")
		os.Exit(2)
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var file struct {
		Cases []testCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	s := &standIn{cases: map[string]testCase{}, out: bufio.NewWriter(os.Stdout), ops: map[string]string{}}
	for _, c := range file.Cases {
		s.cases[c.Model] = c
	}
	inner, err := listen.Listen(listen.Endpoint(args[1]))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	l := listen.Sessions(inner, listen.SessionOptions{ContinuedRequests: parts})
	need := identity.Need{User: identity.ProofKernel, Process: identity.ProofPID, Path: identity.ProofPID}
	chats := &inference.ChatV4Dispatcher{HandlerFor: func(ctx context.Context) inference.ChatV4 { return chat{s, ctx} }}
	images := &inference.ImageV2Dispatcher{HandlerFor: func(ctx context.Context) inference.ImageV2 { return image{s, ctx} }}
	embeds := &inference.EmbedderDispatcher{Handler: embed{s}}
	permissions := &asks.PermissionApplicationDispatcher{HandlerFor: func(ctx context.Context) asks.PermissionApplication { return permission{s, ctx} }}
	speeches := &inference.SpeechDispatcher{HandlerFor: func(ctx context.Context) inference.Speech {
		return speech{operation{s, ctx, "speech@1", speechDeltas}}
	}}
	transcriptions := &inference.TranscriptionDispatcher{HandlerFor: func(ctx context.Context) inference.Transcription {
		return transcription{operation{s, ctx, "transcription@1", transcriptionDeltas}}
	}}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				receive := listen.ReceiveFramed
				if parts {
					receive = listen.ReceiveFramedContinued
				}
				call, err := receive(context.Background(), conn, need, listen.DefaultMaxFrame)
				if err != nil {
					return
				}
				defer call.Close()
				frame := call.Frame
				if call.Continued() {
					if frame, err = io.ReadAll(call.Request()); err != nil {
						fmt.Fprintln(os.Stderr, err)
						return
					}
				}
				var reply []byte
				if service, _ := inference.ServiceName(frame); strings.HasPrefix(service, "abstraction.asks/") {
					reply, err = asks.ServeEndpointContext(listen.CallContext(call), frame, "short-call-standin", "0", permissions)
				} else {
					reply, err = inference.ServeEndpointContext(listen.CallContext(call), frame, "short-call-standin", "0", chats, images, speeches, transcriptions, embeds)
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return
				}
				//unchecked: a reply the caller no longer reads is the caller's to report
				call.Reply(reply)
			}()
		}
	}()
	s.mu.Lock()
	fmt.Fprintln(s.out, "READY")
	s.out.Flush()
	s.mu.Unlock()
	//unchecked: any end of standard input stops the stand-in
	io.Copy(io.Discard, os.Stdin)
}
