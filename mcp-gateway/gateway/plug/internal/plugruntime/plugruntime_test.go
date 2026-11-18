package plugruntime

import (
	"reflect"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
)

// TestShippedPlugWatchesTheInstalledRuntime: a plug that plugtest did not
// start watches the readiness of the runtime SelectInstalled names, with
// its refusals unchanged.
func TestShippedPlugWatchesTheInstalledRuntime(t *testing.T) {
	if reflect.ValueOf(Selection).Pointer() != reflect.ValueOf(bootstrap.SelectInstalled).Pointer() {
		t.Fatal("a shipped plug selects its runtime with something other than SelectInstalled")
	}
}
