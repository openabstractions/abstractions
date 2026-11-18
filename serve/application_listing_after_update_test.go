package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
)

// An application registration made before an update of OpenAbstractions' own
// programs stays listed to the operator programs after the next start. The
// start restores the read and activate rules an image revocation dropped,
// through the real runtime, applications directory and wire schema.
func TestRuntimeListsRegisteredApplicationForOperators(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A registration names its program without links, as the kernel proves it.
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		dir := filepath.Join(o.stateDir, "applications")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]wire.ApplicationDescriptor{
			"example-app": {Name: "example-app", Program: exe, Title: "Example App"},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeStateFile(t, filepath.Join(dir, "descriptors.json"), string(raw))
	})
	endpoint, err := runtimeApplicationsEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	expect := runtimeExpectation(t)
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	client := wire.NewApplicationsClient(listen.FrameClient{Endpoint: endpoint, Server: &expect, Timeout: 10 * time.Second, MaxFrame: 1 << 20}.WithContext(ctx))
	page, err := client.Observe("", 0)
	if err != nil || page.Outcome != wire.ApplicationOutcomePage {
		t.Fatalf("observe applications: %+v %v", page, err)
	}
	for _, entry := range page.Applications {
		if entry.Descriptor.Name == "example-app" && entry.Descriptor.Program == exe {
			return
		}
	}
	t.Fatalf("the registered application is missing from the operator's list: %+v", page.Applications)
}
