//go:build windows

package command

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// A claim is owned by this account's user, never by a group its token
// holds: two administrator accounts share the Administrators group, and a
// group owner would make each read the other's claim as its own.
func TestClaimIsOwnedByTheUserAndAGroupOwnerIsAnotherAccounts(t *testing.T) {
	name := fmt.Sprintf(`Local\OpenAbstractions.Test.%s.%d.%d`, t.Name(), os.Getpid(), time.Now().UnixNano())
	handle, err := CreateClaim(name)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	sd, err := windows.GetSecurityInfo(handle, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if !windows.EqualSid(owner, user.User.Sid) {
		t.Fatalf("claim owner %s, want the user %s", owner, user.User.Sid)
	}
	if got := ReadClaimOwner(name); got != ClaimOwn {
		t.Fatalf("own claim reads %s", got)
	}
	if again, err := CreateClaim(name); !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(again)
		t.Fatalf("second create: %v", err)
	}
	// A group owner: an unelevated token may assign no group as owner, so
	// the comparison is checked with the Administrators group itself.
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	if got := claimOwnerOf(admins, user.User.Sid); got != ClaimForeign {
		t.Fatalf("an Administrators-owned claim reads %s", got)
	}
}
