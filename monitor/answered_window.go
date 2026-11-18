package main

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/openabstractions/abstraction-asks/go/catalogue"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// askAnsweredHold is how long the answered state stays open while the
// pointer is away from it and the person is not using its keyboard.
const askAnsweredHold = 8 * time.Second

// answeredView is the answered state of an open question window: a
// statement naming the agent, the app and the answer, one body line, the
// question's details with the answerer added, and whether Undo is offered.
type answeredView struct {
	Heading string
	Body    string
	Details string
	Undo    bool
	// Question is the occurrence the view answers; Undo acts on it alone.
	Question string
	// UndoRun takes the agent's Allow back once the person's own click
	// chose Undo. Its one sentence is empty when the Undo applied.
	UndoRun func() <-chan string
}

// answeredUndoFailed is the answered window's line when Undo changed nothing.
const answeredUndoFailed = "Couldn't undo. Remove it on the Permissions page."

// answeredDelivery hands one answered view to the window of one occurrence.
// Shown is set by the surface once the window is displayed; an occurrence
// that never reached the screen receives nothing.
type answeredDelivery struct {
	shown atomic.Bool
	views chan answeredView
}

func newAnsweredDelivery() *answeredDelivery {
	return &answeredDelivery{views: make(chan answeredView, 1)}
}

// MarkShown records that the occurrence's window is displayed.
func (d *answeredDelivery) MarkShown() {
	if d != nil {
		d.shown.Store(true)
	}
}

// Views is the channel the surface reads the answered view from.
func (d *answeredDelivery) Views() <-chan answeredView {
	if d == nil {
		return nil
	}
	return d.views
}

// deliver sends view to the window when it is displayed, and reports
// whether it did.
func (d *answeredDelivery) deliver(view answeredView) bool {
	if d == nil || !d.shown.Load() {
		return false
	}
	select {
	case d.views <- view:
		return true
	default:
		return false
	}
}

// answeredStateFor reads the settled record of a shown question and words
// the answered state when an agent (a responder) answered it. Any other
// answerer, a withdrawal or an unreadable record yields false, and the
// window closes silently.
// undoable marks a routine first-use or typed permission question, whose
// lasting Allow by an agent the person can take back with Undo.
func (p *questionPresenter) answeredStateFor(ctx context.Context, record askclient.RecordMetadata, prompt trayQuestionPresentation, undoable bool) (answeredView, bool) {
	if p.operator == nil {
		return answeredView{}, false
	}
	read, cancel := context.WithTimeout(ctx, p.callBudget())
	defer cancel()
	operator, err := p.operator(read)
	if err != nil {
		return answeredView{}, false
	}
	attributed, err := operator.ReadAttributedQuestionContext(read, record.ID)
	if err != nil {
		return answeredView{}, false
	}
	view, ok := answeredViewFor(ctx, attributed, prompt)
	if ok && undoable && attributed.Question.Record.Option == "allow" {
		background := context.WithoutCancel(ctx)
		view.Undo = true
		view.UndoRun = func() <-chan string {
			sentence := make(chan string, 1)
			go func() { sentence <- p.undoAgentAnswer(background, view.Question) }()
			return sentence
		}
	}
	return view, ok
}

// undoAgentAnswer takes back the agent's lasting Allow of question id after
// the person's Undo click, and returns the window's sentence: empty when
// the Undo applied.
func (p *questionPresenter) undoAgentAnswer(ctx context.Context, id string) string {
	call, cancel := context.WithTimeout(ctx, p.callBudget())
	defer cancel()
	operator, err := answeredQuestionOperator(call)
	if err != nil {
		slog.Warn("Undo of an agent's answer failed", "component", "question answer", "question.id", id, "error", err)
		return answeredUndoFailed
	}
	outcome, _, err := undoAgentAllow(call, operator, assistantRuleOperator(), p.account, id)
	if err != nil || outcome != "applied" {
		slog.Warn("Undo of an agent's answer changed nothing", "component", "question answer", "question.id", id, "outcome", outcome, "error", err)
		return answeredUndoFailed
	}
	slog.Info("the person took back an agent's answer", "component", "question answer", "event", "rights.assistant_undo", "question.id", id)
	return ""
}

func answeredViewFor(ctx context.Context, attributed askclient.AttributedQuestion, prompt trayQuestionPresentation) (answeredView, bool) {
	q := attributed.Question
	if q.AnsweredBy == nil || *q.AnsweredBy != askclient.AnswererResponder || q.Record == nil || q.Record.Option == "" || attributed.Answerer == "" {
		return answeredView{}, false
	}
	return answeredViewTitled(machineProgramTitler(ctx), attributed, prompt)
}

// answeredViewTitled is answeredViewFor with the titles of the apps the
// runtime knows.
func answeredViewTitled(titles *programTitler, attributed askclient.AttributedQuestion, prompt trayQuestionPresentation) (answeredView, bool) {
	q := attributed.Question
	if q.AnsweredBy == nil || *q.AnsweredBy != askclient.AnswererResponder || q.Record == nil || q.Record.Option == "" || attributed.Answerer == "" {
		return answeredView{}, false
	}
	agent := titles.promptName(attributed.Answerer)
	app, act := answeredAppAndAct(prompt)
	label := ""
	for _, choice := range prompt.Choices {
		if choice.Option == q.Record.Option {
			label = choice.Label
		}
	}
	option := q.Record.Option
	if option != "allow" && option != "once" && option != "refuse" {
		act = ""
	} else {
		label = ""
	}
	words, ok := catalogue.AnsweredPresentation(agent, app, act, option, label)
	if !ok {
		return answeredView{}, false
	}
	details := []string{}
	if d := strings.TrimSpace(prompt.Details); d != "" {
		details = append(details, d)
	}
	details = append(details, "Answered by: "+attributed.Answerer)
	if len(details) > 1 {
		details[1] = "\n" + details[1]
	}
	if q.Publisher != "" {
		details = append(details, "Publisher: "+q.Publisher)
	}
	if at, err := time.Parse(time.RFC3339, q.Record.Answered); err == nil {
		details = append(details, "Answered at: "+at.Local().Format("15:04:05"))
	}
	return answeredView{Heading: words.Heading, Body: words.Body, Details: strings.Join(details, "\n"), Question: q.Record.ID}, true
}

// answeredAppAndAct reads the requester's title and the act phrase from the
// question's own heading, "Allow <App> to <act>?".
func answeredAppAndAct(prompt trayQuestionPresentation) (app, act string) {
	heading := prompt.Instruction
	if prompt.Permission != nil && prompt.Permission.Question != "" {
		heading = prompt.Permission.Question
	}
	heading = strings.TrimSuffix(strings.TrimSpace(heading), "?")
	rest, ok := strings.CutPrefix(heading, "Allow ")
	if !ok {
		return "", ""
	}
	app, act, ok = strings.Cut(rest, " to ")
	if !ok {
		return rest, ""
	}
	return app, act
}
