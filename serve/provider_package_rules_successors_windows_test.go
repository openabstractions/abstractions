//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rightslib "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func personRuleEdit(by rwire.Subject, permit bool) rightslib.RuleEdit {
	return rightslib.RuleEdit{Permit: &permit, By: by, Why: "test"}
}

// Two packages each take one facet of the model host: both programs get the
// person's Block and permit on the old program, whichever comes first, the
// old program keeps no rule once its last facet went, a repeated pass
// changes nothing, and a later change on one package's rule stands.
func TestEveryPackageTakingAFacetGetsTheOldProgramsRules(t *testing.T) {
	for _, order := range []string{"chat first", "pictures first"} {
		t.Run(order, func(t *testing.T) {
			c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
			rights, policy := c.run.f.a.rights, c.run.f.a.rights.policy
			const use, see = "example.service/use", "example.service/see"
			for _, action := range []string{use, see} {
				if err := policy.RegisterAction(action); err != nil {
					t.Fatal(err)
				}
			}
			old := identity.NormalizeSubjectProgram(c.old)
			chat := identity.NormalizeSubjectProgram(filepath.Join(c.tools, "engines", "llamacpp", "llamacpp-provider.exe"))
			pictures := identity.NormalizeSubjectProgram(filepath.Join(c.tools, "engines", "sdcpp", "sdcpp-provider.exe"))
			if err := policy.Set(c.subject(old), use, "*", false); err != nil {
				t.Fatal(err)
			}
			if err := policy.Set(c.subject(old), see, "*", true); err != nil {
				t.Fatal(err)
			}
			canonical := []providerFile{
				{RegistrationKey: old, Declaration: providerDeclaration{Name: "modelhost"}},
				{RegistrationKey: old, Declaration: providerDeclaration{Name: "modelhost-media"}},
			}
			candidates := []takeover{
				{key: old, old: old, facet: registration.FacetReference{Name: "modelhost"}},
				{key: old, old: old, facet: registration.FacetReference{Name: "modelhost-media"}},
			}
			targets := []string{chat, pictures}
			if order == "pictures first" {
				candidates[0], candidates[1] = candidates[1], candidates[0]
				targets[0], targets[1] = targets[1], targets[0]
			}
			pass := func() {
				t.Helper()
				for i, stays := range takeoverSourcesStay(canonical, candidates) {
					if err := rights.movePackageRules(t.Context(), old, targets[i], stays); err != nil {
						t.Fatal(err)
					}
				}
			}
			pass()
			for _, program := range []string{chat, pictures} {
				if r := policy.ReadRule(c.subject(program), use, "*"); r.Record == nil || r.Record.Rule.Permit {
					t.Fatalf("the Block does not hold for %s: %+v", program, r)
				}
				if r := policy.ReadRule(c.subject(program), see, "*"); r.Record == nil || !r.Record.Rule.Permit {
					t.Fatalf("the permit does not hold for %s: %+v", program, r)
				}
			}
			for _, action := range []string{use, see} {
				if r := policy.ReadRule(c.subject(old), action, "*"); r.Outcome != rwire.RuleReadOutcomeUnknown {
					t.Fatalf("the old program keeps a rule after its last facet: %+v", r)
				}
			}
			c.setByPerson(t, chat, use, "*", true)
			before, err := policy.OperatorSnapshot()
			if err != nil {
				t.Fatal(err)
			}
			// The old registration is gone: a repeated pass sees no source.
			pass()
			canonical = append(canonical, providerFile{RegistrationKey: old, Declaration: providerDeclaration{Name: "modelhost-video"}})
			pass()
			after, err := policy.OperatorSnapshot()
			if err != nil {
				t.Fatal(err)
			}
			if len(after.Rules) != len(before.Rules) {
				t.Fatalf("a repeated pass changed the rules: %d then %d", len(before.Rules), len(after.Rules))
			}
			if r := policy.ReadRule(c.subject(chat), use, "*"); r.Record == nil || !r.Record.Rule.Permit {
				t.Fatalf("the person's later Allow on the chat package was overwritten: %+v", r)
			}
		})
	}
}

// A copy pass with the old program's rules still in place keeps a later
// change on the package's rule and writes nothing the second time.
func TestACopiedRuleKeepsTheLaterChange(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
	rights, policy := c.run.f.a.rights, c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	old := identity.NormalizeSubjectProgram(c.old)
	pictures := identity.NormalizeSubjectProgram(filepath.Join(c.tools, "engines", "sdcpp", "sdcpp-provider.exe"))
	c.setByPerson(t, old, use, "*", false)
	if err := rights.movePackageRules(t.Context(), old, pictures, true); err != nil {
		t.Fatal(err)
	}
	if r := policy.ReadRule(c.subject(old), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the copy took the old program's Block: %+v", r)
	}
	if r := policy.ReadRule(c.subject(pictures), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the copy gave no Block: %+v", r)
	}
	c.setByPerson(t, pictures, use, "*", true)
	if err := rights.movePackageRules(t.Context(), old, pictures, true); err != nil {
		t.Fatal(err)
	}
	if r := policy.ReadRule(c.subject(pictures), use, "*"); r.Record == nil || !r.Record.Rule.Permit {
		t.Fatalf("the next copy overwrote the person's later Allow: %+v", r)
	}
}

// The runtime's own later permit for a new package gives way to the
// person's earlier Block on the old program.
func TestACopyGivesTheBlockOverTheAutomaticPermit(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
	rights, policy := c.run.f.a.rights, c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	old := identity.NormalizeSubjectProgram(c.old)
	pictures := identity.NormalizeSubjectProgram(filepath.Join(c.tools, "engines", "sdcpp", "sdcpp-provider.exe"))
	c.setByPerson(t, old, use, "*", false)
	c.setBy(t, rights.self(), pictures, use, "*", true)
	if err := rights.movePackageRules(t.Context(), old, pictures, true); err != nil {
		t.Fatal(err)
	}
	if r := policy.ReadRule(c.subject(pictures), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the automatic permit stood over the person's Block: %+v", r)
	}
}

// setByPerson sets a rule as the Panel would, with a setter other than the
// runtime.
func (c *carriedTakeover) setByPerson(t *testing.T, program, action, resource string, permit bool) {
	t.Helper()
	c.setBy(t, c.subject(filepath.Join(c.tools, "panel.exe")), program, action, resource, permit)
}

func (c *carriedTakeover) setBy(t *testing.T, by rwire.Subject, program, action, resource string, permit bool) {
	t.Helper()
	policy := c.run.f.a.rights.policy
	snapshot, err := policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	edit, err := policy.ChangeRule(snapshot.Revision, c.subject(program), action, resource,
		personRuleEdit(by, permit), func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("set %s %s for %s: %+v %v", action, resource, program, edit, err)
	}
}

// One old registration holds chat and pictures; two package roots each
// declare one. A copy that fails keeps the last facet and every rule with
// the old program; the next pass gives both packages the person's Block.
func TestTwoPackagesTakeOverOneRegistration(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true, func(text string) string {
		start := strings.Index(text, `"providers": [`)
		start += strings.IndexByte(text[start:], '{')
		first := jsonObjectAt(t, text, start)
		media := strings.Replace(strings.Replace(first, `"name": "modelhost"`, `"name": "modelhost-media"`, 1),
			`"endpoint": "configured-native"`, `"endpoint": "configured-media"`, 1)
		text = text[:start] + first + ",\n" + media + text[start+len(first):]
		source := `{"facet": {"Kind": "provider", "Name": "modelhost"}, "source": "operator", "pending": true}`
		return strings.Replace(text, `"facet_sources": [`, `"facet_sources": [`+strings.Replace(source, `"modelhost"`, `"modelhost-media"`, 1)+",", 1)
	})
	row, _ := programRegistrationNow(c.run.d, c.old)
	if len(row.Spec.Providers) != 2 {
		t.Fatalf("the old registration does not hold two facets: %+v", row.Spec.Providers)
	}
	root := filepath.Join(c.tools, enginePackagesDir, "sdcpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	pictures := filepath.Join(root, "sdcpp-provider.exe")
	copyProgram(t, testProgram(t), pictures)
	var facet registration.ProviderFacet
	for _, f := range row.Spec.Providers {
		if f.Name == "modelhost-media" {
			facet = f
		}
	}
	spec := registration.RegistrationSpec{Program: "sdcpp-provider.exe", Providers: []registration.ProviderFacet{facet}}
	encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	standingPackageImage = func(candidate string, _ bool) bool {
		return identity.SamePathName(candidate, c.program) || identity.SamePathName(candidate, pictures)
	}
	integrationMachineCheck = func(image string) error {
		if identity.SamePathName(image, c.program) || identity.SamePathName(image, pictures) {
			return nil
		}
		return errors.New("not a package")
	}
	policy := c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	old := identity.NormalizeSubjectProgram(c.old)
	c.setByPerson(t, old, use, "*", false)
	failing := true
	c.p.takeoverRules = func(ctx context.Context, from, to string, sourceStays bool) error {
		if failing && sourceStays {
			return errors.New("the rights store cannot be written")
		}
		return c.run.f.a.rights.movePackageRules(ctx, from, to, sourceStays)
	}
	c.p.takePackageNamesOver(t.Context())
	if r := policy.ReadRule(c.subject(old), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the old program lost its Block while a copy failed: %+v", r)
	}
	if row, ok := programRegistrationNow(c.run.d, c.old); !ok || len(row.Spec.Providers) == 0 {
		t.Fatalf("the old registration lost its last facet while a copy failed: %+v %v", row, ok)
	}
	failing = false
	for i := 0; i < 2; i++ {
		c.p.takePackageNamesOver(t.Context())
	}
	for _, program := range []string{c.program, pictures} {
		if r := policy.ReadRule(c.subject(program), use, "*"); r.Record == nil || r.Record.Rule.Permit {
			t.Fatalf("the Block does not hold for %s: %+v", program, r)
		}
	}
	if _, ok := programRegistrationNow(c.run.d, c.old); ok {
		t.Fatal("the old registration stayed after both facets were taken")
	}
	if r := policy.ReadRule(c.subject(old), use, "*"); r.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the old program keeps a rule after its last facet: %+v", r)
	}
}

// jsonObjectAt is the JSON object that starts at the first '{' at or after
// i in text.
func jsonObjectAt(t *testing.T, text string, i int) string {
	t.Helper()
	start := strings.IndexByte(text[i:], '{') + i
	depth, quoted, escaped := 0, false, false
	for j := start; j < len(text); j++ {
		switch ch := text[j]; {
		case escaped:
			escaped = false
		case quoted && ch == '\\':
			escaped = true
		case ch == '"':
			quoted = !quoted
		case quoted:
		case ch == '{':
			depth++
		case ch == '}':
			depth--
			if depth == 0 {
				return text[start : j+1]
			}
		}
	}
	t.Fatal("no JSON object")
	return ""
}
