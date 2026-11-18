package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// A runtime cut off in the middle of its saves starts again by itself. The
// test saves an Allow and a Block through the running runtime, stops it, puts
// in every record folder of its state what a cut-off save leaves (a staged
// copy beside its record, a record whose only copy is its staged one, an
// empty staged copy, a lock file of a gone process, an unknown file), and
// starts it again for each: the start is ready and the Allow and the Block
// read as before.
func TestAStartAfterCutOffSavesKeepsTheAccount(t *testing.T) {
	options, _ := isolatedRuntime(t)
	subject := rightsclient.Subject{Account: probeSelf().Account, Program: testProgram(t)}
	rules := map[string]bool{credentials.ResourceFor("cut-off-allow"): true, credentials.ResourceFor("cut-off-block"): false}
	withPolicy := func(t *testing.T, use func(context.Context, *rightsclient.Operator)) {
		stop := startRevokeRuntime(t, options)
		defer stop()
		if use == nil {
			return
		}
		ctx, cancel := testWaitContext(t, context.Background())
		defer cancel()
		policy, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
		if err != nil {
			t.Fatal(err)
		}
		use(ctx, policy)
	}
	withPolicy(t, func(ctx context.Context, policy *rightsclient.Operator) {
		for resource, permit := range rules {
			rule, err := policy.ReadRuleContext(ctx, subject, credentials.ActionApply, resource)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := policy.SetRuleContext(ctx, rule.Revision, rightsclient.PolicyRule{Subject: subject, Action: credentials.ActionApply, Resource: resource, Permit: permit}); err != nil {
				t.Fatal(err)
			}
		}
	})
	// Leftovers carry a time before this process started, as a cut-off
	// save of an earlier run does.
	earlier := processStarted.Add(-time.Second)
	put := func(t *testing.T, path string, b []byte) {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, earlier, earlier); err != nil {
			t.Fatal(err)
		}
	}
	records := func(t *testing.T) []string {
		var out []string
		err := filepath.WalkDir(options.stateDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && strings.HasSuffix(d.Name(), setAsideFolderSuffix) {
				return filepath.SkipDir
			}
			if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".json") {
				out = append(out, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out) == 0 {
			t.Fatal("the used account holds no records")
		}
		return out
	}
	kinds := map[string]func(t *testing.T){
		"a staged copy beside its record": func(t *testing.T) {
			for _, f := range records(t) {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				put(t, f+".4242.tmp", b)
			}
		},
		"a record whose only copy is its staged one": func(t *testing.T) {
			kept := map[string][]byte{}
			for _, f := range records(t) {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				if len(b) == 0 {
					continue
				}
				kept[f] = b
				put(t, f+".31.tmp", b)
				if err := os.Remove(f); err != nil {
					t.Fatal(err)
				}
			}
			// A missing record may be a removal on purpose: it stays
			// missing, and its leftover stays beside it.
			t.Cleanup(func() {
				for f := range kept {
					if _, err := os.Lstat(f + ".31.tmp"); err != nil {
						t.Errorf("the leftover of the missing %s did not stay: %v", f, err)
					}
				}
			})
		},
		"an empty staged copy": func(t *testing.T) {
			for _, f := range records(t) {
				put(t, f+".77.tmp", nil)
			}
		},
		"a lock file of a gone process": func(t *testing.T) {
			for _, f := range records(t) {
				if _, err := os.Lstat(f + ".lock"); err == nil {
					continue
				}
				put(t, f+".lock", nil)
			}
		},
		"an unknown file": func(t *testing.T) {
			seen := map[string]bool{}
			for _, f := range records(t) {
				if dir := filepath.Dir(f); !seen[dir] {
					seen[dir] = true
					put(t, filepath.Join(dir, "stray-cut-off.bin"), []byte("x"))
				}
			}
		},
	}
	for _, kind := range []string{"a staged copy beside its record", "an empty staged copy", "a lock file of a gone process", "an unknown file", "a record whose only copy is its staged one"} {
		t.Run(kind, func(t *testing.T) {
			kinds[kind](t)
			if kind == "a record whose only copy is its staged one" {
				// The records are gone: the start is ready, and the
				// rights store reports what it misses on its own.
				withPolicy(t, nil)
				return
			}
			withPolicy(t, func(ctx context.Context, policy *rightsclient.Operator) {
				for resource, permit := range rules {
					rule, err := policy.ReadRuleContext(ctx, subject, credentials.ActionApply, resource)
					if err != nil {
						t.Fatal(err)
					}
					if rule.Record == nil || rule.Record.Rule.Permit != permit {
						t.Fatalf("%s: the saved rule %v did not read as before (permit %t)", resource, rule.Record, permit)
					}
				}
			})
		})
	}
}

// A leftover never takes a record's place: beside a missing or a damaged
// record it stays and the record stays as it is; beside a whole record it goes.
func TestALeftoverNeverTakesARecordsPlace(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	dir := t.TempDir()
	whole := []byte(`{"rules":["before the reset"]}`)
	earlier := processStarted.Add(-time.Second)
	put := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(dir, name), earlier, earlier); err != nil {
			t.Fatal(err)
		}
	}
	put("decisions.json.11.tmp", whole)
	put("rights.json", []byte(`{"rul`))
	put("rights.json.12.tmp", whole)
	put("rights.json.13.tmp", whole)
	put("owner.json", whole)
	put("owner.json.14.tmp", whole)
	healStagedWrites(ctx, "fixture", dir)
	if _, err := os.Lstat(filepath.Join(dir, "decisions.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a leftover took the place of a missing record: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "rights.json")); err != nil || string(b) != `{"rul` {
		t.Fatalf("a leftover took the place of a damaged record: %q, %v", b, err)
	}
	for _, kept := range []string{"decisions.json.11.tmp", "rights.json.12.tmp", "rights.json.13.tmp"} {
		if _, err := os.Lstat(filepath.Join(dir, kept)); err != nil {
			t.Fatalf("the leftover %s was not kept: %v", kept, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "owner.json.14.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the leftover beside a whole record stayed: %v", err)
	}
}

// A factory reset on a PC that still holds an old rights leftover starts as
// a fresh account: rights is ready and empty, the leftover stays, and the
// first answer is saved.
func TestAFactoryResetBesideAnOldRightsLeftoverStartsFresh(t *testing.T) {
	options, _ := isolatedRuntime(t)
	subject := rightsclient.Subject{Account: probeSelf().Account, Program: testProgram(t)}
	resource := credentials.ResourceFor("after-reset")
	withRights := func(t *testing.T, use func(context.Context, *rightsclient.Operator)) {
		stop := startRevokeRuntime(t, options)
		defer stop()
		ctx, cancel := testWaitContext(t, context.Background())
		defer cancel()
		policy, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
		if err != nil {
			t.Fatal(err)
		}
		use(ctx, policy)
	}
	set := func(permit bool) func(context.Context, *rightsclient.Operator) {
		return func(ctx context.Context, policy *rightsclient.Operator) {
			rule, err := policy.ReadRuleContext(ctx, subject, credentials.ActionApply, resource)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := policy.SetRuleContext(ctx, rule.Revision, rightsclient.PolicyRule{Subject: subject, Action: credentials.ActionApply, Resource: resource, Permit: permit}); err != nil {
				t.Fatal(err)
			}
		}
	}
	withRights(t, set(false))
	// Each record the reset moves leaves an older leftover of its own
	// beside it, as a save cut off before the reset does.
	stamp := time.Now().UTC().Format(resetStampLayout)
	earlier := processStarted.Add(-time.Second)
	var leftovers []string
	for _, name := range []string{"rights/decisions.json", integrityRecordFile} {
		path := filepath.Join(options.stateDir, filepath.FromSlash(name))
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		leftover := path + ".31.tmp"
		if err := os.WriteFile(leftover, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(leftover, earlier, earlier); err != nil {
			t.Fatal(err)
		}
		leftovers = append(leftovers, leftover)
	}
	if err := moveSettings(t.Context(), fixedSettingsPaths(options.stateDir, ""), stamp, os.Rename, io.Discard); err != nil {
		t.Fatal(err)
	}
	withRights(t, func(ctx context.Context, policy *rightsclient.Operator) {
		rule, err := policy.ReadRuleContext(ctx, subject, credentials.ActionApply, resource)
		if err != nil {
			t.Fatal(err)
		}
		if rule.Record != nil {
			t.Fatalf("the Block from before the reset is in force: %+v", rule.Record)
		}
		set(true)(ctx, policy)
	})
	for _, leftover := range leftovers {
		if _, err := os.Lstat(leftover); err != nil {
			t.Errorf("the old leftover %s was not kept: %v", leftover, err)
		}
	}
	withRights(t, func(ctx context.Context, policy *rightsclient.Operator) {
		rule, err := policy.ReadRuleContext(ctx, subject, credentials.ActionApply, resource)
		if err != nil || rule.Record == nil || !rule.Record.Rule.Permit {
			t.Fatalf("the first answer after the reset was not saved: %+v, %v", rule.Record, err)
		}
	})
}
