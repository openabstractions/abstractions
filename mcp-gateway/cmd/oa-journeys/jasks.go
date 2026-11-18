//go:build windows

package main

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	identity "github.com/openabstractions/abstraction-identity"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// J-ANSWERER checks that the journey-started OpenCode connector cannot
// answer on the existing Asks service. Codex's routine picture question
// still reaches the person through the isolated Panel.
func init() { register(80, "J-ANSWERER", runAnswerer) }

const (
	answererBase = "oa-opencode-integration"
	askerBase    = "oa-codex-integration"
)

// pictureToolName is the gateway's picture tool (mcp-gateway/gateway/image.go).
const pictureToolName = "oa_image_generate"

// checkConnectorAsksRefusal checks the existing service and catalogue on a
// question that is pending with the person in this isolated journey.
func checkConnectorAsksRefusal(ctx context.Context, s *session, r *result, id string) {
	unlisted := true
	for _, name := range gateway.AsksAnsweringToolNames() {
		if !r.check(name+" unlisted", s.tools[name] == nil, "tools: %s", toolNames(s.tools)) {
			unlisted = false
		}
	}
	for _, name := range gateway.AsksToolNames() {
		if !r.check(name+" listed", s.tools[name] != nil, "tools: %s", toolNames(s.tools)) {
			continue
		}
		res, text, out, err := s.call(ctx, name, map[string]any{"limit": 32})
		records, _ := out["records"].([]any)
		choices, _ := out["choices"].([]any)
		r.check(name+" refuses connector observation", err == nil && res != nil && !res.IsError &&
			out["outcome"] == "forbidden" && len(records) == 0 && len(choices) == 0, "%s", clip(firstNonEmpty(text, errString(err)), 300))
	}
	if !unlisted {
		return
	}
	for _, name := range gateway.AsksAnsweringToolNames() {
		args := map[string]any{}
		if name != "oa_asks_request_answering" {
			args = map[string]any{"id": id, "option": "allow"}
		}
		checkConnectorAnswerRefusal(ctx, s, r, name, args, name+" refuses the connector")
	}
}

func checkConnectorAnswerRefusal(ctx context.Context, s *session, r *result, name string, args map[string]any, label string) {
	res, text, out, err := s.call(ctx, name, args)
	r.check(label, err == nil && res != nil && res.IsError && text == gateway.AsksAnsweringRefusal && len(out) == 0,
		"%s", clip(firstNonEmpty(text, errString(err)), 300))
}

// checkPersonPictureQuestion keeps the fixture person paused while the
// connector is refused, then lets the person answer the same occurrence.
func checkPersonPictureQuestion(ctx context.Context, e *env, r *result, connector, requester *session, program string) {
	if !r.check("Codex lists the picture tool", requester.tools[pictureToolName] != nil, "tools: %s", toolNames(requester.tools)) {
		return
	}
	e.answers.pause()
	defer e.answers.resume()
	mark := e.answers.mark()
	pictureCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		//unchecked: session.call records the reply, and the question below proves the request reached the runtime
		_, _, _, _ = requester.call(pictureCtx, pictureToolName, map[string]any{"prompt": "a lighthouse at dusk", "size": "auto"})
	}()
	defer func() {
		cancel()
		<-done
	}()
	question := waitPanelQuestion(ctx, e, func(q askedRow) bool { return sameJourneyProgram(q.About, program) }, 60*time.Second)
	if !r.check("the person's picture question is pending", question.ID != "", "no question for %s", program) {
		return
	}
	checkConnectorAsksRefusal(ctx, connector, r, question.ID)
	intact := false
	for _, pending := range panelPending(ctx, e, program) {
		intact = intact || pending == question
	}
	r.check("the same question stays with the person after the refusal", intact, "question %s", question.ID)
	e.answers.resume()
	e.answers.waitIDs(ctx, []string{question.ID}, 60*time.Second)
	answered := false
	for _, q := range e.answers.since(mark) {
		answered = answered || q.ID == question.ID && q.Answer != ""
	}
	r.check("the person answers the original question", answered, "question %s", question.ID)
}

func runAnswerer(ctx context.Context, e *env, _ *options, r *result) {
	if !ensureJourneyImageProvider(ctx, e, r) {
		return
	}
	if err := writePicturePolicy(ctx, e, testImageModel); !r.check("picture policy written", err == nil, "%v", err) {
		return
	}
	ans, err := e.enrollAgent(ctx, answererBase, "OpenCode")
	if !r.check("OpenCode's connection kept", err == nil, "%v", err) {
		return
	}
	asker, err := e.enrollAgent(ctx, askerBase, "Codex")
	if !r.check("Codex's connection kept", err == nil, "%v", err) {
		return
	}
	sa, err := e.connect(ctx, ans, []string{"OA_OPENCODE_HOST_CHAT_ID=" + newUUID()})
	if !r.check("journey OpenCode connector connected", err == nil, "%v", err) {
		return
	}
	defer sa.Close()
	sb, err := e.connect(ctx, asker, nil)
	if !r.check("journey Codex connector connected", err == nil, "%v", err) {
		return
	}
	defer sb.Close()
	defer func() { r.Calls = sa.calls + sb.calls }()
	checkPersonPictureQuestion(ctx, e, r, sa, sb, asker.program)
}

// ensureJourneyImageProvider declares the test picture provider J-PIC
// declares, once per isolated runtime.
func ensureJourneyImageProvider(ctx context.Context, e *env, r *result) bool {
	listed, _ := e.cli(ctx, "provider", "list")
	if strings.Contains(listed, "journey-image") {
		return true
	}
	store := filepath.Join(e.work, "image-provider")
	out, err := e.cli(ctx, "provider", "add", "journey-image", "--program", filepath.Join(e.bin, "journey-image.exe"),
		"--provider-endpoint", "journey-image-"+newID()[:6],
		"--contract", "abstraction.inference/image@1", "--contract", "abstraction.storage/content-reader@1", "--contract", "abstraction.storage/content-writer@1",
		"--profiles", "image", "--model", testImageModel,
		"--arg", "-endpoint", "--arg", "{endpoint}", "--arg", "-runtime", "--arg", e.runtime, "--arg", "-store", "--arg", store)
	return r.check("picture provider declared", err == nil, "%v %s", err, strings.TrimSpace(out))
}

func enrollmentPermitted(out map[string]any) bool {
	word, _ := firstOf(out, "outcome", "Outcome").(string)
	outcome, _ := rightswire.ParseDecisionOutcome(word)
	return outcome == rightswire.DecisionOutcomePermitted
}

func asksAnswerOutcome(out map[string]any) askswire.OperatorDecisionOutcome {
	word, _ := firstOf(out, "outcome", "Outcome").(string)
	outcome, _ := askswire.ParseOperatorDecisionOutcome(word)
	return outcome
}

func firstOf(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}

type askedRow struct{ ID, Key, About, Text, Option string }

// panelPending is what the person sees waiting on the Questions page about
// one program.
func panelPending(ctx context.Context, e *env, program string) []askedRow {
	var page struct{ Records []askedRow }
	if _, err := e.panel(ctx, "GET", "/questions", nil, &page); err != nil {
		return nil
	}
	var out []askedRow
	for _, rec := range page.Records {
		if rec.Option == "" && sameJourneyProgram(rec.About, program) {
			out = append(out, rec)
		}
	}
	return out
}

func sameJourneyProgram(a, b string) bool {
	return identity.SameSubjectProgram(a, b)
}

// pause lets the journey inspect a pending occurrence before the fixture person answers it.
func (a *answerer) pause() { a.stop() }

// resume lets the person answer again after pause.
func (a *answerer) resume() {
	select {
	case <-a.done:
	default:
		return // running
	}
	a.done = make(chan struct{})
	a.wg.Add(1)
	go a.run()
}
