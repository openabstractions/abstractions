package main

import (
	"bytes"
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
func goldenProviderPredecessor(t *testing.T, stores, image string) providerInstallPredecessor {
	t.Helper()
	p := providerInstallPredecessor{providerInstallHead: providerInstallHead{Schema: 1, Scope: "machine", Installer: processIdentity{PID: 7, Created: 9}, Begun: time.Unix(1, 5).UTC(),
		Old:      providerInstallProduct{providerOldProductCode, "0.8.1", `C:\Program Files\OpenAbstractions`},
		Incoming: providerInstallProduct{providerNewProductCode, "0.9.0", `C:\Program Files\OpenAbstractions`}},
		Runtime: installedRuntimeFile{Key: "fixture-file-id", Created: 42}}
	p.Features = fixtureFeatures(stores, image)
	return p
}

// fixtureFeatures gives the component table's receipt features, in its
// order, the states given.
func fixtureFeatures(states ...string) map[string]string {
	out := map[string]string{}
	for i, f := range receiptFeatures {
		out[f.Provider] = states[i]
	}
	return out
}

func fixtureRoster(installed ...bool) map[string]bool {
	out := map[string]bool{}
	for i, f := range receiptFeatures {
		out[f.Provider] = installed[i]
	}
	return out
}

func TestProviderPredecessorReceiptKeepsItsPublishedBytes(t *testing.T) {
	for _, c := range []struct{ file, stores, image string }{
		{"stores-only.json", featureInstalled, featureAbsent},
		{"both.json", featureInstalled, featureInstalled},
	} {
		if len(receiptFeatures) != 2 {
			t.Fatalf("receipt features %v: the published receipt has two", receiptFeatures)
		}
		golden := filepath.Join("testdata", "provider-predecessor", c.file)
		p := goldenProviderPredecessor(t, c.stores, c.image)
		var buf bytes.Buffer
		if err := writeProviderPredecessor(exclusionEnv{write: func(_, _ string, data []byte) error { buf.Write(data); return nil }}, "unused", p); err != nil {
			t.Fatalf("%s: write refused: %v", c.file, err)
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf.Bytes(), want) {
			t.Fatalf("%s: receipt bytes changed:\n got %s\nwant %s", c.file, buf.Bytes(), want)
		}
		back, err := decodeProviderPredecessor(want)
		if err != nil {
			t.Fatalf("%s: published receipt no longer reads: %v", c.file, err)
		}
		if roster := back.installedRoster(); !maps.Equal(roster, fixtureRoster(c.stores == featureInstalled, c.image == featureInstalled)) {
			t.Fatalf("%s: read back as %v", c.file, roster)
		}
	}
}
