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
)

// J-ANSWERER checks that the journey-started Agent Plug connector lists no
// tool that answers for the person. Codex's routine picture question still
// reaches the person through the isolated Panel.
func init() { register(80, "J-ANSWERER", runAnswerer) }

const (
	answererBase = plugBase
	askerBase    = "oa-codex-integration"
)

// pictureToolName is the gateway's picture tool (mcp-gateway/gateway/image.go).
const pictureToolName = "oa_image_generate"

// retiredAnsweringTools answered for the person before action approvals;
// no connector lists or serves them.
var retiredAnsweringTools = []string{"oa_asks_request_answering", "oa_asks_answer", "oa_asks_answer_choice", "oa_asks_list_answerable", "oa_asks_list_choices"}

// checkConnectorAsksRefusal checks the catalogue and each call on a
// question that is pending with the person in this isolated journey.
func checkConnectorAsksRefusal(ctx context.Context, s *session, r *result, id string) {
	for _, name := range retiredAnsweringTools {
		if r.check(name+" unlisted", s.tools[name] == nil, "tools: %s", toolNames(s.tools)) {
			checkConnectorAnswerRefusal(ctx, s, r, name, map[string]any{"id": id, "option": "allow", "limit": 32}, name+" answers nothing")
		}
	}
}

// checkConnectorAnswerRefusal checks that a call to a retired tool fails
// and returns nothing.
func checkConnectorAnswerRefusal(ctx context.Context, s *session, r *result, name string, args map[string]any, label string) {
	res, text, out, err := s.call(ctx, name, args)
	r.check(label, (err != nil || res != nil && res.IsError) && len(out) == 0,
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
	ans, err := e.enrollAgent(ctx, answererBase, "Agent Plug")
	if !r.check("Agent Plug's connection kept", err == nil, "%v", err) {
		return
	}
	asker, err := e.enrollAgent(ctx, askerBase, "Codex")
	if !r.check("Codex's connection kept", err == nil, "%v", err) {
		return
	}
	sa, err := e.connectChat(ctx, ans)
	if !r.check("journey Agent Plug connector connected", err == nil, "%v", err) {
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

// panelQuestionRead is the pause between two reads of the Panel's Questions
// page: the page has no change feed, and a person sees a new question within
// this time.
const panelQuestionRead = 250 * time.Millisecond

// waitPanelQuestion waits for an unanswered question on the Panel's
// Questions page that match accepts, until limit or ctx ends.
func waitPanelQuestion(ctx context.Context, e *env, match func(askedRow) bool, limit time.Duration) askedRow {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for ; ctx.Err() == nil; waitOrDone(ctx, panelQuestionRead) {
		var page struct{ Records []askedRow }
		if _, err := e.panel(ctx, "GET", "/questions", nil, &page); err != nil {
			continue
		}
		for _, q := range page.Records {
			if q.Option == "" && match(q) {
				e.logf("question for the person: %s %s %q", q.Key, q.About, clip(q.Text, 200))
				return q
			}
		}
	}
	return askedRow{}
}

// waitOrDone pauses for d or until ctx ends.
func waitOrDone(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
