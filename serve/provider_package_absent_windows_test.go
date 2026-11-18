//go:build windows

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// An update that removes modelhostd and installs no engine package keeps the
// model host an earlier version registered: across several runtime starts
// the registration, its models, recipes, words, waiting Keep and the removed
// program's Block stay as recorded, and no model file goes. Installing the
// package afterwards takes the same model host over with nothing asked.
func TestModelHostWaitsForItsPackageAcrossStarts(t *testing.T) {
	for _, record := range []string{"modelhost-waiting-0.9.0.json", "modelhost-waiting-0.9.1-23.json", "modelhost-waiting-0.9.1-24.json"} {
		t.Run(record, func(t *testing.T) {
			c := newCarriedTakeover(t, record, true)
			policy := c.run.f.a.rights.policy
			const use = "example.service/use"
			if err := policy.RegisterAction(use); err != nil {
				t.Fatal(err)
			}
			if err := policy.Set(c.subject(c.old), use, "*", false); err != nil {
				t.Fatal(err)
			}
			root := filepath.Dir(c.program)
			aside := filepath.Join(t.TempDir(), "llamacpp")
			if err := os.Rename(root, aside); err != nil {
				t.Fatal(err)
			}
			models := []string{filepath.Join(c.tools, "models", "gemma.gguf"), filepath.Join(c.run.state, "providers", "modelhost", "models", "qwen.gguf")}
			for _, m := range models {
				if err := os.MkdirAll(filepath.Dir(m), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(m, []byte("model"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before, ok := programRegistrationNow(c.run.d, c.old)
			if !ok {
				t.Fatal("the earlier version's registration is not read")
			}
			for start := 0; start < 3; start++ {
				if start > 0 {
					c.run.restart(t)
				}
				if err := c.p.adoptAtStartup(c.run.ctx); err != nil {
					t.Fatal(err)
				}
				if err := c.p.discoverProviderRegistrations(c.run.ctx, c.run.d, false); err != nil {
					t.Fatal(err)
				}
				now, ok := programRegistrationNow(c.run.d, c.old)
				if !ok {
					t.Fatalf("start %d dropped the registration of the removed program", start+1)
				}
				if now.State != before.State || !reflect.DeepEqual(now.Spec, before.Spec) {
					t.Fatalf("start %d changed the registration:\n%+v\nwant\n%+v", start+1, now, before)
				}
				if r := policy.ReadRule(c.subject(c.old), use, "*"); r.Record == nil || r.Record.Rule.Permit {
					t.Fatalf("start %d lost the removed program's Block: %+v", start+1, r)
				}
				for _, m := range models {
					if _, err := os.Stat(m); err != nil {
						t.Fatalf("start %d removed a model file: %v", start+1, err)
					}
				}
			}
			if q, found, err := c.run.f.a.book.ApplicationRecord(c.question); err != nil || !found || !q.Pending() {
				t.Fatalf("the Keep question does not wait while the package is absent: %+v %v %v", q, found, err)
			}

			if err := os.Rename(aside, root); err != nil {
				t.Fatal(err)
			}
			if !c.p.takePackageNamesOver(c.run.ctx) {
				t.Fatal("the package installed later did not take the model host over")
			}
			next := identity.NormalizeSubjectProgram(c.program)
			row, ok := programRegistrationNow(c.run.d, next)
			if !ok || len(row.Spec.Providers) != 1 || row.State != registration.StateEnabled {
				t.Fatalf("the model host at the package's program: %+v %v", row, ok)
			}
			got := row.Spec.Providers[0]
			if !slices.Equal(got.Models, c.before.Models) || len(got.Recipes) != len(c.before.Recipes) {
				t.Fatalf("models or recipes were lost: %+v %+v", got.Models, got.Recipes)
			}
			if r := policy.ReadRule(c.subject(c.program), use, "*"); r.Record == nil || r.Record.Rule.Permit {
				t.Fatalf("the Block did not follow to the package's program: %+v", r)
			}
			if q, found, err := c.run.f.a.book.ApplicationRecord(c.question); err != nil || found && q.Pending() {
				t.Fatalf("the Keep question still waits after the package came: %+v %v %v", q, found, err)
			}
		})
	}
}
