package plug

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// The helper's description is one the runtime accepts: every command's
// name begins with a kind the description declares, and every target is a
// declared kind.
func TestTheDescriptionNamesEachCommandsKind(t *testing.T) {
	i := &plugInstance{instance: "inst-1"}
	raw, ok := i.call(t.Context(), "app_describe", nil)
	if !ok {
		t.Fatal("app_describe did not answer")
	}
	var result appmodel.DescriptionResult
	if err := appmodel.FromJSON(raw, &result); err != nil || result.Description == nil {
		t.Fatalf("description: %s", raw)
	}
	kinds := map[string]bool{}
	for _, k := range result.Description.Kinds {
		kinds[k.Name] = true
	}
	for _, c := range result.Description.Commands {
		kind, _, _ := strings.Cut(c.Name, ".")
		if !kinds[kind] {
			t.Errorf("command %s names the kind %q, which the description does not declare", c.Name, kind)
		}
		for _, target := range c.Targets {
			if !kinds[target] {
				t.Errorf("command %s targets %q, which the description does not declare", c.Name, target)
			}
		}
	}
}
