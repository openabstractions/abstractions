package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"errors"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// Native question family is a semantic projection decision. Platform adapters
// render this selection; optional display payloads and app wording select none.
type nativeQuestionFamily = asks.PresentationFamily

const (
	nativeQuestionInvalid   = asks.PresentationInvalid
	nativeQuestionGeneric   = asks.PresentationQuestion
	nativeQuestionAppChoice = asks.PresentationApplicationChoice
	nativeQuestionConsent   = asks.PresentationConsent
	nativeQuestionPairing   = asks.PresentationPairingConsent
)

func catalogueQuestionFamily(key string) nativeQuestionFamily {
	return asks.PresentationForQuestion(key)
}

// Retained catalogue bodies enter the same family selection as every native
// question. Missing content leaves no prompt or options to present.
func retainedCatalogueQuestionView(record askclient.RecordMetadata, publisher trayPublisher, retained *asksapi.CatalogueContent) (trayQuestionPresentation, bool) {
	if record.Key == asks.ProgramReviewKey {
		if retained == nil || catalogueQuestionFamily(record.Key) != nativeQuestionConsent {
			return trayQuestionPresentation{}, true
		}
		facts, err := asks.ProgramReviewFactsFromSlots(retained.Slots)
		if err != nil || len(facts.Targets) == 0 || retained.Slots["occurrence"] != record.About {
			return trayQuestionPresentation{}, true
		}
		title, instruction, details, err := asks.ProgramReviewPresentation(retained.Slots)
		unsigned := len(facts.Targets) == 1 && facts.Targets[0].Cause == asks.ProgramReviewUnsignedChanged
		first := asks.ProgramReviewFirstOnly(facts)
		// A queued unsigned review may still have the previous catalogue body.
		legacyUnsignedBody := unsigned && record.Text == "Use it only if you updated it yourself."
		if err != nil || instruction != record.Text && !legacyUnsignedBody {
			return trayQuestionPresentation{}, true
		}
		options := asks.ProgramReviewOptions(retained.Slots)
		if len(options) != len(record.Options) {
			return trayQuestionPresentation{}, true
		}
		for i := range options {
			if options[i] != record.Options[i] {
				return trayQuestionPresentation{}, true
			}
		}
		choices := questionChoices(options)
		// Architect popup ruling 2026-11-10, rows 11 and 12: Use it or Use
		// them, Repair, Not now; the question is the heading, the one
		// sentence its body, the file facts behind Show details.
		supported := 0
		for _, target := range facts.Targets {
			if target.Supported {
				supported++
			}
		}
		use := "Use it"
		if supported > 1 {
			use = "Use them"
		}
		ordered := []trayQuestionChoice{}
		for _, want := range []string{"keep", "repair", "not_now"} {
			for _, choice := range choices {
				if choice.Option != want {
					continue
				}
				switch want {
				case "keep":
					choice.Label = use
				case "repair":
					choice.Label = "Repair"
				}
				if first && want == "keep" {
					choice.Label = "Allow"
				}
				if unsigned {
					switch want {
					case "keep":
						choice.Label = "Allow"
					case "not_now":
						choice.Label = "Don't allow"
					}
				}
				ordered = append(ordered, choice)
			}
		}
		panelOnly := !facts.NamesApplications()
		if panelOnly {
			lines := make([]string, 0, len(facts.Targets))
			for _, target := range facts.Targets {
				name := target.Program
				if i := strings.LastIndexAny(name, `\/`); i >= 0 && i+1 < len(name) {
					name = name[i+1:]
				}
				line := name + " changed after an update."
				if target.Supported {
					line += " Keep allowing it to provide services to OpenAbstractions?"
				}
				lines = append(lines, line)
			}
			title = lines[0]
			instruction = strings.Join(lines[1:], "\n")
		} else {
			details += "\n" + promptCloseDetail
		}
		view := consentDisplayView(trayQuestionPresentation{presentation: nativeQuestionConsent, panelOnly: panelOnly, Title: popupTitle, Instruction: title, Content: instruction, Details: details, Choices: ordered, Default: "not_now", Dismiss: "not_now", Level: promptLevelBlue}, publisher)
		view.Permission.Publisher = ""
		if first && len(facts.Targets) == 1 && facts.Targets[0].Title != "" {
			view = firstProgramQuestionSender(view, facts.Targets[0])
		}
		return view, true
	}
	if record.Key != asks.SetupModelsKey {
		return trayQuestionPresentation{}, false
	}
	if retained == nil || catalogueQuestionFamily(record.Key) != nativeQuestionConsent {
		return trayQuestionPresentation{}, true
	}
	facts, err := asks.SetupFactsFromSlots(retained.Slots)
	if err != nil || facts.Occurrence == "" || facts.Occurrence != record.About {
		return trayQuestionPresentation{}, true
	}
	body, err := asks.SetupQuestionPresentation(retained.Slots)
	if err != nil || body.Instruction != record.Text {
		return trayQuestionPresentation{}, true
	}
	// Architect popup ruling 2026-11-10, row 13: the heading is the Setup
	// question, the body its one sentence; Set up is the default because the
	// person started Setup.
	return consentDisplayView(trayQuestionPresentation{presentation: catalogueQuestionFamily(record.Key), Title: popupTitle, Instruction: body.Title, Content: body.Instruction, Details: body.Details, Choices: questionChoices(record.Options), Default: "setup", Dismiss: "not_now", Level: promptLevelBlue}, publisher), true
}

type nativeQuestionSelection struct {
	choice, consent, pairing bool
	card                     *trayPermissionPresentation
}

func selectNativeQuestionPresentation(prompt trayQuestionPresentation) (nativeQuestionSelection, error) {
	if prompt.panelOnly {
		return nativeQuestionSelection{}, errors.New("native question: question belongs in Permissions")
	}
	switch prompt.presentation {
	case nativeQuestionGeneric, nativeQuestionAppChoice:
		if prompt.Permission != nil {
			return nativeQuestionSelection{}, errors.New("native question: non-consent has a consent display payload")
		}
		return nativeQuestionSelection{choice: prompt.presentation == nativeQuestionAppChoice}, nil
	case nativeQuestionConsent, nativeQuestionPairing:
		if prompt.Permission == nil {
			return nativeQuestionSelection{}, errors.New("native question: consent display payload is missing")
		}
		// The card shows the view's Details as they stand now, whatever
		// changed them after the card was built.
		card := *prompt.Permission
		card.Details = prompt.Details
		return nativeQuestionSelection{consent: true, pairing: prompt.presentation == nativeQuestionPairing, card: &card}, nil
	default:
		return nativeQuestionSelection{}, errors.New("native question: presentation family is missing or invalid")
	}
}

// firstProgramQuestionSender makes the program a first question asks about
// its sender: its title and icon head the window, and the publisher line is
// its own: "Publisher not verified." inline for an unverified program, the
// verified signer in the details.
func firstProgramQuestionSender(view trayQuestionPresentation, target asks.ProgramReviewTarget) trayQuestionPresentation {
	publisher := trayPublisher{Subject: target.Publisher, Trusted: target.Publisher != ""}
	view.Level = promptLevelFor(promptEvidence{Program: target.Program, Publisher: publisher})
	view.Title = target.Title
	view.Permission.Requester = target.Title
	view.Permission.RequesterProgram = permissionIconProgram("", target.Program, publisher)
	view.IconProgram = view.Permission.RequesterProgram
	view.Permission.Publisher = promptPublisherSummary(publisher)
	view.Details = promptPublisherDetail(publisher) + "\n" + view.Details
	view.Permission.Details = view.Details
	return view
}
