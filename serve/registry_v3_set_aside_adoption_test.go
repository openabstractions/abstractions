package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// A readable set-aside item keeps every Allow: the host that reads whole
// is published, the adoption of host bindings waits, and it runs once the item is
// gone.
func TestHostPermissionAdoptionWaitsWhileAnItemIsSetAside(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	serving, gone := inference.ResourceHost(entry.Name), inference.ResourceHost("not-serving")
	for _, resource := range []string{serving, gone} {
		if err := r.policy.Set(r.self(), action, resource, true); err != nil {
			t.Fatal(err)
		}
	}
	p.hostBindings = &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	d.hostBindingOwner.Store(p)
	item, err := setAsideItem(setAsideFolder(d.v3.dir), setAsideMeta{Kind: "file", Name: "stray.bin", Reason: "applications@3: unexpected retained entry"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	//unchecked: the held adoption reports its wait; the view is what counts
	p.reconcileHostBindings(ctx, true)
	if p.hostBindings.adopted {
		t.Fatal("the host bindings were adopted while an item was set aside")
	}
	if published := p.hostBindings.current.Load(); published == nil || !published.view[entry.Name].serving {
		t.Fatal("the host that reads whole is not in the published view while an item is set aside")
	}
	kept, err := os.ReadFile(r.path)
	if err != nil || !bytes.Contains(kept, []byte(serving)) || !bytes.Contains(kept, []byte(gone)) {
		t.Fatalf("an Allow was lost while an item was set aside: %v", err)
	}
	closeSetAsideItem(item)
	d.v3.loadHoldsLocked()
	//unchecked: adoption is read back below
	p.reconcileHostBindings(ctx, false)
	if !p.hostBindings.adopted {
		t.Fatal("the adoption did not run once the item was gone")
	}
}

// A set-aside item whose own description cannot be read leaves the provider
// read complete: the host that reads whole keeps serving, and new offers and
// the adoption of host bindings wait.
func TestAnUnreadableSetAsideDescriptionKeepsTheProviderReadComplete(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	p, d, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	item, err := setAsideItem(setAsideFolder(d.v3.dir), setAsideMeta{Kind: "file", Name: "fixture"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item, setAsideMetaFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.v3.loadHoldsLocked()
	if d.v3.holds.incomplete || !d.v3.holds.unknown || !d.v3.holds.setAside {
		t.Fatalf("holds %+v, want an unknown item that leaves the view complete", d.v3.holds)
	}
	var evidence providerReadEvidence
	files, _, _, err := p.readDirectoryDeclarations(ctx, d, false, &evidence, true)
	if err != nil || evidence.incomplete {
		t.Fatalf("the provider read was incomplete: %v", err)
	}
	if !slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == entry.Name }) {
		t.Fatal("the host that reads whole is not listed")
	}
	if !evidence.setAside {
		t.Fatal("the adoption of host bindings would not wait for the unknown item")
	}
}
