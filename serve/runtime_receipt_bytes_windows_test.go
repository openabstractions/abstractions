package main

import (
	"bytes"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The receipt files under testdata/provider-predecessor were written by the
// receipt code of 0.9.0 and preview .4 for the fixture below.

// goldenProviderPredecessor is the receipt the 0.9.0 and preview .4 cores
// read: every receipt key, in the order they wrote it.
func goldenProviderPredecessor(t *testing.T, stores, image string) oasetup.ProviderInstallPredecessor {
	t.Helper()
	p := oasetup.ProviderInstallPredecessor{ProviderInstallHead: oasetup.ProviderInstallHead{Schema: 1, Scope: "machine", Installer: oasetup.ProcessIdentity{PID: 7, Created: 9}, Begun: time.Unix(1, 5).UTC(),
		Old:      oasetup.ProviderInstallProduct{Code: providerOldProductCode, Version: "0.8.1", Root: `C:\Program Files\OpenAbstractions`},
		Incoming: oasetup.ProviderInstallProduct{Code: providerNewProductCode, Version: "0.9.0", Root: `C:\Program Files\OpenAbstractions`}},
		Runtime: oasetup.InstalledRuntimeFile{Key: "fixture-file-id", Created: 42}}
	p.Features = fixtureFeatures(stores, image)
	return p
}

// fixtureFeatures gives the component table's receipt features, in its
// order, the states given.
func fixtureFeatures(states ...string) map[string]string {
	out := map[string]string{}
	for i, f := range oasetup.ReceiptFeatures {
		out[f.Provider] = states[i]
	}
	return out
}

func fixtureRoster(installed ...bool) map[string]bool {
	out := map[string]bool{}
	for i, f := range oasetup.ReceiptFeatures {
		out[f.Provider] = installed[i]
	}
	return out
}

func TestProviderPredecessorReceiptKeepsItsPublishedBytes(t *testing.T) {
	for _, c := range []struct{ file, stores, image string }{
		{"stores-only.json", oasetup.FeatureInstalled, oasetup.FeatureAbsent},
		{"both.json", oasetup.FeatureInstalled, oasetup.FeatureInstalled},
	} {
		if len(oasetup.ReceiptFeatures) != 2 {
			t.Fatalf("receipt features %v: the published receipt has two", oasetup.ReceiptFeatures)
		}
		golden := filepath.Join("testdata", "provider-predecessor", c.file)
		p := goldenProviderPredecessor(t, c.stores, c.image)
		var buf bytes.Buffer
		if err := oasetup.WriteProviderPredecessor(oasetup.ExclusionEnv{Write: func(_, _ string, data []byte) error { buf.Write(data); return nil }}, "unused", p); err != nil {
			t.Fatalf("%s: write refused: %v", c.file, err)
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf.Bytes(), want) {
			t.Fatalf("%s: receipt bytes changed:\n got %s\nwant %s", c.file, buf.Bytes(), want)
		}
		back, err := oasetup.DecodeProviderPredecessor(want)
		if err != nil {
			t.Fatalf("%s: published receipt no longer reads: %v", c.file, err)
		}
		if roster := back.InstalledRoster(); !maps.Equal(roster, fixtureRoster(c.stores == oasetup.FeatureInstalled, c.image == oasetup.FeatureInstalled)) {
			t.Fatalf("%s: read back as %v", c.file, roster)
		}
	}
}
