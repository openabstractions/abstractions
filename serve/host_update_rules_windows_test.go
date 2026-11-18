package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// hostUpdateRun enrolls the app whose manifests are in folder, with an
// agent_host resolved under a folder of its own, and a person's Allow and No
// that name the host's file.
func hostUpdateRun(t *testing.T, folder string) (*selfRegisteredRun, wire.ApplicationDescriptor, *registrationwire.AgentHost, string, rwire.Subject, rwire.Subject) {
	t.Helper()
	_, user, _ := movedInstall(t)
	run := agent1478Fixture(t)
	hosts := t.TempDir()
	path, proven := agentHostPath, agentHostProven
	agentHostPath = func(declared string) (string, bool) { return filepath.Join(hosts, filepath.FromSlash(declared)), true }
	agentHostProven = func(context.Context, string, *registrationwire.AgentHost) bool { return true }
	t.Cleanup(func() { agentHostPath, agentHostProven = path, proven })
	v, _ := enrollV3(t, run, folder, filepath.Join(user, "provider.exe"))
	r := run.f.a.rights
	r.applications = run.d
	host := run.d.keptAgentHostForTest(v.Name)
	if host == nil {
		t.Fatal("the app declares no host")
	}
	program, _ := agentHostPath(host.Program)
	const action = "oa.test/open"
	if err := r.policy.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	allowed := rwire.Subject{Account: r.owner, Program: `C:\Users\person\AppData\Local\Programs\Sketch\sketch.exe`}
	refused := rwire.Subject{Account: r.owner, Program: `C:\Users\person\AppData\Local\Programs\Notes\notes.exe`}
	for _, s := range []struct {
		who    rwire.Subject
		permit bool
	}{{allowed, true}, {refused, false}} {
		if err := r.policy.Set(s.who, action, "program:"+program, s.permit); err != nil {
			t.Fatal(err)
		}
	}
	return run, v, host, program, allowed, refused
}

// nextVersion is host at its next version's path; the earlier file is gone,
// as after an ordinary update.
func nextVersion(host *registrationwire.AgentHost) (*registrationwire.AgentHost, string) {
	next := *host
	next.Program = strings.Replace(host.Program, "/", "/next/", 1)
	to, _ := agentHostPath(next.Program)
	return &next, to
}

func carriedRule(r *runtimeRights, who rwire.Subject, to string) (found, permit bool) {
	got := r.policy.ReadRule(who, "oa.test/open", "program:"+to)
	return got.Outcome == rwire.RuleReadOutcomeFound && got.Record != nil, got.Record != nil && got.Record.Rule.Permit
}

// An ordinary update of the agent host of OpenAbstractions for Claude,
// Codex and OpenCode, as preview .38 and 0.9.0 declare it, keeps every
// permission that names the host without a question.
func TestOrdinaryHostUpdateKeepsEveryPermission(t *testing.T) {
	for _, c := range []struct{ name, folder string }{
		{"Claude .38", privateInput(t, "..", "adopters", "claude", "manifest")},
		{"Codex .38", privateInput(t, "..", "adopters", "codex", "manifest")},
		{"OpenCode .38", privateInput(t, "..", "adopters", "opencode", "integration", "manifest")},
		{"OpenCode 0.9.0", filepath.Join("testdata", "update-carry-090", "opencode-090")},
	} {
		t.Run(c.name, func(t *testing.T) {
			run, v, host, _, allowed, refused := hostUpdateRun(t, c.folder)
			r := run.f.a.rights
			next, to := nextVersion(host)
			r.agentHostCarried(run.ctx, agentHostCarry{name: v.Name, before: host, after: next})
			if found, permit := carriedRule(r, allowed, to); !found || !permit {
				t.Fatal("the Allow did not follow the host to its next version")
			}
			if found, permit := carriedRule(r, refused, to); !found || permit {
				t.Fatal("the No did not follow the host to its next version")
			}
			if open := run.f.a.book.List(true); len(open) != 0 {
				t.Fatal("the update asked the person", open[0].Key)
			}
		})
	}
}

// A host file another registered app declares as its own carries no Allow
// to the next version; a No carries.
func TestHostFileAnotherAppDeclaresCarriesNoAllow(t *testing.T) {
	run, v, host, _, allowed, refused := hostUpdateRun(t, privateInput(t, "..", "adopters", "claude", "manifest"))
	r := run.f.a.rights
	machine, _, _ := movedInstall(t)
	folder := t.TempDir()
	for _, name := range []string{"application-manifest.json", "panel-manifest.json"} {
		src := filepath.Join("testdata", "agent-helpers", "oa-codex-integration", name)
		if name == "panel-manifest.json" {
			src = privateInput(t, "..", "adopters", "claude", "manifest", "panel-manifest.json")
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		raw = []byte(strings.Replace(string(raw), `"oa-claude-integration"`, `"oa-codex-integration"`, 1))
		if err := os.WriteFile(filepath.Join(folder, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other, of := updateCarryFile(t, folder, filepath.Join(machine, "picture.exe"))
	if out := run.d.publishApplicationV3(run.ctx, other, of, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("second app: %+v", out)
	}
	next, to := nextVersion(host)
	r.agentHostCarried(run.ctx, agentHostCarry{name: v.Name, before: host, after: next})
	if found, _ := carriedRule(r, allowed, to); found {
		t.Fatal("an Allow on a file another app declares followed the host")
	}
	if found, permit := carriedRule(r, refused, to); !found || permit {
		t.Fatal("the No did not follow the host")
	}
}

// An earlier host file that is still there and does not carry the signer
// the app declared carries no Allow; a No carries.
func TestUnprovenEarlierHostFileCarriesNoAllow(t *testing.T) {
	run, v, host, from, allowed, refused := hostUpdateRun(t, privateInput(t, "..", "adopters", "claude", "manifest"))
	r := run.f.a.rights
	present := agentHostPresent
	agentHostPresent = func(path string) bool { return path == from }
	agentHostProven = func(_ context.Context, path string, _ *registrationwire.AgentHost) bool { return path != from }
	t.Cleanup(func() { agentHostPresent = present })
	next, to := nextVersion(host)
	r.agentHostCarried(run.ctx, agentHostCarry{name: v.Name, before: host, after: next})
	if found, _ := carriedRule(r, allowed, to); found {
		t.Fatal("an Allow followed from an unproven earlier file")
	}
	if found, permit := carriedRule(r, refused, to); !found || permit {
		t.Fatal("the No did not follow the host")
	}
}

// A new host file that is not proven carries no Allow; a No carries, so a
// person who refused is not asked again.
func TestUnprovenNextHostFileCarriesTheNo(t *testing.T) {
	run, v, host, _, allowed, refused := hostUpdateRun(t, privateInput(t, "..", "adopters", "claude", "manifest"))
	r := run.f.a.rights
	agentHostProven = func(context.Context, string, *registrationwire.AgentHost) bool { return false }
	next, to := nextVersion(host)
	r.agentHostCarried(run.ctx, agentHostCarry{name: v.Name, before: host, after: next})
	if found, _ := carriedRule(r, allowed, to); found {
		t.Fatal("an Allow followed to an unproven file")
	}
	if found, permit := carriedRule(r, refused, to); !found || permit {
		t.Fatal("the No did not follow the host")
	}
}

// After a proven move of the host, a person's No on the earlier path stays:
// a refused app is never asked again when the earlier file runs. The Allow
// on the earlier path goes.
func TestRefusedAppKeepsItsNoAfterItsHelperMoved(t *testing.T) {
	run, v, host, from, allowed, refused := hostUpdateRun(t, privateInput(t, "..", "adopters", "claude", "manifest"))
	r := run.f.a.rights
	next, to := nextVersion(host)
	r.agentHostCarried(run.ctx, agentHostCarry{name: v.Name, before: host, after: next})
	if found, permit := carriedRule(r, refused, to); !found || permit {
		t.Fatal("the No did not follow the host")
	}
	if found, permit := carriedRule(r, refused, from); !found || permit {
		t.Fatal("the No on the earlier path went")
	}
	if found, _ := carriedRule(r, allowed, from); found {
		t.Fatal("the Allow on the earlier path stayed")
	}
	if found, permit := carriedRule(r, allowed, to); !found || !permit {
		t.Fatal("the Allow did not follow the host")
	}
}
