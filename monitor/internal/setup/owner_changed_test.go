package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A download saved under one job history is neither submitted nor
// reconciled once the runtime's job service answers for another owner, as
// after a reinstall: Setup says which job runs and starts no second download.
func TestSavedDownloadIsNotSentAgainWhenTheJobOwnerChanged(t *testing.T) {
	_, pin, _ := qualificationFixture(t)
	root := t.TempDir()
	var endpointNumber atomic.Uint64
	endpoint := func(name string) string {
		return listen.Endpoint(fmt.Sprintf("oa-owner-%d-%d-%s", os.Getpid(), endpointNumber.Add(1), name))
	}
	options := host.Options{Endpoint: endpoint("resolver"), LogEndpoint: endpoint("log"), ConfigEndpoint: endpoint("config"), JobEndpoint: endpoint("job"),
		JobRoot: filepath.Join(root, "first"), JobOwner: "first-owner", JobExecutor: downloadserve.HTTPExecution{}, Sink: qualificationSink{}}
	onFixtureNamespace(t, &options)
	ctx, cancel := context.WithTimeout(context.Background(), testWait(t))
	defer cancel()
	serve := func(o host.Options) func() {
		h, err := host.Listen(o)
		if err != nil {
			t.Fatal(err)
		}
		serving, stopServing := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- h.Serve(serving) }()
		return func() {
			stopServing()
			_ = h.Close()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transfer := PublicTransfer{Machine: client.NewVerified(options.Endpoint, listen.ServerExpectation{Principal: self, Program: identity.CanonicalProgramPath(program)})}

	stop := serve(options)
	work, err := transfer.Reserve(ctx, pin, "owner-changed")
	stop()
	if err != nil {
		t.Fatal(err)
	}
	if work.Binding.LogicalOwner != "first-owner" {
		t.Fatalf("saved owner %q", work.Binding.LogicalOwner)
	}

	// The same endpoints now serve a new job history with another owner.
	options.JobRoot, options.JobOwner = filepath.Join(root, "second"), "second-owner"
	defer serve(options)()
	if err := transfer.Submit(ctx, pin, work); !errors.Is(err, ErrJobOwnerChanged) || errors.Is(err, ErrDownloadsUnavailable) {
		t.Fatalf("submit under a changed owner: %v", err)
	}
	if _, err := transfer.Observe(ctx, work); !errors.Is(err, ErrJobOwnerChanged) {
		t.Fatalf("observe under a changed owner: %v", err)
	}
	// The new history holds no job: nothing was submitted or sealed there.
	inventory, err := transfer.machine().ResolveJobInventory(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := inventory.WithContext(ctx).ListWork("", 16)
	if err != nil || len(page.Snapshots) != 0 {
		t.Fatalf("the new job history holds work: %+v %v", page, err)
	}
}
