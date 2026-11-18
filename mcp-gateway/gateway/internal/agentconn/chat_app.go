package agentconn

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// Kind names the chat protocol a helper program speaks. It names no app and
// grants nothing.
type Kind string

const (
	KindMCP    Kind = ""
	KindClaude Kind = "claude"
)

// helperBase is the kind's helper name, under which the gateway keys its
// per-kind behaviour and real installs keep their chat address.
func (k Kind) helperBase() string {
	switch k {
	case KindClaude:
		return "oa-" + string(k) + "-integration"
	}
	return ""
}

// Words the tools answer while a chat waits for its app.
const (
	chatConnecting = "Connecting to OpenAbstractions."
	chatTurnedOff  = "Turned off on the Apps page in OpenAbstractions."
)

// ownRegistrations is the part of applications@3 a chat reads its app from.
type ownRegistrations interface {
	ObserveOwn(cursor string, waitMs int64) (applications.OwnRegistrationPage, error)
	ObserveOwnWithPrevious(previous applications.OwnRegistrationPage) (applications.OwnRegistrationPage, error)
}

// chatAppChoice picks the chat's app among the program's own registrations:
// the kept one named helper, then the kept one named manifest, then the only
// kept one. With none it reports the sentence the tools answer meanwhile.
func chatAppChoice(rows []applications.OwnRegistration, helper, manifest string) (name, waiting string) {
	var kept []string
	disabled := false
	for _, r := range rows {
		switch r.State {
		case applications.OwnRegistrationStateKept:
			kept = append(kept, r.Name)
		case applications.OwnRegistrationStateDisabled:
			disabled = true
		}
	}
	for _, want := range []string{helper, manifest} {
		for _, k := range kept {
			if want != "" && k == want {
				return k, ""
			}
		}
	}
	if len(kept) == 1 {
		return kept[0], ""
	}
	if len(kept) == 0 && disabled {
		return "", chatTurnedOff
	}
	return "", chatConnecting
}

// awaitChatApp reads the program's own registrations over its own
// connection to the runtime and returns the chat's app. While none is kept
// it reports the waiting sentence and waits for the next change, for as long
// as ctx lasts. A runtime without ObserveOwn ends the wait with an error.
func awaitChatApp(ctx context.Context, c ownRegistrations, helper, manifest string, waiting func(string)) (string, error) {
	page, err := c.ObserveOwn("", 0)
	logged := false
	for {
		if err != nil {
			return "", err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		switch page.Outcome {
		case applications.OutcomePage:
		case applications.OutcomeStale:
			page, err = c.ObserveOwn("", 0)
			continue
		default:
			return "", errors.New("own registrations: " + page.Outcome.String() + ": " + page.Reason)
		}
		name, sentence := chatAppChoice(page.Registrations, helper, manifest)
		if name != "" {
			return name, nil
		}
		waiting(sentence)
		if !logged {
			var names []string
			for _, r := range page.Registrations {
				names = append(names, r.Name+"="+r.State.String())
			}
			log.Printf("agent chat: waits for this program's app (%s)", strings.Join(names, ", "))
			logged = true
		}
		page, err = c.ObserveOwnWithPrevious(page)
	}
}

// nativeChatApp is awaitChatApp over the runtime machine names.
func nativeChatApp(ctx context.Context, machine *client.Machine, helper, manifest string, waiting func(string)) (string, error) {
	binding, err := machine.ResolveService(ctx, client.ApplicationsV3Contract, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "", err
	}
	return awaitChatApp(ctx, applications.NewApplicationsClient(binding.Transport().WithContext(ctx)), helper, manifest, waiting)
}
