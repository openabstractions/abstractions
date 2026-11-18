//go:build oa_identitytest && windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A signed program that runs other scripts, as OpenCode Desktop does, keeps
// its permissions across an in-place update by the same signer with no
// question; another signer's image at its place raises the changed-program
// question.
func TestSignedPlaceUpdateKeepsAndAnotherSignerAsksThroughRuntime(t *testing.T) {
	signed := identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Country: "GB", Product: "Example Chat", OriginalName: "Chat.exe"}
	t.Run("another company", func(t *testing.T) {
		stranger := identity.Code{Organization: "Other Publisher Inc", CommonName: "Other Publisher Inc", Product: "Example Chat", OriginalName: "Chat.exe"}
		signedPlaceQuestion(t, signed, stranger, "Chat was made by Example Software Ltd. The program there now is signed by someone else: Other Publisher Inc.")
	})
	// A certificate that copies the organization name is called someone else by
	// the sentence itself.
	t.Run("same organization name", func(t *testing.T) {
		copycat := identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Country: "US", SerialNumber: "1234567", Product: "Example Chat", OriginalName: "Chat.exe"}
		signedPlaceQuestion(t, signed, copycat, "Chat was made by Example Software Ltd. The program there now is signed by someone else: Example Software Ltd.")
	})
}

// "Signed by someone else" names only another proven identity: the same
// maker's renamed product continues with no question, through the real
// runtime.
func TestSomeoneElseOnlyForAnotherIdentity(t *testing.T) {
	signed := identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Country: "GB", Product: "Example Chat", OriginalName: "Chat.exe"}
	renamed := identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd", Country: "GB", Product: "Example Chat Pro", OriginalName: "ChatPro.exe"}
	stranger := identity.Code{Organization: "Other Publisher Inc", CommonName: "Other Publisher Inc", Product: "Example Chat", OriginalName: "Chat.exe"}
	signedPlaceQuestionWith(t, signed, renamed, stranger, "Chat was made by Example Software Ltd. The program there now is signed by someone else: Other Publisher Inc.")
}

func signedPlaceQuestion(t *testing.T, signed, stranger identity.Code, want string) {
	signedPlaceQuestionWith(t, signed, signed, stranger, want)
}

// signedPlaceQuestionWith allows a program signed as signed, updates it in
// place to an image signed as updated, which must continue with no
// question, and then puts stranger's image there, which must ask with want.
func signedPlaceQuestionWith(t *testing.T, signed, updated, stranger identity.Code, want string) {
	r := testRights(t, t.TempDir())
	defer r.close()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, rights: r, report: func(err error) { t.Log(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	r.firstUse, r.awaitQuestions, r.pendingQuestions = a.admitFirstUse, a.awaitQuestions, a.pendingQuestions
	a.bindChangedProgram(r)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("Xst9BaZBXHmKNWQjbbP697zNndGKp7Ld")
	slices.Reverse(sentinel)
	electron := func(tag string) []byte {
		return append(publisherAppBuild(t, self, tag), append(sentinel, 1, 9, '1', '1', '0', '0', '1', '1', '0', '0', '1')...)
	}
	// Each case builds its own images: identity remembers a verdict per image.
	first, update, other := electron(t.Name()+"-1.0"), electron(t.Name()+"-1.1"), electron(t.Name()+"-other")
	identity.IdentityTestTrust(t, map[string]identity.Code{buildSHA(first): signed, buildSHA(update): updated, buildSHA(other): stranger})

	app := filepath.Join(t.TempDir(), "Apps", "Chat", "Chat.exe")
	installPublisherApp(t, app, first)
	const action, resource = "abstraction.router/route", "signed-place-test"
	subject := rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(filepath.Clean(app))}
	if err := r.policy.Set(subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	use := func(build []byte) error {
		installPublisherApp(t, app, build)
		peer, stop := connectPublisherApp(t, app)
		defer stop()
		if _, named := identity.PublisherSubjectOf(peer); named {
			t.Fatal("an image that runs other scripts was named a publisher")
		}
		// The caller's time bounds the check and the first pin's save; a
		// check that cannot save the pin in that time is unavailable.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return r.Require(ctx, peer, action, resource)
	}
	if err := use(first); err != nil {
		t.Fatalf("the allowed image: %v", err)
	}
	if err := use(update); err != nil {
		t.Fatalf("the same signer's in-place update: %v", err)
	}
	if pending := book.List(true); len(pending) != 0 {
		t.Fatalf("the in-place update asked: %+v", pending)
	}
	if err := use(other); err == nil {
		t.Fatal("another signer's image kept the Allow")
	}
	pending := book.List(true)
	if len(pending) != 1 || pending[0].Key != asks.ProgramReviewKey {
		t.Fatalf("another signer's image raised %+v", pending)
	}
	_, _, details, err := asks.ProgramReviewPresentation(pending[0].Content.Slots)
	if err != nil || details != "Folder: "+filepath.Dir(app)+"\n"+want {
		t.Fatalf("the question's details = %q, %v", details, err)
	}
}
