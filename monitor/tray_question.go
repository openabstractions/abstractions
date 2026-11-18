package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-asks/go/catalogue"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/remote"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// trayAnswerBudget bounds one read the presenter makes to show a question.
// The person's answer and its save run without it.
const trayAnswerBudget = 5 * time.Second

type trayQuestionChoice struct {
	Label  string `json:"label"`
	Option string `json:"option"`
}

// trayQuestionPresentation is the native prompt's text. Instruction and
// Content are visible. Typed permissions keep technical identities in Details;
// reserved pairing keeps its human agreement in Content and exact original in Details.
type trayQuestionPresentation struct {
	presentation nativeQuestionFamily
	panelOnly    bool
	Title        string
	Instruction  string
	Content      string
	Details      string
	Footer       string
	// Warning is a trusted permission disclosure. The Mac launcher selects the
	// native caution style when it is present; Content retains the whole text.
	Warning string `json:",omitempty"`
	// PermissionContent selects the bounded AppKit permission body. Warning and
	// answer effects stay visible beside it. Empty keeps the legacy frame shape.
	PermissionContent string `json:",omitempty"`
	Choices           []trayQuestionChoice
	// Default is the option Enter selects: the refusing one, or none.
	Default string
	// Dismiss is the option Escape and the close box answer when one of the
	// choices already declines; the Windows dialog then draws no separate
	// Cancel (win.QuestionPrompt.Dismiss).
	Dismiss string `json:"-"`
	// Permission carries consent display content after Asks selects its family.
	// Its presence supplies neither the family nor authority.
	Permission *trayPermissionPresentation `json:"-"`
	// CredentialForm is owned by this native presenter process. It is never
	// serialized across the Asks or native bridge boundary.
	CredentialForm *providerKeyForm `json:"-"`
	// AppChoice is set by the typed ordinary-record projection. Application
	// titles and option words never choose native permission presentation.
	AppChoice bool `json:",omitempty"`
	// PermissionPrompt and IconProgram are derived by the Mac bridge from the
	// validated Asks family: the launcher plays the alert sound for consent
	// and shows IconProgram's app bundle icon (permissionIconProgram's choice;
	// empty keeps OA's own icon).
	PermissionPrompt bool   `json:",omitempty"`
	IconProgram      string `json:",omitempty"`
	// PairingPrompt only names the unanswered dismissal separately from the
	// pairing refusal. It carries no permission or answer authority.
	PairingPrompt bool `json:",omitempty"`
	// Level is the prompt's header level, chosen by promptLevelFor alone.
	// Both native renderers color by it and decide nothing from the text.
	Level promptLevel `json:",omitempty"`
}

// promptLevel is a native prompt's header level, after the Windows UAC
// banners: blue for OpenAbstractions' own Panel or report, gray for a verified
// publisher's ordinary request, yellow for an unverified requester and orange
// for a high-risk request whatever its publisher. It is presentation only: it
// changes no tier, eligibility or authority.
type promptLevel string

const (
	promptLevelBlue   promptLevel = "blue"
	promptLevelGray   promptLevel = "gray"
	promptLevelYellow promptLevel = "yellow"
	promptLevelOrange promptLevel = "orange"
)

// trayNotNow is the Dismiss value of a question whose Escape and close box
// decide nothing. It is no record option; the presenter reads it as a close
// and the question stays pending.
const trayNotNow = "not_now"

// promptEvidence is everything promptLevelFor reads. Each field comes from the
// service's record of the request; none comes from question text, option
// words or an app's labels.
type promptEvidence struct {
	// OpenAbstractions is set for a prompt OpenAbstractions words on its own
	// behalf with no requesting app, such as the outcome of an answer.
	OpenAbstractions bool
	// Program is the service-bound program the prompt concerns: the subject
	// whose permission changes, or the asker of a question. Empty when the
	// service recorded none.
	Program string
	// Publisher is the publisher recorded at admission (ASK-A6).
	Publisher trayPublisher
	// Tier is the highest first-use tier among the permissions the answer
	// changes (promptTier); empty for a question that changes none.
	Tier asks.Tier
	// AllItems is set when a permission's selector reaches every item of a
	// collection, such as every saved secret.
	AllItems bool
}

// promptLevelFor is the one choice of a native prompt's header level. The
// first matching row decides:
//
//	orange  administrative tier, every item of a collection, or a script host,
//	        whoever asks
//	blue    a verified publisher, the Panel's own program, or
//	        OpenAbstractions' own words about no program
//	yellow  (amber) everything else: an unverified or unsigned program, as
//	        Windows' UAC banner shows an unknown publisher
//
// The runtime programs (openabstractions, openabstractionsw) are a CLI any
// process or agent can drive, so a request through them is judged like any
// other requester's.
func promptLevelFor(e promptEvidence) promptLevel {
	switch {
	case e.Tier == asks.TierAdministrative || e.AllItems || asks.ScriptHostSubject(rwire.Subject{Program: e.Program}, e.Publisher.asksPublisher()):
		return promptLevelOrange
	case e.Publisher.Trusted || oaPanelProgram(e.Program) || (e.OpenAbstractions && e.Program == ""):
		return promptLevelBlue
	}
	return promptLevelYellow
}

// reportPromptLevel is the level of the report OpenAbstractions shows after
// an answer: its own words.
func reportPromptLevel() promptLevel {
	return promptLevelFor(promptEvidence{OpenAbstractions: true})
}

// oaPresenterFile reports whether program is the Asks presenter's file name.
// The presenter raises the sign-in duties' questions as OA's own asker.
func oaPresenterFile(program string) bool {
	return strings.EqualFold(strings.TrimSuffix(filepath.Base(program), filepath.Ext(program)), presenterFileStem)
}

// oaPanelProgram reports whether program is the Panel's own program, by the
// program-title rule's list (program_titles.go). The runtime programs on that
// list are excluded: others can drive them.
func oaPanelProgram(program string) bool {
	if program == "" {
		return false
	}
	for _, own := range ownProgramTitles() {
		if (own.title == oaPanelTitle || oaPresenterFile(own.program)) && product.SameProgram(own.program, program) {
			return true
		}
	}
	return false
}

// promptTierFacts stands in for the runtime's locality and registry facts,
// which the Panel does not hold: a tier row that needs them reads as its
// routine alternative. A hosted model therefore takes its publisher's level;
// the runtime's answerer check keeps the exact tier (ASK-R6).
var promptTierFacts = grants.TierFacts{
	LocalServer:    func(string) bool { return true },
	ListedRegistry: func(string) bool { return true },
}

// promptTier is the first-use tier the prompt's level reads, from the one
// tier table (grants.FirstUseTier).
func promptTier(action, resource string) asks.Tier {
	return grants.FirstUseTier(action, resource, promptTierFacts)
}

// higherTier is the stricter of two tiers; empty is below routine.
func higherTier(a, b asks.Tier) asks.Tier {
	rank := map[asks.Tier]int{asks.TierRoutine: 1, asks.TierSensitive: 2, asks.TierAdministrative: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// asksPublisher is the publisher in the asks package's form.
func (pub trayPublisher) asksPublisher() asks.Publisher {
	return asks.Publisher{Subject: pub.Subject, Trusted: pub.Trusted, Description: pub.Description, OriginalName: pub.OriginalName}
}

type trayPermissionPresentation struct {
	Instruction string
	Content     string
	Details     string
	Footer      string
	// Warning is explicit Windows-only visible warning text. Nil keeps the
	// composed legacy footer; empty omits its fixed dismissal instruction.
	Warning *string
	// Separate plain-text blocks for Windows 11. The native
	// renderer never extracts identity or permission scope from application prose.
	Question  string
	Requester string
	Publisher string
	Scope     string
	Effects   string
	// RequesterProgram is permissionIconProgram's choice, solely for the icon;
	// empty shows the generic application icon. The header color is the
	// prompt's Level.
	RequesterProgram string
}

// trayPublisher is the requester's publisher the runtime recorded when it
// admitted the question (ASK-A6), set only for a trusted signature. Trusted
// with an empty Subject is a verified signature whose signer name was not
// recorded (one too long, or carrying a control or format character).
// Description and OriginalName are the program's signed version resource.
type trayPublisher struct {
	Subject      string
	Trusted      bool
	Description  string
	OriginalName string
	// Names titles the program (program_titles.go); nil knows only
	// OpenAbstractions' own programs.
	Names *programTitler
	// Prompt is the native prompt's order (forPrompt): a verified signed
	// description first, the title only for an unsigned program.
	Prompt bool
}

// withNames is the publisher with the request's or prompt's titler.
func (pub trayPublisher) withNames(names *programTitler) trayPublisher {
	pub.Names = names
	return pub
}

// forPrompt is the publisher for the native prompt and its notification,
// which name a program by its verified signed description first.
func (pub trayPublisher) forPrompt(names *programTitler) trayPublisher {
	pub.Names, pub.Prompt = names, true
	return pub
}

// trayQuestionViewForPermission words one pending record for the native prompt. The
// application is named by its signed description when one was recorded, by
// its file name otherwise, and by the publisher the runtime recorded when it
// admitted the question (ASK-A6). A script host adds the one sentence asks
// gives for it (ASK-A8). The action and resource are in plain words; the
// program's path and the exact values the service recorded stay in the
// details.
func trayQuestionViewForPermission(record askclient.RecordMetadata, publisher trayPublisher, permission *askclient.PermissionRequest) trayQuestionPresentation {
	return trayQuestionViewForAsker(record, publisher, permission, "")
}

// selfRegisteredWords reads the runtime's pending PROGRAM Keep question
// (asks SelfRegisteredKey, ASK-R11): the program its registration
// bound in retained catalogue slots, and the sentence a person reads, which
// names the app by its title and the program by its file stem. ok is false
// for any other record and for one that names an asker program, which only an application's own question
// does; such a record keeps the generic wording.
func selfRegisteredWords(record askclient.RecordMetadata, askerProgram string, content *asksapi.CatalogueContent) (program, sentence string, ok bool) {
	program, title, ok := selfRegisteredTarget(record.Key, record.About, askerProgram, content)
	if !ok {
		return "", "", false
	}
	if words, ok := selfRegisteredRuledWords(record, title, content); ok {
		return program, words.Heading, true
	}
	return program, "Let " + title + " work with OpenAbstractions?", true
}

// selfRegisteredRuledWords are the catalogue's words for a self-registration
// question whose retained slots render exactly its recorded text. A record
// asked before the question listed requests renders differently and keeps
// its old words. title replaces the slot's title as the person reads it.
func selfRegisteredRuledWords(record askclient.RecordMetadata, title string, content *asksapi.CatalogueContent) (asks.QuestionView, bool) {
	if content == nil || !asks.IsSelfRegistered(record.Key) {
		return asks.QuestionView{}, false
	}
	question, ok := asks.Find(record.Key)
	if !ok {
		return asks.QuestionView{}, false
	}
	if text, err := question.Render(asks.Ask{Key: record.Key, Slots: content.Slots}); err != nil || text != record.Text {
		return asks.QuestionView{}, false
	}
	slots := maps.Clone(content.Slots)
	slots["title"] = title
	return asks.QuestionPresentation(record.Key, "OpenAbstractions", slots)
}

func selfRegisteredTarget(key, about, askerProgram string, content *asksapi.CatalogueContent) (program, title string, ok bool) {
	if askerProgram != "" || !asks.IsSelfRegistered(key) || content == nil {
		return "", "", false
	}
	program, title = content.Slots["program"], content.Slots["title"]
	_, titled := content.Slots["title"]
	// An empty title, or one that is the program's path, reads as the
	// program's file name without its extension.
	if title == "" || title == program || strings.ContainsAny(title, `\/`) {
		title = programStem(program)
	}
	return program, title, program != "" && program == about && titled
}

// connectAbout is the app a connect question is about: the program its
// record names and the title its retained slots give that program. The
// runtime or one of OA's own programs asks the question, and its window
// names the app. A file name that could be taken for another app shows with
// its extension and "(not registered)".
func connectAbout(record askclient.RecordMetadata, content *askclient.CatalogueContent, askerProgram string) (program, title string, ok bool) {
	if record.Key != asks.ConnectKey || record.About == "" || askerProgram != "" && !(*programTitler)(nil).oaOwnProgram(askerProgram) {
		return "", "", false
	}
	if content != nil && content.Slots["program"] == record.About {
		title = content.Slots["title"]
	}
	if title == "" || strings.ContainsAny(title, `\/`) {
		title = programStem(record.About)
		var agents []string
		for _, e := range integrations.All() {
			agents = append(agents, e.Title)
		}
		if appservice.LookAlikeTitle(title, agents...) {
			title = record.About[strings.LastIndexAny(record.About, `\/`)+1:] + " (not registered)"
		}
	}
	return record.About, title, true
}

// OA's own programs, the agent connectors included, show no Publisher line.
func selfRegisteredPublisherLine(publisher trayPublisher, program string) string {
	if (*programTitler)(nil).oaOwnProgram(program) {
		return ""
	}
	switch {
	case publisher.Trusted && publisher.Subject != "":
		return "Publisher: " + publisher.Subject + " (signature verified at registration)."
	case publisher.Trusted:
		return "Publisher: signature verified at registration; no publisher name was recorded."
	default:
		return "Publisher: not verified. No trusted signature was recorded at registration."
	}
}

// keepRegisteredView words the Keep question about a program that added
// itself. The runtime asks it only after the person acts on that program in
// Apps or presses Connect for it in the Catalog without a matching Connect
// expectation (VISION 2026-10-06, amended 2026-11-10; architect ruling
// 2026-11-11): one plain question naming the app, Allow and Don't allow, and
// the path, the publisher and why an unsigned program needs the person
// behind Show details. Escape and the close box decide nothing: the question
// stays pending.
func keepRegisteredView(record askclient.RecordMetadata, publisher trayPublisher, program, title string, choices []trayQuestionChoice, retained *asksapi.CatalogueContent) trayQuestionPresentation {
	instruction, content := "Let "+title+" work with OpenAbstractions?", ""
	// The app's own sentences, under their label, follow the program's
	// facts; the program's folder is already on the Program line.
	var words []string
	if ruled, ok := selfRegisteredRuledWords(record, title, retained); ok {
		instruction, content = ruled.Heading, ruled.Body
		for _, line := range strings.Split(ruled.Details, "\n") {
			if line != "" && !strings.HasPrefix(line, "Folder: ") {
				words = append(words, line)
			}
		}
	}
	details := []string{"Program: " + program}
	line := ""
	if publisher.Trusted {
		if line = selfRegisteredPublisherLine(publisher, program); line != "" {
			details = append(details, line)
		}
		if publisher.Description != "" {
			details = append(details, "Description: "+publisher.Description)
		}
		if publisher.OriginalName != "" {
			details = append(details, "Original file name: "+publisher.OriginalName)
		}
	} else {
		details = append(details, "This program is unsigned. Allow it only if you installed it yourself.",
			"Windows cannot confirm who made this program: it carries no signature Windows trusts. "+
				"A signature names the publisher and shows the file is unchanged since its release; without one, only the person who installed it can vouch for it.")
	}
	details = append(details, words...)
	if record.Key == asks.ConnectKey {
		// The connect question names who made the app, or says nobody
		// vouched for it, and when it asked, in local time.
		if line == "" && !(*programTitler)(nil).oaOwnProgram(program) {
			details = append(details, "Publisher: Unknown publisher")
		}
		if record.Asked != "" {
			details = append(details, "Asked: "+localAskedTime(record.Asked, time.Now()))
		}
	}
	labelled := make([]trayQuestionChoice, len(choices))
	for i, choice := range choices {
		labelled[i] = choice
		switch choice.Option {
		case "keep":
			labelled[i].Label = "Allow"
		case "remove":
			labelled[i].Label = "Don't allow"
		}
	}
	choices = labelled
	window := popupTitle
	if record.Key == asks.ConnectKey {
		window = publisher.Names.promptWindow(program, title)
	}
	view := consentDisplayView(trayQuestionPresentation{
		presentation: catalogueQuestionFamily(record.Key),
		Title:        window,
		Instruction:  instruction,
		Content:      content,
		Details:      strings.Join(details, "\n"),
		Choices:      choices,
		Default:      trayDefaultChoice(record.Options),
		Dismiss:      trayNotNow,
		Level:        promptLevelFor(promptEvidence{OpenAbstractions: true, Program: program, Publisher: publisher}),
	}, publisher)
	view.Permission.Publisher = line
	return view
}

// unsignedAnswerNotice is the sentence that confirms the person's answer
// about an unsigned program: its Keep question or the review of its changed
// image. ok is false for every other question and answer.
func unsignedAnswerNotice(record askclient.RecordMetadata, publisher trayPublisher, retained *asksapi.CatalogueContent, option string) (string, bool) {
	if retained == nil {
		return "", false
	}
	if _, title, ok := selfRegisteredTarget(record.Key, record.About, "", retained); ok && !publisher.Trusted {
		switch option {
		case "keep":
			return title + " stays in OpenAbstractions.", true
		case "remove":
			return title + " was removed from OpenAbstractions.", true
		}
		return "", false
	}
	if record.Key != asks.ProgramReviewKey {
		return "", false
	}
	title, ok := asks.ProgramReviewUnsigned(retained.Slots)
	if !ok {
		return "", false
	}
	switch option {
	case "keep":
		return title + " will keep working.", true
	case "not_now":
		return title + " lost its earlier permissions.", true
	}
	return "", false
}

// consentDisplayView fills the existing themed consent display content after
// Asks selects consent. It preserves the recorded words and options;
// this private display projection grants no right and records no answer.
func consentDisplayView(view trayQuestionPresentation, publisher trayPublisher) trayQuestionPresentation {
	view.PermissionContent = view.Content
	view.Permission = &trayPermissionPresentation{
		Instruction: view.Instruction, Content: view.Content, Details: view.Details, Footer: view.Footer,
		Question: view.Instruction, Scope: view.Content, Publisher: promptPublisherSummary(publisher),
	}
	// A blue header without a verified publisher is OpenAbstractions asking
	// on its own behalf (promptLevelFor): like Windows' Settings dialogs it
	// shows no publisher line and no program icon.
	if view.Level == promptLevelBlue && !publisher.Trusted {
		view.Permission.Publisher = ""
		view.IconProgram = ""
	}
	if view.Warning != "" {
		warning := view.Warning
		view.Permission.Warning = &warning
	}
	return view
}

// popupTitle is every native popup's window title (architect popup ruling
// 2026-11-10): the heading names the app and the action.
const popupTitle = "OpenAbstractions"

// promptPublisherSummary is the one inline publisher line a popup shows,
// only for a publisher that is not verified. A verified publisher goes to
// the details (promptPublisherDetail).
func promptPublisherSummary(publisher trayPublisher) string {
	if publisher.Trusted {
		return ""
	}
	return "Publisher not verified."
}

// promptPublisherDetail is the publisher line in a popup's details.
func promptPublisherDetail(publisher trayPublisher) string {
	switch {
	case publisher.Trusted && publisher.Subject != "":
		return "Publisher: " + publisher.Subject + " (verified)"
	case publisher.Trusted:
		return "Publisher: verified; no name was recorded"
	default:
		return "Publisher: not verified"
	}
}

// promptScriptHostLine is the one inline line a popup shows for a shared
// interpreter that runs an unverified script; the interpreter's own words
// (scriptHostSentence) go to the details.
const promptScriptHostLine = "It runs scripts that aren't verified."

// promptCloseDetail is the details' one statement of what closing means.
const promptCloseDetail = "Closing this window means Not now."

// trayQuestionViewForAsker is trayQuestionViewForPermission with the bound
// program that asked (asks ASK-A2, ASK-O11), empty when the service recorded
// none. The prompt names the asker by the display name derived from that
// program, and its details carry the program, so two programs with one file
// name read apart.
func trayQuestionViewForAsker(record askclient.RecordMetadata, publisher trayPublisher, permission *askclient.PermissionRequest, askerProgram string) trayQuestionPresentation {
	return trayQuestionViewForContent(record, publisher, permission, askerProgram, nil)
}

// trayQuestionViewForContent adds the service's retained display slots. The
// current typed permission remains the separate permission argument.
func trayQuestionViewForContent(record askclient.RecordMetadata, publisher trayPublisher, permission *askclient.PermissionRequest, askerProgram string, retained *asksapi.CatalogueContent) trayQuestionPresentation {
	choices := questionChoices(record.Options)
	if view, handled := retainedCatalogueQuestionView(record, publisher, retained); handled {
		return view
	}
	details := []string{}
	if permission == nil {
		if program, title, ok := selfRegisteredTarget(record.Key, record.About, askerProgram, retained); ok {
			return keepRegisteredView(record, publisher, program, title, choices, retained)
		}
		if record.Key == asks.AgentUpdateKey {
			if view, ok := agentUpdateQuestionView(record, publisher, choices, time.Now()); ok {
				return consentDisplayView(view, publisher)
			}
		}
		asker := record.Asker
		if askerProgram != "" {
			asker = asks.AskerDisplay(askerProgram)
		}
		name := questionAskerName(publisher, askerProgram, asker)
		// The heading is the asker's catalogue question; a question whose
		// catalogue entry has popup words reads them from its retained slots
		// (architect popup ruling 2026-11-10, rows 1, 7 and 24 to 26).
		heading, content := record.Text, ""
		if record.Key == asks.TypedPermissionKey {
			heading = asks.TypedPermissionTitle
		}
		// The catalogue text opens with the asker's recorded file name; the
		// heading names it as the person knows it.
		if rest, ok := strings.CutPrefix(record.Text, record.Asker+" "); ok && record.Asker != "" && name != "" {
			heading = name + " " + rest
		}
		if record.Key == asks.AgentEnrollmentKey {
			heading = enrollmentWords(heading)
		}
		worded := false
		// A self-registration question reaches here only when its asker or
		// its retained program does not prove the runtime asked it about
		// that program; it keeps its recorded text.
		if retained != nil && name != "" && !asks.IsSelfRegistered(record.Key) {
			if words, ok := asks.QuestionPresentation(record.Key, name, retained.Slots); ok {
				heading, content, worded = words.Heading, words.Body, true
				if words.Details != "" {
					details = append(details, strings.Split(words.Details, "\n")...)
				}
			}
		}
		if _, known := asks.Find(record.Key); known && !worded && record.Key != asks.PairingKey {
			// A catalogue question read without its retained slots keeps its
			// request code and expiry in Details (architect ruling 2026-11-22,
			// popup-style-and-asks).
			line, request, cut := cutRequestSentence(heading)
			// Its statement line reads as a question naming the app and
			// the act; the statement's facts move to Details.
			if question, body, moved, ok := slotlessQuestionLine(record.Key, name, line); ok {
				line, content = question, body
				if moved != "" {
					details = append(details, moved)
				}
			}
			heading = line
			if cut {
				details = append(details, request)
			}
		}
		if asker != "" {
			details = append(details, "Requesting application: "+asker)
		}
		if askerProgram != "" {
			details = append(details, "Program: "+askerProgram)
		}
		if publisher.Trusted {
			details = append(details, promptPublisherDetail(publisher))
		}
		if record.Asked != "" {
			details = append(details, "Asked: "+record.Asked)
		}
		details = append(details, "Question: "+record.ID)
		choices, notNow := projectCataloguePopupChoices(record.Key, record.Options, choices)
		title := publisher.Names.promptWindow(askerProgram, "")
		if program, app, ok := connectAbout(record, retained, askerProgram); ok {
			title = publisher.Names.promptWindow(program, app)
		}
		view := trayQuestionPresentation{
			presentation: catalogueQuestionFamily(record.Key),
			Title:        title,
			Instruction:  heading,
			Content:      content,
			Details:      strings.Join(distinctDetailLines(details), "\n"),
			Choices:      choices,
			Default:      notNow,
			// Escape and the close box mean Not now; no Cancel duplicates it.
			Dismiss: notNow,
			Level:   promptLevelFor(promptEvidence{Program: askerProgram, Publisher: publisher}),
		}
		if record.Key == asks.RightsChangeKey && view.Level == promptLevelBlue {
			// The program that started the command line is evidence of who
			// ran it and never authority: its question is at most yellow,
			// whatever its publisher.
			view.Level = promptLevelYellow
		}
		if record.Key == asks.PairingKey {
			// Runtime-only occurrence; exact directional wording is supplied
			// by the frozen agreement under the owner's approved copy.
			view.Instruction = "Pair these PCs?"
			view.Content = ""
			view.Default = "refuse"
			view.Dismiss = "" // closing a pairing leaves it unanswered
			for i := range view.Choices {
				if label, ok := pairingChoiceLabels[view.Choices[i].Option]; ok {
					view.Choices[i].Label = label
				}
			}
			// This runtime-only key already binds the exact frozen text and
			// occurrence. Reuse native consent appearance without constructing
			// a typed Rights request or deriving facts from question prose.
			// Architect ruling 2026-11-22 (popup-style-and-asks): the
			// question keeps one line naming the other computer, and both
			// allows lists, the keys and the sources sit in Details. The
			// check code is the comparison the person makes against the
			// other computer and stays on the body (coordinator reading of
			// that ruling, 2026-11-23). A shape this build does not
			// recognize stays wholly visible.
			body, rest, technical, canonical := pairingDisplayText(record.Text)
			view.Content = body
			binding := pairingBindingName(technical)
			check, allows, checked := pairingCheck(body)
			if canonical && binding != "" && checked {
				view.Instruction = "Pair this PC with " + binding + "?"
				view.Content = "Check that " + binding + " shows " + check + "."
				view.Details = allows + "\n\n" + rest + "\n\n" + technical + "\n\n" + view.Details
			} else if canonical {
				view.Details += "\n\n" + rest + "\n\n" + technical
			}
			view.Details += "\n\nEach PC approves separately. A lost reply can leave the outcome uncertain. Cancel refuses this pairing attempt. Closing this question leaves it unanswered."
			view.Details += "\n\nFull pairing agreement:\n" + record.Text
			view.PermissionContent = view.Content
			empty := ""
			view.Permission = &trayPermissionPresentation{
				Instruction: view.Instruction, Content: view.Content,
				Details: view.Details, Warning: &empty,
				Question: view.Instruction, Scope: view.Content,
			}
		}
		if view.presentation == nativeQuestionConsent {
			view = consentDisplayView(view, publisher)
			// The file store question comes from the app whose key it keeps:
			// that app is the window's title, requester and icon.
			if record.Key == asks.CredentialsFileStoreKey && name != "" {
				view.Title = name
				view.Permission.Requester = name
				view.Permission.RequesterProgram = permissionIconProgram(askerProgram, "", publisher)
			}
		}
		return view
	}
	primary := permission.Targets[0]
	program, action, resource := primary.Program, primary.Action, primary.Resource
	// A paired PC's send permit and its permit to wake existing
	// conversations both name that computer (VISION 2026-10-31).
	remoteMessage := remote.ValidSubjectProgram(program) && (action == grants.ApplicationMessageAction || action == grants.ApplicationMessageStartAction)
	// Registered names stay available for the receiver's display name even
	// when a paired sender's publisher is withheld.
	names := publisher.Names
	if remoteMessage {
		publisher = trayPublisher{Names: names}
	}

	// Architect popup ruling 2026-11-10, row 2: the heading is one plain
	// question, the body only the inline publisher and script-host lines,
	// and everything else sits behind Show details.
	name := programDisplayName(publisher, program)
	// A question about a box names the app and the folder it works in, as
	// the runtime pinned them when it admitted the question (ASK-B1).
	var box asks.BoxDisplay
	boxed := false
	if retained != nil {
		box, boxed = asks.BoxDisplayOf(retained.Slots)
		boxed = boxed && box.AppSubject() == program
	}
	if boxed {
		name = box.App
	}
	// A browser extension's question names the extension beside its
	// browser, as the runtime pinned them when it admitted the question:
	// "Page Assist in Chrome" (inference ruling 39). The question's target
	// is the browser program.
	var extension asks.ExtensionDisplay
	extended := false
	if retained != nil && !boxed && !remoteMessage {
		extension, extended = asks.ExtensionDisplayOf(retained.Slots)
	}
	if extended {
		name = extension.Name()
	}
	remoteDisplay := ""
	if remoteMessage {
		name = "Paired PC"
		remoteDisplay = "Paired PC (display unavailable)."
		if record.Asker != "" && len(record.Asker) <= 1024 {
			remoteDisplay = strings.Map(func(r rune) rune {
				if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					return -1
				}
				return r
			}, record.Asker)
		}
	}
	question := "Allow " + name + " to " + firstUseHeadingPhrase(names, action, resource) + "?"
	// The enrollment names the app that answers: a connector's launcher
	// (RULING-2026-11-28-asks-answering-over-mcp).
	pairDetail := ""
	if action == asks.AnswerAction {
		question = enrollmentHeading(name)
		if application, pair := rights.MetaPairApplication(resource); pair {
			asking := application
			if title, ok := names.applicationTitle(application); ok {
				asking = title
			}
			question = actionApprovalHeading(name, asking)
			pairDetail = grants.ActionApprovalDisclosure(name, asking)
		}
	}
	// OpenAbstractions' own programs, the agent connectors included, carry no
	// Publisher line (architect ruling C, 2026-11-08).
	ownProgram := !remoteMessage && names.oaOwnProgram(program)
	visible := []string{}
	if remoteDisplay != "" {
		visible = append(visible, remoteDisplay)
	}
	if pairDetail != "" {
		visible = append(visible, pairDetail)
	}
	if boxed && box.Working() != "" {
		visible = append(visible, box.Working())
	}
	if extended {
		visible = append(visible, extension.Unverified())
	}
	// A box's body is its one sentence; its publisher stays in the details.
	if line := promptPublisherSummary(publisher); line != "" && !ownProgram && !boxed {
		visible = append(visible, line)
	}
	scriptSentence := scriptHostSentence(publisher, program)
	// A question that lets a script host use the person's models asks the
	// script-host warning (architect ruling 40, 2026-11-24).
	if warning, sentence, ok := scriptHostModelWarning(permission, publisher); ok && !remoteMessage && !boxed {
		question = warning
		visible = append(visible, sentence)
	} else if scriptSentence != "" {
		visible = append(visible, promptScriptHostLine)
	}
	details = append(details, "Request: "+firstUseRequestNamed(names, action, resource)+".", "", "Program: "+program)
	if boxed && box.Workspace != "" {
		details = append(details, "Workspace: "+box.Workspace)
	}
	if extended {
		details = append(details, "Extension: "+extension.Origin)
	}
	if !ownProgram || names.appHelper(program) {
		details = append(details, promptPublisherDetail(publisher))
	}
	if publisher.Trusted && publisher.Description != "" {
		details = append(details, "Description: "+publisher.Description)
	}
	if publisher.Trusted && publisher.OriginalName != "" {
		details = append(details, "Original file name: "+publisher.OriginalName)
	}
	if scriptSentence != "" {
		details = append(details, scriptSentence)
	}
	details = append(details, "Account: "+primary.Account, "Action: "+action, "Resource: "+resource)
	for _, target := range permission.Targets[1:] {
		details = append(details, "", "Also applies to:", "Account: "+target.Account, "Program: "+target.Program,
			"Action: "+target.Action, "Resource: "+target.Resource)
	}
	extras := []string{}
	if _, providerPair := asks.ProviderPermissionName(*permission); providerPair {
		extras = append(extras, "This covers applying the saved credential and using the model server.")
	} else if len(permission.Targets) > 1 {
		extras = append(extras, "This also covers reading this app's content back.")
	}
	if strings.ContainsAny(resource, "*?") {
		extras = append(extras, "Target: "+quoteName(resource)+".")
	}
	if disclosure := grants.FirstUseDisclosure(action, resource); disclosure != "" && pairDetail == "" {
		extras = append(extras, disclosure)
	}
	if definitionDetails := grants.FirstUseDefinitionDetails(action, resource); definitionDetails != "" {
		extras = append(extras, definitionDetails)
	}
	if line := publisher.Names.sourceRegistrantLine(questionSource(action, resource)); line != "" {
		extras = append(extras, line)
	}
	// A start permit is bound to its body sentence (serve's
	// messageStartWording): the popup shows that sentence, and its details
	// say the receiver reads any of its conversations (VISION 2026-10-31,
	// 2026-10-23).
	scope := ""
	if display, ok := messageStartDisplay(publisher.Names, action, resource); ok {
		scope = grants.MessageStartBody(display)
		extras = append(extras, grants.MessageStartDetails(display))
	}
	// A question about another app's chat names that chat. Its title is the
	// sending app's text and stays inside quotes, out of the heading.
	// The full-tools question comes from the sending app: it names that app
	// as the one asking and shows its icon.
	sender, senderProgram := "", ""
	if action == grants.ApplicationMessageFullToolsAction {
		sender, senderProgram = fullToolsSender(names, resource, retained)
	}
	if sender != "" {
		question = "Let " + sender + " give " + name + " work?"
		scope = name + " can then read and change files and run commands for " + sender + "'s tasks, also while you are away. You can turn this off in OpenAbstractions."
		if chat, ok := asks.ChatDisplayOf(retained.Slots); ok {
			extras = append(extras, "Tasks from: "+chat.Sender+", "+strings.TrimPrefix(chat.Chat(), "the "))
		}
		visible = slices.DeleteFunc(visible, func(line string) bool { return line == promptPublisherSummary(publisher) })
	}
	if len(extras) > 0 {
		details = append(append(details, ""), extras...)
	}
	if record.Asked != "" {
		details = append(details, "Asked: "+record.Asked)
	}
	scopeLine := "Scope: Applies to this app, this action and this resource."
	if boxed {
		scopeLine = box.FirstUseScope()
	}
	if extended {
		scopeLine = extension.FirstUseScope()
	}
	details = append(details, "Question: "+record.ID, "", scopeLine)
	if remoteMessage {
		details = append(details, "This question concerns this paired PC and this local receiver.")
	}
	never := hasTrayOption(record.Options, "never")
	if hasTrayOption(record.Options, "allow") {
		if remoteMessage {
			details = append(details, "Allow saves ongoing access for the paired PC to this receiver.")
		} else {
			details = append(details, "Allow adds an ongoing permission for this exact application, action and resource.")
		}
	}
	if never {
		details = append(details, "Never allow adds an ongoing block for this exact application, action and resource.")
	}
	if hasTrayOption(record.Options, "refuse") {
		details = append(details, "Not now saves no permission.")
	}
	details = append(details, promptCloseDetail)
	var tier asks.Tier
	for _, target := range permission.Targets {
		tier = higherTier(tier, promptTier(target.Action, target.Resource))
	}
	iconProgram := names.promptIconProgram(askerProgram, program, publisher)
	if remoteMessage {
		iconProgram = ""
	}
	warning := ""
	publisherLines := strings.Join(visible, "\n")
	body := strings.TrimSpace(scope + "\n" + publisherLines)
	detailText := strings.Join(details, "\n")
	notNow := trayDefaultChoice(record.Options)
	// The window names the app that wants something; OpenAbstractions only
	// for its own programs.
	requester, title := name, names.promptWindow(program, name)
	if sender != "" {
		requester, title = sender, sender
		if senderProgram != "" {
			iconProgram = senderProgram
		}
	}
	return trayQuestionPresentation{
		presentation: catalogueQuestionFamily(record.Key),
		Level:        promptLevelFor(promptEvidence{Program: program, Publisher: publisher, Tier: tier}),
		Title:        title,
		Instruction:  question,
		Content:      body,
		Details:      detailText,
		Choices:      choices,
		Default:      notNow,
		// Escape and the close box mean Not now.
		Dismiss: notNow,
		Permission: &trayPermissionPresentation{
			Instruction:      question,
			Content:          body,
			Details:          detailText,
			Warning:          &warning,
			Question:         question,
			Requester:        requester,
			Publisher:        publisherLines,
			Scope:            scope,
			RequesterProgram: iconProgram,
		},
	}
}

// fullToolsSender is the display title of the app whose messages a
// full-tools rule names, and the program whose icon stands for it: the app
// an agent connector belongs to when that app is registered. title is ""
// when the rule names no sender. The title is the sender the runtime
// pinned in the question, as the body names it.
func fullToolsSender(names *programTitler, resource string, retained *asksapi.CatalogueContent) (title, program string) {
	application, _, ok := grants.MessageFullToolsResource(resource)
	if !ok {
		return "", ""
	}
	if retained != nil {
		if chat, ok := asks.ChatDisplayOf(retained.Slots); ok {
			title = chat.Sender
		}
	}
	if title == "" {
		if t, ok := names.applicationTitle(application); ok {
			title = t
		}
	}
	if title == "" {
		title = application
	}
	program = names.applicationProgram(application)
	if app := names.integrationAppProgram(program); app != "" {
		program = app
	}
	return title, program
}

// messageStartDisplay is a start permit's receiver as its question names it:
// the registered display name, else the quoted registered name.
func messageStartDisplay(names *programTitler, action, resource string) (string, bool) {
	if action != grants.ApplicationMessageStartAction {
		return "", false
	}
	application, ok := grants.MessageStartResource(resource)
	if !ok {
		return "", false
	}
	if title, ok := names.applicationTitle(application); ok {
		return title, true
	}
	return quoteName(application), true
}

// firstUseHeadingPhrase is what a first-use heading asks for: the action in
// plain words, and its object only where the object is the person's own
// words for it, so no internal server, host or registry name reaches the
// heading (architect popup ruling 2026-11-10). The complete request stays
// in the details.
// enrollmentHeading is the enrollment question's heading (asks ASK-R10),
// naming the app that will answer.
func enrollmentHeading(name string) string {
	return "Let " + name + " answer everyday questions for you?"
}

// actionApprovalHeading asks whether one app may answer the questions
// another app asks before it acts.
func actionApprovalHeading(answering, asking string) string {
	return "Let " + answering + " answer " + asking + "'s questions?"
}

func firstUseHeadingPhrase(names *programTitler, action, resource string) string {
	verb, object := plainFirstUseNamed(names, action, resource)
	switch action {
	case grants.ApplicationMessageStartAction:
		return verb + " " + object
	case grants.ApplicationReceiveAction:
		// "“notes”; other apps reach it by that name …" reads up to its
		// semicolon.
		if as, _, ok := strings.Cut(object, ";"); ok {
			return verb + " " + as
		}
	case grants.ApplicationMessageFullToolsAction, grants.LendAction, grants.ModelLookupAction:
		return strings.TrimSpace(verb + " " + object)
	case grants.ApplicationMessageAction:
		// "to “<app>”'s chats", or "to “<app>” on paired PC “mac”,
		// which receives them …" up to its comma: the heading names who
		// receives.
		to, _, _ := strings.Cut(object, ",")
		return verb + " " + to
	}
	return verb
}

// requestSentence is the catalogue's closing "Request <code>." or "Request
// <code> expires <time>." sentence.
var requestSentence = regexp.MustCompile(`^(.*\S)\s+(Request \S+(?: expires \S+)?\.)$`)

// cutRequestSentence splits a catalogue question's closing request sentence
// from its question line. ok is false when the text has none.
func cutRequestSentence(text string) (line, request string, ok bool) {
	m := requestSentence.FindStringSubmatch(text)
	if m == nil {
		return text, "", false
	}
	return m[1], m[2], true
}

// slotlessQuestionActs names the act of each catalogue question whose text is
// a statement, for a popup read without its retained slots. body is the one
// short sentence the worded popup also shows; facts says whether the
// statement carries values (a target, folder, host or permission list) that
// Details keep.
var slotlessQuestionActs = map[string]struct {
	act, body string
	facts     bool
}{
	asks.SystemSecurityLogKey: {"read one page of the Windows Security log", "Windows asks for administrator approval next.", false},
	"content.replace":         {"replace a saved item once", "", true},
	"rights.register":         {"use these permissions", "", true},
	"download.reach":          {"download from a website", "", true},
	asks.FirstUseKey:          {"use OpenAbstractions", "", true},
}

// slotlessQuestionLine words a catalogue question line read without its
// retained slots as one question naming the app and the act, in the style of
// the worded popups. moved is the remainder of the line that Details keep. ok
// is false when the line needs no change or name is empty.
func slotlessQuestionLine(key, name, line string) (question, body, moved string, ok bool) {
	if name == "" || line == "" {
		return "", "", "", false
	}
	if act, found := slotlessQuestionActs[key]; found && !strings.Contains(line, "?") {
		// "{asker} wants to fetch from {host}": the host is the catalogue's
		// closing slot and names the site as the worded popup does.
		if at := strings.LastIndex(line, " wants to fetch from "); key == "download.reach" && at > 0 {
			host := line[at+len(" wants to fetch from "):]
			if host != "" && strings.IndexFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '?' }) < 0 {
				return "Allow " + name + " to download from " + host + "?", "", "", true
			}
		}
		if act.facts {
			moved = line
		}
		return "Allow " + name + " to " + act.act + "?", act.body, moved, true
	}
	first, rest, found := strings.Cut(line, "? ")
	if !found || first == "" || strings.Contains(first, "?") {
		return "", "", "", false
	}
	switch key {
	case asks.ApplicationCommandOnceKey:
		// "<Operation>? <program> requests this once. Command <command>."
		return "Allow " + name + " to " + lowerOperationInitial(first) + " this once?", "", rest, true
	case asks.RightsChangeKey:
		// "Let <requester> <change>? Program <p>. Action <a>. Resource <r>."
		return first + "?", "", rest, true
	case asks.MessagesFullToolsKey:
		// "Let <sender>'s messages use all of <receiver>'s tools in this
		// conversation? Request <code> expires <until>."
		return first + "?", "", rest, true
	}
	return "", "", "", false
}

// lowerOperationInitial lowers an operation's first letter and keeps a
// leading acronym ("OA build"), as the worded command popup does.
func lowerOperationInitial(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 || !unicode.IsUpper(r) {
		return s
	}
	if next, _ := utf8.DecodeRuneInString(s[size:]); unicode.IsUpper(next) {
		return s
	}
	return string(unicode.ToLower(r)) + s[size:]
}

// pairingBindingName is the name this PC gives the other one, read
// from the technical part of the known pairing template ("Local binding
// <name>."). It is empty for any other shape.
func pairingBindingName(technical string) string {
	_, rest, found := strings.Cut(technical, ". Local binding ")
	if !found {
		return ""
	}
	name, _, found := strings.Cut(rest, ". This PC's source: ")
	name = strings.TrimSpace(name)
	if !found || name == "" || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return ""
	}
	return name
}

// pairingCheck splits the known pairing body into its six-digit check code,
// grouped "123 456" as both PCs show it, and the allows lists after
// it. ok is false for any other shape, which then stays wholly visible.
func pairingCheck(body string) (check, allows string, ok bool) {
	sentence, allows, found := strings.Cut(body, "\n\n")
	code, prefixed := strings.CutPrefix(sentence, "Check that both PCs show ")
	code, suffixed := strings.CutSuffix(code, ".")
	if !found || !prefixed || !suffixed || len(code) != 6 || strings.TrimLeft(code, "0123456789") != "" {
		return "", "", false
	}
	return code[:3] + " " + code[3:], allows, true
}

// pairingDisplayText only formats the runtime's known question template. It
// reads fixed prose boundaries, never authority or values from the prose. A
// shape it does not recognize stays wholly visible; the caller also retains
// the exact original agreement in Details in every case.
//
// The visible body is the owner-approved check sentence and both allows
// lists; rest is the remainder of the agreement, from "Permissions stay until
// removed in the Panel.", which the details show.
func pairingDisplayText(text string) (body, rest, technical string, canonical bool) {
	const title = "Pair these PCs? "
	const boundary = " Details: Verified peer key "
	const stay = " Permissions stay until removed in the Panel."
	if !strings.HasPrefix(text, title+"Check that both PCs show ") || strings.Count(text, boundary) != 1 {
		return text, "", "", false
	}
	body, tail, _ := strings.Cut(text, boundary)
	ordered := func(value string, markers ...string) bool {
		after := 0
		for _, marker := range markers {
			at := strings.Index(value, marker)
			if strings.Count(value, marker) != 1 || at < after {
				return false
			}
			after = at + len(marker)
		}
		return true
	}
	if !strings.HasSuffix(body, " Each PC approves separately.") ||
		!ordered(body, " This PC allows: ", " The other PC allows: ", " Permissions stay until removed in the Panel.") ||
		!strings.HasSuffix(tail, ".") ||
		!ordered(tail, ". Local binding ", ". This PC's source: ", ". The other PC's source: ", ". Request ", " expires ") {
		return text, "", "", false
	}
	technical = strings.TrimPrefix(boundary, " ") + tail
	body = strings.TrimPrefix(body, title)
	body, rest, _ = strings.Cut(body, stay)
	rest = strings.TrimPrefix(stay, " ") + rest
	for _, marker := range []string{" This PC allows: ", " The other PC allows: "} {
		body = strings.Replace(body, marker, "\n\n"+strings.TrimPrefix(marker, " "), 1)
	}
	return body, rest, technical, true
}

// questionChoices labels a question's options the way every visible surface
// shows them: the native prompt's buttons and the Questions page's. Refuse
// reads Not now everywhere (vocabulary §8 V6).
func questionChoices(options []string) []trayQuestionChoice {
	choices := make([]trayQuestionChoice, 0, len(options))
	for _, option := range options {
		if option == "" {
			continue
		}
		choices = append(choices, trayQuestionChoice{Label: trayQuestionOptionLabel(option), Option: option})
	}
	return choices
}

// pairingChoiceLabels are the pairing popup's button words by option.
var pairingChoiceLabels = map[string]string{"once": "Pair", "refuse": "Cancel"}

// popupChoiceLabels maps each option the native popup shows for a question
// to that popup button's label. The Questions page labels the same options
// with these words; an option the popup leaves out keeps its page label.
func popupChoiceLabels(key string, options []string) map[string]string {
	choices, _ := projectCataloguePopupChoices(key, options, questionChoices(options))
	labels := make(map[string]string, len(choices))
	for _, choice := range choices {
		labels[choice.Option] = choice.Label
	}
	if key == asks.PairingKey {
		for option, label := range pairingChoiceLabels {
			if _, ok := labels[option]; ok {
				labels[option] = label
			}
		}
	}
	return labels
}

// projectCataloguePopupChoices applies catalogue display policy to the
// options present in this occurrence, retaining their order.
func projectCataloguePopupChoices(key string, options []string, choices []trayQuestionChoice) ([]trayQuestionChoice, string) {
	policy, ok := catalogue.QuestionPopupChoices(key)
	if !ok {
		return choices, trayDefaultChoice(options)
	}
	out := []trayQuestionChoice{}
	for _, choice := range choices {
		if label, ok := policy.Labels[choice.Option]; ok {
			out = append(out, trayQuestionChoice{Label: label, Option: choice.Option})
		}
	}
	if policy.CloseLabel != "" {
		return append(out, trayQuestionChoice{Label: policy.CloseLabel, Option: trayNotNow}), trayNotNow
	}
	return out, policy.DefaultOption
}

// firstUseRequestNamed is firstUseRequest with registered names at hand, so
// a start permit names its receiver by display name.
func firstUseRequestNamed(names *programTitler, action, resource string) string {
	verb, object := plainFirstUseNamed(names, action, resource)
	if object != "" {
		return verb + " " + object
	}
	return verb
}

// firstUseSentence is the one sentence that names a first-use question
// wherever a person reads it: the native prompt, its notification and the
// Panel's Questions page (live walkthrough 2026-10-02, D5). It names the
// program as programDisplayName does and carries no path, id or hash.
func firstUseSentence(publisher trayPublisher, program, action, resource string) string {
	sentence := programDisplayName(publisher, program) + " wants to " + firstUseRequestNamed(publisher.Names, action, resource) + "."
	if disclosure := grants.FirstUseDisclosure(action, resource); disclosure != "" {
		sentence += " " + disclosure
	}
	return sentence
}

// publisherOfRead is the publisher a read question carries: the zero value
// unless the runtime recorded a trusted signature at admission. The Tray
// prompt, the Questions page and the notification balloon all build the
// requester's publisher here.
func publisherOfRead(read askclient.OperatorQuestion) trayPublisher {
	if !read.PublisherTrusted {
		return trayPublisher{}
	}
	return trayPublisher{Subject: read.Publisher, Trusted: true,
		Description: read.ProgramDescription, OriginalName: read.ProgramOriginalName}
}

// maxProgramName bounds a signed description shown as a program's name, in
// runes, as plainName bounds a resource name. The full description stays in
// the details.
const maxProgramName = 64

// programDisplayName names the requesting program in visible prompt and page
// text by the program-title rule (program_titles.go). Panel pages put the
// title first: OpenAbstractions' own or a registered app's title, else the
// recorded signed description when the signature was trusted. The native
// prompt (Prompt) puts a verified signed description first and uses the
// title only for an unsigned program. Otherwise a Panel page reads a program
// as its file stem and "(not registered)", never its file name. A popup or
// notification (Prompt) names it as questionAskerName does, by its file stem
// alone: no heading or identity row carries "(not registered)" (owner, popup
// wording 2026-11-10). A description is shortened to maxProgramName runes.
func programDisplayName(publisher trayPublisher, program string) string {
	if publisher.Prompt {
		// An agent connector OpenAbstractions installed is named by its
		// agent's title, as the person knows the app.
		if title, ok := publisher.Names.connectorTitle(program); ok {
			return title
		}
		// A prompt names a registered app by its held name: it is unique on
		// the machine and is the address rules target.
		if name, ok := publisher.Names.registeredName(program); ok {
			return name
		}
	}
	signed := publisher.Trusted && publisher.Description != ""
	if !(publisher.Prompt && signed) {
		if title, ok := publisher.Names.title(program); ok {
			return title
		}
	}
	if !signed {
		if publisher.Prompt {
			return questionAskerName(publisher, program, "")
		}
		return unregisteredProgramName(program)
	}
	runes := []rune(publisher.Description)
	if len(runes) <= maxProgramName {
		return publisher.Description
	}
	return string(runes[:maxProgramName-1]) + "…"
}

// permissionIconProgram is the program whose own icon the native permission
// prompt shows beside the requester's name, or "" for the generic application
// icon. Both inputs are bound by the service from platform proof, never from
// question text: askerProgram is the record's bound asker (ASK-A2, ASK-O11),
// absent for the runtime's own permission questions, and subject is the
// permission's retained subject program (ASK-A1), the program the prompt
// names. An asker that is not that subject gets the generic icon. A script
// host's icon would show the interpreter, not the unverified script that asks
// (ASK-A8), so it gets the generic icon too.
func permissionIconProgram(askerProgram, subject string, publisher trayPublisher) string {
	program := subject
	if askerProgram != "" {
		if subject != "" && !identity.SameSubjectProgram(askerProgram, subject) {
			return ""
		}
		program = askerProgram
	}
	// A UNC, device or network-drive program is never read for an icon: the
	// read would contact that host with the account's credentials.
	if program == "" || !filepath.IsAbs(program) || identity.LocalPath(program) != nil {
		return ""
	}
	if asks.ScriptHostSubject(rwire.Subject{Program: program}, publisher.asksPublisher()) {
		return ""
	}
	return program
}

// scriptHostSentence is the sentence asks gives a question whose recorded
// program is a shared interpreter with a trusted publisher (ASK-A8), naming
// the host as programDisplayName does, or "". It reads the same
// ScriptHostSubject rule as the prompt's level and icon, so the three agree.
func scriptHostSentence(publisher trayPublisher, program string) string {
	evidence := publisher.asksPublisher()
	if evidence.Description != "" {
		evidence.Description = programDisplayName(publisher, program)
	}
	return asks.ScriptHostSentence(program, evidence)
}

// scriptHostModelWarning is the script-host warning (asks.ScriptHostWarning)
// for a permission that lets a script host complete on a model server, the
// same rule asks.PersonOnly reads for the person-only answer.
func scriptHostModelWarning(permission *askclient.PermissionRequest, publisher trayPublisher) (question, sentence string, ok bool) {
	for _, target := range permission.Targets {
		if target.Action != grants.CompleteAction {
			continue
		}
		if question, sentence, ok := asks.ScriptHostWarning(target.Program, publisher.asksPublisher()); ok {
			return question, sentence, true
		}
	}
	return "", "", false
}

// plainFirstUseNamed fills a start permit's receiver in by its registered
// display name, at the moment the question is shown (review 31): "ask <name>
// to read any of your <name> conversations ...". Without a registered title it
// is plainFirstUse.
func plainFirstUseNamed(names *programTitler, action, resource string) (verb, object string) {
	// Using a host's models reads as the kinds of models it serves, in the
	// Panel row's words (rule_words.go); a host OpenAbstractions did not
	// ship keeps the app it goes through.
	if host, ok := strings.CutPrefix(resource, "host:"); ok && action == grants.CompleteAction && names != nil && len(names.providers) > 0 {
		label, caption := names.modelHostWords(host)
		verb = "use" + strings.TrimPrefix(label, "Use")
		if owner, ok := strings.CutPrefix(caption, "Through "); ok {
			return verb, "through " + quoteName(owner)
		}
		return verb, ""
	}
	if action == grants.ApplicationMessageStartAction {
		if application, ok := grants.MessageStartResource(resource); ok {
			if title, ok := names.applicationTitle(application); ok {
				return grants.MessageStartWords(title)
			}
		}
	}
	if action == grants.ApplicationMessageAction {
		if application, ok := strings.CutPrefix(resource, "app:"); ok {
			if title, ok := names.applicationTitle(application); ok {
				return "send tasks", "to " + title + "'s chats"
			}
		}
	}
	if action == grants.LendAction {
		// An engine reads by the name a person knows it by, else quoted.
		if engine, ok := strings.CutPrefix(resource, "engine:"); ok && plainName(engine) {
			title := names.sourceTitle(engine)
			if title == "" {
				title = quoteName(engine)
			}
			return "run its models", "in " + title
		}
	}
	if action == grants.ApplicationMessageFullToolsAction {
		if sender, _, ok := grants.MessageFullToolsResource(resource); ok {
			// The sender reads as the runtime names it in the body: an agent
			// connector by its agent's title, any other app by its held name.
			if title, ok := agentConnectorTitle(nativecli.AgentApplicationBase(sender)); ok {
				return "work on tasks", "from " + title
			}
			return "work on tasks", "from " + sender
		}
	}
	return plainFirstUse(names, action, resource)
}

// plainFirstUse uses the shared compiled definition projection. Unknown
// definitions retain the existing Rights page display phrase.
func plainFirstUse(names *programTitler, action, resource string) (verb, object string) {
	if verb, object, ok := grants.FirstUseWordsTitled(action, resource, names.sourceTitle); ok {
		return verb, object
	}
	verb = "use an OpenAbstractions capability"
	if phrase, ok := grants.PersonWordsTitled(action, resource, names.sourceTitle); ok && phrase != "" {
		return phrase, ""
	}
	if phrase := rightsActionPlain[action]; phrase != "" {
		verb = phrase
	}
	if plainName(resource) {
		return verb, "on " + quoteName(resource)
	}
	return verb, ""
}

// plainName accepts a short name a person can read: no path separator, no
// long hexadecimal run and no character outside letters, digits and . _ - :
func plainName(value string) bool {
	if value == "" || len(value) > 64 || strings.ContainsAny(value, `/\`) {
		return false
	}
	hex := 0
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F':
			hex++
			if hex >= 16 {
				return false
			}
		default:
			hex = 0
		}
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-' || r == ':' || r == ' ') {
			return false
		}
	}
	return true
}

func quoteName(value string) string { return "“" + value + "”" }

// trayDefaultChoice is the option Enter or Space selects in the prompt:
// refuse, which writes no rule, or no. Any other question has no default
// answer and Enter selects Cancel. allow, once and never are never defaults,
// since each writes or grants something.
func trayDefaultChoice(options []string) string {
	for _, safe := range []string{"refuse", "no", "not_now"} {
		if hasTrayOption(options, safe) {
			return safe
		}
	}
	return ""
}

func hasTrayOption(options []string, want string) bool {
	for _, option := range options {
		if option == want {
			return true
		}
	}
	return false
}

func trayQuestionOptionLabel(option string) string {
	switch strings.ToLower(option) {
	case "allow":
		return "Allow"
	case "once":
		return "Allow once"
	case "never":
		return "Never allow"
	case "refuse":
		return "Not now"
	case "yes":
		return "Yes"
	case "no":
		return "No"
	case "keep":
		return "Keep"
	case "update":
		return "Update"
	case "setup":
		return "Set up"
	case "not_now":
		return "Not now"
	case "remove":
		return "Remove"
	default:
		return option
	}
}

// trayDialogText makes control and bidi-format characters visible in native
// controls. TaskDialog renders plain text, but hidden direction overrides can
// still make a verified executable path appear to name another program.
func trayDialogText(value string) string {
	var b strings.Builder
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' || unicode.Is(unicode.Cf, r) {
			fmt.Fprintf(&b, "\\u%04X", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// distinctDetailLines drops a details line that repeats an earlier one, such
// as the program path both the catalogue words and the asker row carry.
func distinctDetailLines(lines []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line != "" && seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
	}
	return out
}
