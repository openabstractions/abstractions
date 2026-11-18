package main

import (
	"context"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestOwnRegistrationNamingItsRevisionKeepsTheTurnedOffState: a program's
// own registration keeps the state the person chose, signed or unsigned, also
// when it names the entry's revision; another revision answers conflict.
func TestOwnRegistrationNamingItsRevisionKeepsTheTurnedOffState(t *testing.T) {
	for _, signed := range []bool{true, false} {
		name := map[bool]string{true: "signed", false: "unsigned"}[signed]
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			d := registration1459Directory(t, t.TempDir())
			v, f := registration1459File(t, "turned-off", registration1459Program("turned-off.exe"), "Turned off")
			if !signed {
				f.Source.Code, f.Source.Proof = identity.Code{}, identity.ProofUnsigned
				f.Image, f.ImageSize = strings.Repeat("ab", 32), 4096
			}
			first := d.publishApplicationV3(ctx, v, f, "self", "")
			if first.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("registration: %+v", first)
			}
			off := d.changeApplicationV3(ctx, api.Subject{Account: "account", Program: "operator"}, v.Name, first.Revision, "disabled")
			if off.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("turning the app off: %+v", off)
			}
			// The program's next version: a changed manifest under the same
			// signer, or a new unsigned image at the same place.
			next, nextFile := v, f
			if signed {
				next, nextFile = registration1459File(t, "turned-off", registration1459Program("turned-off.exe"), "Turned off, next version")
			} else {
				nextFile.Image = strings.Repeat("cd", 32)
			}
			if out := d.publishApplicationV3(ctx, next, nextFile, "self", off.Revision); out.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("registration naming its revision: %+v", out)
			}
			d.mu.Lock()
			state := d.v3.entries[v.Name].State
			d.mu.Unlock()
			if state != "disabled" {
				t.Fatalf("turned-off app after its own registration is %q, want disabled", state)
			}
			if out := d.publishApplicationV3(ctx, next, nextFile, "self", strings.Repeat("0", 48)); out.Outcome != wire.ApplicationOutcomeConflict {
				t.Fatalf("registration naming another revision: %+v, want conflict", out)
			}
		})
	}
}
