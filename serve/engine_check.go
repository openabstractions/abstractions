package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	irecipes "github.com/openabstractions/abstraction-inference/go/abstraction/inference/recipes"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// engineCheckBudget is the whole check's default bound: the E1 target of
// designs/0.9.0/engine-adoption.md, ten minutes.
const engineCheckBudget = 10 * time.Minute

// engineCheckWhy is the provenance of the rules check writes.
const engineCheckWhy = "engine check"

// engineCheck is one run of the engine profile against the check's own
// isolated runtime.
type engineCheck struct {
	dir string
	// extra are --part ROLE=PATH and --option NAME=VALUE.
	extra       []string
	options     serviceOptions
	diagnostics io.Writer

	w        *waiting
	machine  *client.Machine
	manifest *engine.EngineManifest
	// self is this command's own program: the isolated runtime's program,
	// its operator and the caller of each contract.
	self     string
	account  string
	provider string
	resource string
	profiles []string
	lastCall time.Time

	// scratch holds the runtime's state; release lets go
	// of its lock. runtime is the check's own isolated runtime.
	scratch string
	release func()
	runtime *checkRuntime

	// rootModels, rootProvider and rootWords are a package root's models,
	// the one provider checked and the words each provider is given.
	rootModels   []string
	rootProvider string
	rootWords    []string
	// output is the folder --output names, where the answers of the calls
	// are written; empty writes none.
	output string

	cases map[string]*engineCase
	order []string
}

func newEngineCheck(r engineCheckRequest, diagnostics io.Writer) (*engineCheck, error) {
	abs, err := filepath.Abs(r.dir)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(abs); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("engine package %q is no folder", abs)
	}
	return &engineCheck{dir: abs, extra: r.extra, options: r.options, diagnostics: diagnostics,
		rootModels: r.models, rootProvider: r.provider, rootWords: r.words, output: r.output,
		cases: map[string]*engineCase{}}, nil
}

// add lists a case as not reached; a step that reaches it sets its result.
func (c *engineCheck) add(name string, rules ...string) {
	c.cases[name] = &engineCase{Case: name, Rules: rules, Result: engineIncomplete, Reason: "not reached"}
	c.order = append(c.order, name)
}

func (c *engineCheck) set(name, result, format string, a ...any) {
	if k := c.cases[name]; k != nil {
		k.Result, k.Reason = result, fmt.Sprintf(format, a...)
	}
}

func (c *engineCheck) passed(name string) bool {
	k := c.cases[name]
	return k != nil && k.Result == enginePass
}

// leaveIncomplete gives every case still not reached the reason the run
// stopped short of it.
func (c *engineCheck) leaveIncomplete(why string) {
	for _, name := range c.order {
		if k := c.cases[name]; k.Result == engineIncomplete && k.Reason == "not reached" {
			k.Reason = "not reached: " + why
		}
	}
}

func (c *engineCheck) report() engineCheckOutput {
	out := engineCheckOutput{Package: c.dir, Provider: c.provider, Cases: []engineCase{}}
	if c.manifest != nil {
		out.Engine = c.manifest.Name
	}
	for _, name := range c.order {
		out.Cases = append(out.Cases, *c.cases[name])
	}
	return out
}

// packageProfiles are the router profiles a package's served contracts
// give: chat@3 is chat, speech@1 speech and image@1 image.
func packageProfiles(serves []string) []string {
	var profiles []string
	for _, contract := range serves {
		switch contract {
		case inference.ChatV3Contract:
			profiles = append(profiles, router.ProfileChat)
		case inference.SpeechContract:
			profiles = append(profiles, router.ProfileSpeech)
		case imageContract:
			profiles = append(profiles, router.ProfileImage)
		case inference.EmbedContract:
			profiles = append(profiles, router.ProfileEmbed)
		case inference.VideoContract:
			profiles = append(profiles, router.ProfileVideo)
		}
	}
	return profiles
}

// imageContract is the image wire name a runtime calls a native image
// provider on.
const imageContract = "abstraction.inference/image@1"

// startRuntime makes the scratch folder and starts the check's own isolated
// runtime in it, and binds to that runtime as its program.
func (c *engineCheck) startRuntime() error {
	ctx, done := context.WithTimeout(c.w.ctx, engineCheckRuntimeWait)
	defer done()
	report := func(err error) {
		//unchecked: a diagnostic line; the check goes on
		fmt.Fprintf(c.diagnostics, "engine check: %v\n", err)
	}
	var err error
	if c.scratch, c.release, err = newEngineCheckScratch(ctx, report); err != nil {
		return scratchFault(err)
	}
	if c.runtime, err = startEngineCheckRuntime(ctx, c.self, c.scratch); err != nil {
		if runtime.GOOS == "darwin" {
			return fmt.Errorf("This version of OpenAbstractions can't check engine packages on a Mac.\n%w", err)
		}
		return err
	}
	who, _, err := principal()
	if err != nil {
		return err
	}
	c.machine = client.NewVerified(c.runtime.endpoint, listen.ServerExpectation{Principal: who, Program: c.self})
	return nil
}

// scratchFault is the error of a scratch folder that could not be made. A
// shell inside a packaged app sees that app's private copy of the
// account's folders; the error says where the check runs instead.
func scratchFault(err error) error {
	if layout.ReasonOf(err) == layout.VirtualizedProfile {
		return fmt.Errorf("the scratch folder: %w\n%s", err, engineCheckPackagedShell)
	}
	return fmt.Errorf("the scratch folder: %w", err)
}

// engineCheckPackagedShell is what a person whose shell runs inside a
// packaged app does.
const engineCheckPackagedShell = "Your terminal runs inside a packaged app, such as an app from the Microsoft Store, and engine check cannot make its scratch folder from there. Open Command Prompt or PowerShell from the Start menu and run the same command there."

// permit writes program's rule on action and resource in the check's own
// runtime, with no expiry: the runtime and its state end with the check.
func (c *engineCheck) permit(program, action, resource string) error {
	ctx, done := c.w.call()
	defer done()
	operator, err := c.machine.ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	return writeEngineCheckRule(ctx, operator, rights.Subject{Account: c.account, Program: program}, action, resource)
}

// engineCheckRuleOperator reads and writes one exact rule.
type engineCheckRuleOperator interface {
	ReadRuleContext(ctx context.Context, subject rights.Subject, action, resource string) (rightswire.RuleRead, error)
	SetRuleForContext(ctx context.Context, expected string, rule rights.PolicyRule, ttl time.Duration, why string) (rightswire.PolicyEdit, error)
}

// writeEngineCheckRule writes subject's permit on action and resource with
// no expiry. A permit in force counts as written; a Block stops it.
func writeEngineCheckRule(ctx context.Context, operator engineCheckRuleOperator, subject rights.Subject, action, resource string) error {
	for attempt := 0; ; attempt++ {
		read, err := operator.ReadRuleContext(ctx, subject, action, resource)
		if err != nil {
			return err
		}
		if read.Outcome == rightswire.RuleReadOutcomeFound && read.Record != nil && !engineCheckRuleExpired(read.Record.Expires) {
			if !read.Record.Rule.Permit {
				return fmt.Errorf("%s on %s: %w", action, resource, errEngineCheckBlock)
			}
			return nil
		}
		edit, err := operator.SetRuleForContext(ctx, read.Revision, rights.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}, 0, engineCheckWhy)
		if err != nil {
			return err
		}
		if edit.Outcome == rightswire.PolicyEditOutcomeApplied {
			return nil
		}
		if edit.Outcome != rightswire.PolicyEditOutcomeConflict || attempt+1 >= engineCheckEditAttempts {
			return fmt.Errorf("%s on %s: the rights service answered %s", action, resource, edit.Outcome)
		}
	}
}

// engineCheckEditAttempts bounds the reads and edits of one rule whose
// revision moved under it. Each attempt reads the rule again, so a Block that
// arrived meanwhile stops the check. The check's runtime writes its own records between a read
// and an edit, such as the image pin of an unsigned program on its first
// proven call.
const engineCheckEditAttempts = 3

// engineCheckRuleExpired reports whether a rule's expiry has passed. A rule
// with no expiry, or one the check cannot read, stays in force.
func engineCheckRuleExpired(expires string) bool {
	if expires == "" {
		return false
	}
	at, err := time.Parse(rightspolicy.StampFormat, expires)
	return err == nil && !time.Now().Before(at)
}

// errEngineCheckBlock stops a check whose rule meets a person's Block. The
// check never replaces a Block.
var errEngineCheckBlock = errors.New("a Block on the check's runtime refuses it")

// permitLogRead writes this command's abstraction.logging/history.read on
// program's own records, that one application-log@1 target, in the check's
// own runtime: the selector rule the Panel writes for a person who allows
// it.
func (c *engineCheck) permitLogRead(program string) error {
	ctx, done := c.w.call()
	defer done()
	operator, err := c.machine.ResolveRightsOperatorV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	return writeEngineCheckLogRead(ctx, operator, rights.Subject{Account: c.account, Program: c.self}, logReadSelection(program))
}

// engineCheckSelectorOperator reads and writes one selector rule.
type engineCheckSelectorOperator interface {
	ReadSelectorRuleContext(ctx context.Context, subject rights.Subject, selection rightswire.PermissionSelection) (rightswire.SelectorRuleRead, error)
	SetSelectorRuleContext(ctx context.Context, expected string, rule rightswire.SelectorRule, ttl time.Duration, why string) (rightswire.SelectorEdit, error)
}

// writeEngineCheckLogRead writes subject's permit on selection with no
// expiry. A permit in force counts as written; a Block stops it.
func writeEngineCheckLogRead(ctx context.Context, operator engineCheckSelectorOperator, subject rights.Subject, selection rightswire.PermissionSelection) error {
	for attempt := 0; ; attempt++ {
		read, err := operator.ReadSelectorRuleContext(ctx, subject, selection)
		if err != nil {
			return err
		}
		if read.Outcome == rightswire.RuleReadOutcomeFound && read.Record != nil && !engineCheckRuleExpired(read.Record.Expires) {
			if !read.Record.Rule.Permit {
				return errEngineCheckBlock
			}
			return nil
		}
		edit, err := operator.SetSelectorRuleContext(ctx, read.Revision, rightswire.SelectorRule{Subject: subject, Selection: selection, Permit: true}, 0, engineCheckWhy)
		if err != nil {
			return err
		}
		if edit.Outcome == rightswire.PolicyEditOutcomeApplied {
			return nil
		}
		if edit.Outcome != rightswire.PolicyEditOutcomeConflict || attempt >= engineCheckEditAttempts {
			return fmt.Errorf("the rights service answered %s", edit.Outcome)
		}
	}
}

// logReadSelection selects one program's application log records.
func logReadSelection(program string) rightswire.PermissionSelection {
	target := logwire.EncodeApplicationLogResource(&logwire.ApplicationLogResource{Program: identity.NormalizeSubjectProgram(program)})
	return rightswire.PermissionSelection{
		Permission: rightswire.PermissionKey{Action: logstore.ApplicationLogReadAction, ResourceProfile: logstore.ApplicationLogResourceProfile},
		Selector:   rightswire.ResourceSelector{Kind: rightswire.ResourceSelectorKindOne, Target: target}}
}

// cleanup stops the check's own runtime, which stops modelhostd and the
// engine, and removes the scratch folder with every rule, declaration and
// record the check made. It runs on every exit once the package was
// prepared, an interrupt included.
func (c *engineCheck) cleanup() {
	if c.scratch == "" {
		return
	}
	var problems []error
	if c.runtime != nil {
		problems = append(problems, c.runtime.stop())
	}
	problems = append(problems, removeEngineCheckScratch(c.scratch, 30*time.Second))
	c.release()
	if err := errors.Join(problems...); err != nil {
		//unchecked: a diagnostic line; the report already printed
		fmt.Fprintf(c.diagnostics, "engine check: cleanup: %v (the next engine check removes %s)\n", err, c.scratch)
	}
}

// callContract calls one contract through the runtime's inference service
// over OA IPC, the mediation the HTTP gateway's own calls take.
func (c *engineCheck) callContract(contract string) {
	// The first call starts modelhostd, which installs the build, and then
	// the engine; a large picture model alone takes minutes. The check's own
	// --timeout is the bound.
	ctx := c.w.ctx
	switch contract {
	case inference.ChatV3Contract:
		times := startTimes()
		text, served, err := c.chat(ctx, "Say hello.")
		times.done()
		switch {
		case err != nil:
			c.set(contract, engineFail, "%v", err)
		case served != c.provider:
			c.set(contract, engineFail, "the reply %q was served by %q, not %s", text, served, c.provider)
		default:
			written, err := c.keep(contract, ".txt", []byte(text))
			if err != nil {
				c.set(contract, engineFail, "the runtime's chat@4 answered %q, and --output could not hold it: %v", text, err)
				return
			}
			c.set(contract, enginePass, "the runtime's chat@4 answered %q, served by %s%s%s", text, served, written, times)
		}
	case inference.Contract:
		c.chat1Call(ctx)
	case inference.SpeechContract:
		binding, err := c.machine.ResolveService(ctx, client.InferenceSpeechContract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			c.set(contract, engineIncomplete, "the runtime's speech@1: %v", err)
			return
		}
		times := startTimes()
		spoken, err := irecipes.Speak(ctx, binding.Transport(), irecipes.SpeakInput{Request: iwire.SpeechRequest{Model: c.manifest.Name, Voice: "af_sky",
			Text: "Hello from engine check.", Format: iwire.SpeechFormatWav, Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}}})
		times.done()
		c.lastCall = time.Now()
		var audio []byte
		for _, chunk := range spoken.Chunks {
			audio = append(audio, chunk.Data...)
		}
		switch {
		case err != nil:
			c.set(contract, engineFail, "%v", err)
		case len(audio) == 0:
			c.set(contract, engineFail, "speech completed with no audio")
		default:
			// The runtime completes a native speech call only after it read
			// the delivery's bytes through the provider's content-reader@1
			// and they matched the relayed audio (INF-S7); it answers
			// native:content or native:delivery otherwise.
			written, err := c.keep(contract, mediaExt(spoken.Reply.Delivery.MediaType), audio)
			if err != nil {
				c.set(contract, engineFail, "the runtime's speech@1 answered %d bytes, and --output could not hold them: %v", len(audio), err)
				return
			}
			c.set(contract, enginePass, "the runtime's speech@1 answered %d bytes of %s (%s), which it read through modelhost's content-reader@1%s%s",
				len(audio), spoken.Reply.Delivery.MediaType, spoken.Reply.Delivery.Digest, written, times)
		}
	case imageContract:
		binding, err := c.machine.ResolveService(ctx, client.InferenceImageV2Contract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			c.set(contract, engineIncomplete, "the runtime's image@2: %v", err)
			return
		}
		times := startTimes()
		drawn, err := timedPicture(ctx, iwire.NewImageV2Client(binding.Transport()), iwire.ImageRequestV2{
			Target: iwire.Target{Model: c.manifest.Name},
			Content: iwire.ImageRequestContent{Mode: iwire.ImageModeGenerate, Prompt: "A red apple on a white table.", Size: "256x256", Count: 1,
				Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}}}, times)
		c.lastCall = time.Now()
		switch {
		case err != nil:
			// A refusal or a failed picture names the service's reason
			// (activating:<engine>, engine:loading) in the error.
			c.set(contract, engineFail, "%v", err)
		case len(drawn) != 1 || drawn[0] == nil:
			c.set(contract, engineFail, "image completed with %d results%s", len(drawn), times)
		default:
			// The runtime completes a native image only after it read each
			// delivery through modelhost's content-reader@1, where the
			// relay copied it from the engine's.
			d := drawn[0].Delivery
			body, err := c.readAnswer(ctx, d.Digest, d.Size)
			if err != nil {
				c.set(contract, engineFail, "the runtime's image@2 answered %s, and reading it back failed: %v", d.Digest, err)
				return
			}
			written, err := c.keep(contract, mediaExt(d.MediaType), body)
			if err != nil {
				c.set(contract, engineFail, "the runtime's image@2 answered %s, and --output could not hold it: %v", d.Digest, err)
				return
			}
			c.set(contract, enginePass, "the runtime's image@2 answered %d bytes of %s (%s), copied from the engine's content-reader@1, read back whole%s%s",
				d.Size, d.MediaType, d.Digest, written, times)
		}
	case inference.EmbedContract:
		c.timed(contract, func() { c.embedCall(ctx) })
	case inference.PreloadContract:
		c.timed(contract, func() { c.preloadCall(ctx) })
	case inference.VideoContract:
		c.timed(contract, c.videoCall)
	default:
		c.set(contract, engineIncomplete, "engine check calls chat@3, embed@1, preload@1, speech@1, image@1 and video@1; %s has no call in the profile yet", contract)
	}
}

// readBack reads the delivery digest names from the runtime's content
// store into w, verified against its digest, and compares its length with
// size.
func (c *engineCheck) readBack(ctx context.Context, digest string, size int64, w io.Writer) error {
	store, err := c.machine.ResolveStorage(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return err
	}
	n, err := store.ReadVerified(ctx, digest, w)
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("it holds %d bytes, and the answer said %d", n, size)
	}
	return nil
}

// chat1Call makes one chat@1 turn, as an app that speaks only chat@1 does,
// on the generated chat@1 client.
func (c *engineCheck) chat1Call(ctx context.Context) {
	defer func() { c.lastCall = time.Now() }()
	chat, err := c.machine.ResolveInferenceChat(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		c.set(inference.Contract, engineIncomplete, "the runtime's chat@1: %v", err)
		return
	}
	times := startTimes()
	text, reply, err := chat1Turn(ctx, chat, func(iwire.Part) { times.answered() }, iwire.Request{Model: c.manifest.Name,
		Messages:   []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "Say hello."}}}},
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
	times.done()
	switch {
	case err != nil:
		c.set(inference.Contract, engineFail, "%v", err)
	case reply.Outcome != iwire.ReplyOutcomeCompleted:
		c.set(inference.Contract, engineFail, "chat@1 ended %s: %s", reply.Outcome, reply.Reason)
	case reply.Host != c.provider:
		c.set(inference.Contract, engineFail, "the reply %q was served by %q, not %s", text, reply.Host, c.provider)
	default:
		written, err := c.keep(inference.Contract, ".txt", []byte(text))
		if err != nil {
			c.set(inference.Contract, engineFail, "the runtime's chat@1 answered %q, and --output could not hold it: %v", text, err)
			return
		}
		c.set(inference.Contract, enginePass, "the runtime's chat@1 answered %q, served by %s%s%s", text, reply.Host, written, times)
	}
}

// chat1Turn starts one chat@1 request and reads its pages to the end: the
// answer's text and the end delta's reply. A refusal at Start is a reply
// with that outcome and reason. onPart, when set, sees each part delta as
// it arrives.
func chat1Turn(ctx context.Context, chat *iwire.ChatClient, onPart func(iwire.Part), request iwire.Request) (string, iwire.Reply, error) {
	a, err := chat.WithContext(ctx).Start(request)
	if err != nil {
		return "", iwire.Reply{}, fmt.Errorf("chat@1 Start: %w", err)
	}
	if a.Outcome != iwire.StartOutcomeAccepted {
		outcome, _ := iwire.ParseReplyOutcome(a.Outcome.String())
		return "", iwire.Reply{Outcome: outcome, Reason: a.Reason}, nil
	}
	var text strings.Builder
	for cursor := int64(0); ; {
		page, err := chat.WithContext(ctx).Observe(a.Operation, cursor, 256, 65536, 5000)
		if err != nil {
			return text.String(), iwire.Reply{}, fmt.Errorf("chat@1 Observe: %w", err)
		}
		if page.Outcome != iwire.PageOutcomePage {
			return text.String(), iwire.Reply{}, fmt.Errorf("chat@1 Observe: %s", page.Outcome)
		}
		for _, d := range page.Deltas {
			if d.Kind == iwire.DeltaKindPart && d.Part != nil {
				text.WriteString(d.Part.Text)
				if onPart != nil {
					onPart(*d.Part)
				}
			}
			if d.Kind == iwire.DeltaKindEnd && d.End != nil {
				return text.String(), *d.End, nil
			}
		}
		if page.AtEnd {
			return text.String(), iwire.Reply{}, errors.New("chat@1 Observe: the operation ended with no reply")
		}
		cursor = page.Next
	}
}

// chat asks one chat@4 question of the package's model through the runtime
// with the short call Answer and returns the answer's text and the provider
// that served it.
func (c *engineCheck) chat(ctx context.Context, prompt string) (string, string, error) {
	defer func() { c.lastCall = time.Now() }()
	binding, err := c.machine.ResolveService(ctx, client.InferenceChatV4Contract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "", "", fmt.Errorf("the runtime's chat@4: %w", err)
	}
	request, err := c.chatRequest(ctx, iwire.NewChatV4Client(binding.Transport()), prompt)
	if err != nil {
		return "", "", err
	}
	answer, err := irecipes.Answer(ctx, binding.Transport(), irecipes.AnswerInput{Request: request})
	if err != nil {
		return "", "", err
	}
	var text strings.Builder
	for _, part := range answer.Parts {
		if part != nil && part.Kind == iwire.ChatPartKindText {
			text.WriteString(part.Text)
		}
	}
	served := ""
	if answer.Result != nil && answer.Result.ServedBy != nil {
		served = answer.Result.ServedBy.Server
	}
	return text.String(), served, nil
}

// chatStart starts one chat@4 request for prompt through the runtime.
func (c *engineCheck) chatStart(ctx context.Context, prompt string) (*iwire.ChatV4Client, iwire.ChatAdmission, error) {
	chat, err := c.machine.ResolveInferenceChatV4(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, iwire.ChatAdmission{}, fmt.Errorf("the runtime's chat@4: %w", err)
	}
	request, err := c.chatRequest(ctx, chat, prompt)
	if err != nil {
		return nil, iwire.ChatAdmission{}, err
	}
	admission, err := chat.WithContext(ctx).Start(request)
	if err != nil {
		return nil, iwire.ChatAdmission{}, fmt.Errorf("chat@4 Start: %w", err)
	}
	if admission.Outcome != iwire.ChatStartOutcomeAccepted {
		return nil, iwire.ChatAdmission{}, fmt.Errorf("chat@4 Start: %s %s", admission.Outcome, admission.Reason)
	}
	return chat, admission, nil
}

// chatRequest is one chat@4 request for prompt to the package's model, keyed
// in the runtime's current history epoch.
func (c *engineCheck) chatRequest(ctx context.Context, chat *iwire.ChatV4Client, prompt string) (iwire.RequestV4, error) {
	window, err := chat.WithContext(ctx).GetHistoryWindow()
	if err != nil {
		return iwire.RequestV4{}, fmt.Errorf("chat@4 GetHistoryWindow: %w", err)
	}
	if window.Outcome != iwire.ChatHistoryOutcomeAvailable || window.Window == nil {
		return iwire.RequestV4{}, fmt.Errorf("chat@4 GetHistoryWindow: %s", window.Outcome)
	}
	var key [12]byte
	//unchecked: crypto/rand.Read never fails on supported platforms
	_, _ = rand.Read(key[:])
	return iwire.RequestV4{
		Identity: jobwire.RequestIdentity{Key: "engine-check-" + hex.EncodeToString(key[:]), HistoryEpoch: window.Window.HistoryEpoch},
		Target:   iwire.ChatTarget{Model: c.manifest.Name},
		Content: iwire.ChatContentV4{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser,
			Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: prompt}}}},
			Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeLocalOnly}},
	}, nil
}

// chatPieces sets case to how many text pieces one chat@4 answer came in
// and over what time: WARN when it was one piece, as an app then shows
// nothing until the whole answer is there.
func (c *engineCheck) chatPieces(ctx context.Context, name string) {
	defer func() { c.lastCall = time.Now() }()
	chat, admission, err := c.chatStart(ctx, "Say hello.")
	if err != nil {
		c.set(name, engineFail, "%v", err)
		return
	}
	pieces, began := 0, time.Now()
	var first, last time.Time
	for cursor := int64(0); ; {
		page, err := chat.WithContext(ctx).Observe(admission.Request, cursor, 64, 65536, observeWaitMS(ctx))
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			c.set(name, engineFail, "chat@4 Observe: %v %s", err, page.Outcome)
			return
		}
		for _, ev := range page.Events {
			if ev.Part != nil && ev.Part.Kind == iwire.ChatPartKindText {
				if pieces == 0 {
					first = time.Now()
				}
				pieces, last = pieces+1, time.Now()
			}
			if ev.End != nil {
				switch {
				case ev.End.Outcome != iwire.ChatResultOutcomeCompleted:
					c.set(name, engineFail, "chat@4 ended %s: %s", ev.End.Outcome, ev.End.Cause)
				case pieces <= 1:
					c.set(name, engineWarn, "the answer came in %d piece after %s; an app shows nothing until the whole answer is there. Add each piece as your model produces it.", pieces, last.Sub(began).Round(time.Millisecond))
				default:
					c.set(name, enginePass, "the answer came in %d pieces, the first after %s and the last %s later", pieces, first.Sub(began).Round(time.Millisecond), last.Sub(first).Round(time.Millisecond))
				}
				return
			}
		}
		cursor = page.Next
	}
}

// chatCancel cancels a chat@4 answer after its first piece. PASS when the
// request then ends cancelled within the check's time, FAIL when the engine
// runs on to its end.
func (c *engineCheck) chatCancel(ctx context.Context, name string) {
	defer func() { c.lastCall = time.Now() }()
	chat, admission, err := c.chatStart(ctx, "Say hello.")
	if err != nil {
		c.set(name, engineFail, "%v", err)
		return
	}
	cancelled := false
	var asked time.Time
	for cursor := int64(0); ; {
		page, err := chat.WithContext(ctx).Observe(admission.Request, cursor, 64, 65536, observeWaitMS(ctx))
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			c.set(name, engineFail, "chat@4 Observe: %v %s", err, page.Outcome)
			return
		}
		for _, ev := range page.Events {
			if ev.End != nil {
				switch {
				case !cancelled:
					c.set(name, engineFail, "the answer ended %s before the check could cancel it: produce it in pieces over time so an app can stop it", ev.End.Outcome)
				case ev.End.Outcome == iwire.ChatResultOutcomeCancelled:
					c.set(name, enginePass, "the request ended cancelled %s after Cancel", time.Since(asked).Round(time.Millisecond))
				default:
					c.set(name, engineFail, "after Cancel the engine ran on and ended %s: stop the request's work in cancel and end it cancelled", ev.End.Outcome)
				}
				return
			}
			if ev.Part != nil && !cancelled {
				cancelled, asked = true, time.Now()
				if _, err := chat.WithContext(ctx).Cancel(admission.Request); err != nil {
					c.set(name, engineFail, "chat@4 Cancel: %v", err)
					return
				}
			}
		}
		cursor = page.Next
	}
}

// observeWaitMS is one Observe wait within ctx's time, at most the 30 s
// chat@4 allows.
func observeWaitMS(ctx context.Context) int64 {
	wait := int64(30000)
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, max(int64(time.Until(deadline)/time.Millisecond), 0))
	}
	return wait
}

// boolOrder is 1 for true and 0 for false.
func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}
