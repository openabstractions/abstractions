package main

import (
	"context"
	"strings"
	"testing"

	router "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// Free memory posts the row's host and model to residents@1 and answers its
// outcome, freed bytes and reason. A GET, a link, or a body naming nothing
// frees nothing.
func TestFreeMemoryUnloadsTheRowsModel(t *testing.T) {
	own(t)
	var asked []string
	saved := freeMemory
	freeMemory = func(_ context.Context, host, model string) (router.ResidentChange, error) {
		asked = append(asked, host+" "+model)
		return router.ResidentChange{Outcome: router.ResidentOutcomeUnloaded, Host: host, Model: model, Freed: 21 << 30}, nil
	}
	t.Cleanup(func() { freeMemory = saved })
	h := (&servicePanel{}).handler("test-key")
	for _, c := range []struct{ method, body string }{{"GET", ""}, {"POST", `{}`}, {"POST", `{"host":"modelhost"}`}, {"POST", `{"host":"modelhost","model":"m","extra":1}`}} {
		if r := downloadsRequest(t, h, c.method, "/models/free", c.body); r.Code != 400 && r.Code != 405 {
			t.Fatalf("%s %s: %d", c.method, c.body, r.Code)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("a refused request freed memory: %v", asked)
	}
	r := downloadsRequest(t, h, "POST", "/models/free", `{"host":"modelhost","model":"qwen4-35b"}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"Outcome":"unloaded"`) || !strings.Contains(r.Body.String(), `"Freed":22548578304`) {
		t.Fatalf("free: %d %s", r.Code, r.Body)
	}
	if len(asked) != 1 || asked[0] != "modelhost qwen4-35b" {
		t.Fatalf("asked: %v", asked)
	}
}
