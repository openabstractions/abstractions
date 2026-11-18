package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Engine ruling 2026-11-30, test 31: testdata/test31 holds the provider
// registry and rights policy the exact 0.8.0 and 0.8.1 runtimes wrote for
// Setup's picture store (testdata/test31/rights_producer_test.go):
// inventory.provide allowed by their own store rule step, then denied,
// removed, expired, or given to another program by a Panel edit. This
// runtime opens each state as an upgrade does and runs its own store rule
// step. The picture store's registration and every inventory.provide rule
// stay as the old runtime left them. The account and folders move to this
// test's; every other byte is the old runtime's. The records name the
// producing account by the fixed placeholder SID the test maps to its own.
func TestOldStoreRightsSurviveTheRuntimeRuleStep(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the 0.8.0 and 0.8.1 records are the Windows runtimes'; they name Windows paths")
	}
	probe := testRights(t, t.TempDir())
	owner, operators := probe.owner, filepath.Dir(probe.operators[0])
	probe.close()
	for _, version := range []string{"0.8.0", "0.8.1"} {
		for _, variant := range []string{"allowed", "denied", "removed", "expired", "other-program"} {
			t.Run(version+"/"+variant, func(t *testing.T) {
				folder := filepath.Join("testdata", "test31", version, variant)
				var receipt struct {
					Version, Root, Account, Program, Other, State, Providers, Operators, Read string
				}
				raw, err := os.ReadFile(filepath.Join(folder, "receipt.json"))
				if err == nil {
					err = json.Unmarshal(raw, &receipt)
				}
				if err != nil || receipt.Version != version {
					t.Fatalf("receipt: %+v %v", receipt, err)
				}
				// Policy rules stay sorted by subject program. The old root sorted
				// after the old operator programs, and this root keeps that order.
				root, err := os.MkdirTemp(filepath.Dir(filepath.Dir(operators)), "zz-test31-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(root) })
				if (receipt.Operators < receipt.Root) != (operators < root) {
					t.Fatalf("this test's folders sort differently from the producer's: %s, %s", operators, root)
				}
				state, providersDir := filepath.Join(root, "state"), filepath.Join(root, "providers")
				moves := [][2]string{{receipt.State, state}, {receipt.Providers, providersDir},
					{receipt.Operators, operators}, {receipt.Root, root}, {receipt.Account, owner}}
				relocate := func(from, to string) {
					err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
						if err != nil || entry.IsDir() {
							return err
						}
						data, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						for _, move := range moves {
							data = bytes.ReplaceAll(data, test31JSON(t, move[0]), test31JSON(t, move[1]))
						}
						rel, _ := filepath.Rel(from, path)
						target := filepath.Join(to, rel)
						if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
							return err
						}
						return os.WriteFile(target, data, 0o600)
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				relocate(filepath.Join(folder, "state"), state)
				relocate(filepath.Join(folder, "providers"), providersDir)
				move := func(path string) string {
					for _, m := range moves {
						if rel, err := filepath.Rel(m[0], path); err == nil && filepath.IsLocal(rel) {
							return filepath.Join(m[1], rel)
						}
					}
					return path
				}
				program, other := move(receipt.Program), move(receipt.Other)
				for _, image := range []string{program, other} {
					if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(image, []byte("inert image"), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				// The runtime opens the old policy and installs this version's actions.
				r := testRights(t, state)
				t.Cleanup(r.close)
				if err := r.install([]string{ActionProviderManage, resourceservice.ActionHold, resourceservice.LendAction},
					[]installationRule{{ActionProviderManage, "account"}}); err != nil {
					t.Fatal(err)
				}
				if err := r.install([]string{ActionProviderManage, ActionInventoryProvide}, nil); err != nil {
					t.Fatal(err)
				}
				p := &runtimeProviders{dir: providersDir, disabledPath: filepath.Join(root, "disabled.json"),
					supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
					report: func(err error) { t.Errorf("provider: %v", err) }}
				files, _, err := p.read()
				if err != nil || !slices.ContainsFunc(files, func(f providerFile) bool {
					return f.Declaration.Name == "oa-setup-picture" && filepath.Clean(f.Declaration.Program) == program &&
						slices.Equal(f.Declaration.Resources, []string{ResourceStore("oa-picture")})
				}) {
					t.Fatalf("this runtime lost the %s picture-store registration: %+v %v", version, files, err)
				}
				resource := ResourceStore("oa-picture")
				subjects := []rwire.Subject{{Account: owner, Program: program}, {Account: owner, Program: other}}
				read := func() []rwire.RuleRead {
					var out []rwire.RuleRead
					for _, subject := range subjects {
						out = append(out, r.policy.ReadRule(subject, ActionInventoryProvide, resource))
					}
					return out
				}
				before := read()
				if before[0].Outcome.String() != receipt.Read {
					t.Fatalf("this runtime reads the %s %s rule as %s; the old runtime read %s", version, variant,
						before[0].Outcome, receipt.Read)
				}
				operator := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: r}, providers: p,
					report: func(err error) { t.Errorf("operator: %v", err) }}
				writeStoreRules(operator, p)()
				after := read()
				for i := range subjects {
					if after[i].Outcome != before[i].Outcome || !reflect.DeepEqual(after[i].Record, before[i].Record) {
						t.Fatalf("the rule step changed %s's %s rule: %+v, was %+v", variant, subjects[i].Program, after[i], before[i])
					}
				}
				if variant == "allowed" || variant == "other-program" {
					if after[0].Outcome != rwire.RuleReadOutcomeFound || !after[0].Record.Rule.Permit {
						t.Fatalf("the picture store lost its inventory.provide permit: %+v", after[0])
					}
				}
			})
		}
	}
}

func test31JSON(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw[1 : len(raw)-1]
}
