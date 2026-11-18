package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
)

// Opening the gateway at the address it already listens on asks nothing;
// opening it at another address passes the operator gate.
func TestGatewayOnAtItsOpenAddressAsksNothing(t *testing.T) {
	dir := t.TempDir()
	g := &gatewayControl{path: filepath.Join(dir, inferenceGatewayFile), report: func(err error) { t.Log(err) }}
	o := &inferenceOperator{gateway: g}
	if err := os.WriteFile(g.path, []byte(`{"open":true,"address":"127.0.0.1:8793"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, revision, err := g.readSetting()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"", "127.0.0.1:8793"} {
		if !o.gatewayAlreadyOpen(revision, address) {
			t.Fatalf("the open setting at %q was not recognised", address)
		}
	}
	if o.gatewayAlreadyOpen(revision, "127.0.0.1:8794") || o.gatewayAlreadyOpen("stale", "") {
		t.Fatal("another address or revision counted as already open")
	}
	if err := os.WriteFile(g.path, []byte(`{"open":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, revision, _ = g.readSetting()
	if !o.gatewayAlreadyOpen(revision, defaultGatewayAddress) {
		t.Fatal("the default address was not recognised")
	}

	_, r := changeGateUnit(t, true)
	cli := filepath.Join(t.TempDir(), "openabstractions.exe")
	r.operators = append(r.operators, cli)
	o.credentials = &runtimeCredentials{runtimeRights: r}
	caller := inference.Subject{Account: r.owner, Program: cli}
	if reason := o.gatewayGate(context.Background(), caller, revision, "127.0.0.1:8794"); reason == "" {
		t.Fatal("opening at another address passed without the person")
	}
}
