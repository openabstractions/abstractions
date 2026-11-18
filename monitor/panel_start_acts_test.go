package main

import (
	"context"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// Starting the Panel with any page argument, a link or a Jump List entry
// opens a page and nothing else: every start path and every link a page
// offers is a GET, and a GET frees no memory and starts or deletes no
// download. Free memory, Try again and Delete partial file answer only a
// POST from a press.
func TestStartingThePanelFreesAndDeletesNothing(t *testing.T) {
	own(t)
	var freed []string
	saved := freeMemory
	freeMemory = func(_ context.Context, host, model string) (router.ResidentChange, error) {
		freed = append(freed, host+" "+model)
		return router.ResidentChange{Outcome: router.ResidentOutcomeUnloaded}, nil
	}
	t.Cleanup(func() { freeMemory = saved })
	fake := &fakeDownloads{page: downloadRows()}
	h := (&servicePanel{downloads: fake}).handler("test-key")

	paths := []string{}
	for _, name := range []string{"overview", "questions", "credentials", "setup", "activity", "permission-review", "register-application", "agent:opencode"} {
		start, err := parsePanelStartPage(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		paths = append(paths, start.path)
	}
	// Links and Jump List entries name a page, with whatever query a
	// crafted link may add.
	paths = append(paths, "/downloads", "/models", "/work",
		"/downloads/rows?operation=op-4&action=delete", "/downloads/rows?operation=op-4&action=restart",
		"/models/free?host=modelhost&model=qwen4-35b", "/downloads?action=delete&operation=op-4")
	for _, path := range paths {
		downloadsRequest(t, h, "GET", path, "")
	}
	for _, call := range fake.called {
		if strings.HasPrefix(call, "restart") || strings.HasPrefix(call, "delete") {
			t.Fatalf("a start or link reached %q", call)
		}
	}
	if len(freed) != 0 {
		t.Fatalf("a start or link freed memory: %v", freed)
	}
}
