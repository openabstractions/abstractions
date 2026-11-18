package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testUpgradeProgramProof(t *testing.T, x *testExclusion) *upgradeProgramProof {
	t.Helper()
	owner := holderFor(41)
	begun := x.env.now().UTC()
	return &upgradeProgramProof{
		Version: 2, Scope: "user", Installer: owner, Mover: holderFor(42), Begun: begun,
		Record: upgradeAsideName(&upgradeExclusion{Installer: owner, Begun: begun}),
		Tools: "tools-key", Root: "root-key", Aside: "aside-key",
		Programs: map[string]upgradeProgramEntry{
			"openabstractions.exe": {Key: "program-key", Digest: "sha256:" + strings.Repeat("a", 64)},
		},
	}
}

func TestUpgradeProgramProofRejectsNoncanonicalRecords(t *testing.T) {
	proof := testUpgradeProgramProof(t, newTestExclusion(t))
	data, err := encodeUpgradeProgramProof(proof, proof.Scope, proof.Record)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeUpgradeProgramProof(data, proof.Scope, proof.Record)
	if err != nil || got.Committed || got.Programs["openabstractions.exe"] != proof.Programs["openabstractions.exe"] {
		t.Fatalf("read canonical program proof: %+v, %v", got, err)
	}

	cases := map[string][]byte{
		"missing committed":        bytes.Replace(data, []byte(`,"committed":false`), nil, 1),
		"missing process image":    bytes.Replace(data, []byte(`,"image":"C:\\Windows\\System32\\msiexec.exe"`), nil, 1),
		"duplicate field":          bytes.Replace(data, []byte(`"version":2`), []byte(`"version":2,"version":2`), 1),
		"wrong case":               bytes.Replace(data, []byte(`"root":`), []byte(`"Root":`), 1),
		"unexpected field":         bytes.Replace(data, []byte(`"root":`), []byte(`"extra":0,"root":`), 1),
		"older version":            bytes.Replace(data, []byte(`"version":2`), []byte(`"version":1`), 1),
		"wrong scope":              bytes.Replace(data, []byte(`"scope":"user"`), []byte(`"scope":"machine"`), 1),
		"wrong program":            bytes.Replace(data, []byte("openabstractions.exe"), []byte("foreign.exe"), 1),
		"digest case":              bytes.Replace(data, []byte("sha256:aaaa"), []byte("sha256:Aaaa"), 1),
		"key too long":             bytes.Replace(data, []byte("program-key"), bytes.Repeat([]byte("k"), 257), 1),
		"missing mover birth time": bytes.Replace(data, []byte(`"created":1042`), []byte(`"created":0`), 1),
		"noncanonical time":        bytes.Replace(data, []byte("00:00Z"), []byte("00:00+00:00"), 1),
		"trailing newline":         append(bytes.Clone(data), '\n'),
		"trailing value":           append(bytes.Clone(data), '{', '}'),
		"oversized":                bytes.Repeat([]byte(" "), exclusionMaxBytes+1),
	}
	for name, damaged := range cases {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(data, damaged) {
				t.Fatal("fixture did not change the original bytes")
			}
			if got, err := decodeUpgradeProgramProof(damaged, proof.Scope, proof.Record); err == nil || got != nil {
				t.Fatalf("noncanonical proof read as %+v, %v", got, err)
			}
		})
	}
}

func TestUpgradeProgramLedgerKeepsV1AndUsesTheScopeSidecarWriter(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	proof := testUpgradeProgramProof(t, x)
	scopePath, unlock, err := x.env.lockScope(t.Context(), proof.Scope)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ledger := upgradeProgramLedger{env: x.env, scope: proof.Scope, path: scopePath}
	proofPath, err := ledger.proofPath(proof.Record)
	if err != nil {
		t.Fatal(err)
	}
	v1 := upgradeLibraryLedger{env: x.env, scope: proof.Scope, path: scopePath}
	v1Path, err := v1.proofPath(proof.Record)
	if err != nil {
		t.Fatal(err)
	}
	original := []byte("unreadable older proof stays in place")
	if err := ledger.env.writeUpgradeSidecar(v1Path, proof.Scope, original); err != nil {
		t.Fatal(err)
	}
	if got, err := ledger.load(proof.Record); got != nil || err != nil {
		t.Fatalf("v1 proof counted as program proof: %+v, %v", got, err)
	}

	write := ledger.env.writeContext
	writes := 0
	ledger.env.writeContext = func(ctx context.Context, path, scope string, data []byte) error {
		writes++
		if path != proofPath || scope != proof.Scope {
			t.Fatalf("program receipt used a different sidecar: %s (%s)", filepath.Base(path), scope)
		}
		return write(ctx, path, scope, data)
	}
	if err := ledger.store(proof); err != nil || writes != 1 {
		t.Fatalf("program proof did not use the scope sidecar writer: %v, %d writes", err, writes)
	}
	read, err := ledger.load(proof.Record)
	if err != nil || read == nil || read.Record != proof.Record || read.Committed {
		t.Fatalf("program proof did not read back: %+v, %v", read, err)
	}
	kept, err := os.ReadFile(v1Path)
	if err != nil || !bytes.Equal(kept, original) {
		t.Fatalf("v1 bytes changed: %q, %v", kept, err)
	}
}
