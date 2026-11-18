package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The runtime's permission words read who set up a hosted DeepSeek from its
// stored declared_by: the person (operator) reads "DeepSeek", a kept app's
// program reads it in that app, and any other program in an unknown app.
// The stored and listed declared_by stay as published.
func TestHostedServiceWordsFollowWhoSetItUp(t *testing.T) {
	b, err := hostedcatalogue.Select("deepseek")
	if err != nil {
		t.Fatal(err)
	}
	rights := testRights(t, t.TempDir())
	if err := rights.install([]string{inference.ActionHostManage}, []installationRule{{inference.ActionHostManage, credentials.ResourceAccount}}); err != nil {
		t.Fatal(err)
	}
	proxy := filepath.Join(t.TempDir(), "proxy.exe")
	for _, c := range []struct{ declaredBy, want string }{
		{declaredByOperator, "DeepSeek"},
		{proxy, "DeepSeek in the app Proxy"},
		{filepath.Join(t.TempDir(), "gone.exe"), "DeepSeek in an unknown app"},
	} {
		p := &runtimeProviders{dir: t.TempDir(), supervisors: map[string]*providerSupervisor{}, report: func(err error) { t.Log(err) },
			applicationForProgram: func(_ context.Context, program string) (string, error) {
				if program == proxy {
					return "proxy", nil
				}
				return "", nil
			}}
		entry := iwire.HostEntry{Name: "deepseek", Hosted: true, Kind: b.Kind, Base: b.Base, Credential: b.Credential, Profiles: []string{"chat"}}
		raw, err := json.Marshal(newHostFile(entry, c.declaredBy))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p.dir, "deepseek.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		r := &runtimeRights{sourceRegistrations: p.sourceRegistrations, sourceAppTitles: func(context.Context, func(error)) product.AppTitles {
			return product.AppTitles{ByName: func(name string) string { return map[string]string{"proxy": "Proxy"}[name] }}
		}}
		if words := r.sourceTitle(t.Context(), "deepseek"); words != c.want {
			t.Errorf("declared by %q reads %q, want %q", c.declaredBy, words, c.want)
		}
		// A client of the published operator@1 still reads the stored value.
		ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		o := &inferenceOperator{dir: t.TempDir(), credentials: &runtimeCredentials{runtimeRights: rights}, providers: p, router: router.New(), ceilings: ceilings, report: p.report}
		list := o.Hosts(context.Background(), inference.Subject{Account: rights.owner, Program: rights.operators[0]})
		if list.Outcome != iwire.ListOutcomePage || len(list.Hosts) != 1 || list.Hosts[0].Entry.DeclaredBy != c.declaredBy {
			t.Errorf("operator@1 lists declared_by %+v, want %q", list.Hosts, c.declaredBy)
		}
	}
}
