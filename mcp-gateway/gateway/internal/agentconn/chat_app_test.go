package agentconn

import (
	"context"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// fakeOwn answers ObserveOwn with pages in order; the wait returns the next.
type fakeOwn struct {
	pages []applications.OwnRegistrationPage
	reads int
}

func (f *fakeOwn) next() (applications.OwnRegistrationPage, error) {
	p := f.pages[min(f.reads, len(f.pages)-1)]
	f.reads++
	return p, nil
}
func (f *fakeOwn) ObserveOwn(string, int64) (applications.OwnRegistrationPage, error) { return f.next() }
func (f *fakeOwn) ObserveOwnWithPrevious(applications.OwnRegistrationPage) (applications.OwnRegistrationPage, error) {
	return f.next()
}

func ownPage(cursor string, rows ...applications.OwnRegistration) applications.OwnRegistrationPage {
	return applications.OwnRegistrationPage{Outcome: applications.OutcomePage, Cursor: cursor, Registrations: rows}
}

func kept(name string) applications.OwnRegistration {
	return applications.OwnRegistration{Name: name, State: applications.OwnRegistrationStateKept}
}

// A chat whose program holds no kept registration answers Connecting and
// waits; the registration being kept connects it under that name. A
// disabled one answers Turned off and waits too.
func TestChatWaitsForItsRegistration(t *testing.T) {
	disabled := applications.OwnRegistration{Name: "contract-plug", State: applications.OwnRegistrationStateDisabled}
	own := &fakeOwn{pages: []applications.OwnRegistrationPage{ownPage("1"), ownPage("2", disabled), ownPage("3", kept("contract-plug"))}}
	var said []string
	name, err := awaitChatApp(t.Context(), own, "oa-opencode-integration", "contract-plug", func(s string) { said = append(said, s) })
	if err != nil || name != "contract-plug" {
		t.Fatalf("the chat's app: %q, %v", name, err)
	}
	if len(said) != 2 || said[0] != chatConnecting || said[1] != chatTurnedOff {
		t.Fatalf("while waiting the tools said %q", said)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := awaitChatApp(ctx, &fakeOwn{pages: []applications.OwnRegistrationPage{ownPage("1")}}, "", "", func(string) {}); err == nil {
		t.Fatal("a chat whose connection ended still waited")
	}
}

// The chat's app is the kept helper-named registration, then the one the
// stamped manifest names, then the only kept one; the file name names none.
func TestChatAppChoiceOrder(t *testing.T) {
	for _, c := range []struct {
		rows []applications.OwnRegistration
		want string
	}{
		{[]applications.OwnRegistration{kept("opencode"), kept("oa-opencode-integration")}, "oa-opencode-integration"},
		{[]applications.OwnRegistration{kept("other"), kept("opencode")}, "opencode"},
		{[]applications.OwnRegistration{kept("contract-plug")}, "contract-plug"},
		{[]applications.OwnRegistration{kept("a"), kept("b")}, ""},
	} {
		if got, _ := chatAppChoice(c.rows, "oa-opencode-integration", "opencode"); got != c.want {
			t.Fatalf("%v: %q, want %q", c.rows, got, c.want)
		}
	}
}
