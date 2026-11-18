//go:build windows

package main

import (
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

// The Book that keeps a first-use question's asking image has the decision
// file's protection: the same owner and access list, so no writer who could not
// already change the rules can choose the pinned image. Both files are written
// by the runtime's own composition.
func TestAsksBookHasTheDecisionFilesProtection(t *testing.T) {
	options, _ := isolatedRuntime(t)
	policy, err := composeRights(options)
	closeRightsAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	questions, err := composeOpenAsks(t, options, policy, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "asker.exe")
	permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: policy.owner, Program: program, Action: asks.PermissionContentWrite,
		Resource: "output:image"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := questions.book.AskPermissionFrom(questions.scope, questions.display, "protection", permission, listen.Seen{}, asks.Publisher{}); err != nil {
		t.Fatal(err)
	}
	if err := policy.install([]string{ActionApplicationManage}, nil); err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.Set(policy.self(), ActionApplicationManage, "account", false); err != nil {
		t.Fatal(err)
	}
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	protection := func(path string) string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	book, decisions := protection(filepath.Join(state, "asks", asks.BookFileName)), protection(filepath.Join(state, "rights", "decisions.json"))
	if book != decisions {
		t.Fatalf("the Book %s and the decision file %s differ", book, decisions)
	}
}
