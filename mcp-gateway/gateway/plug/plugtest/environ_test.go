package plugtest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A test process that names an endpoint nothing serves passes it to no
// runtime or helper it starts.
func TestStartsLeaveTheTestProcessEndpointOut(t *testing.T) {
	t.Setenv("ABSTRACTION_RUNTIME_ENDPOINT", `\\.\pipe\nothing-serves-this`)
	for _, v := range environWithoutEndpoint() {
		if name, _, _ := strings.Cut(strings.ToUpper(v), "="); name == "ABSTRACTION_RUNTIME_ENDPOINT" {
			t.Fatalf("the start environment keeps %q", v)
		}
	}
	r := &contractRun{endpoint: "served"}
	env := r.plugEnv(nil)
	if !slices.Contains(env, "ABSTRACTION_RUNTIME_ENDPOINT=served") || slices.Contains(env, `ABSTRACTION_RUNTIME_ENDPOINT=\\.\pipe\nothing-serves-this`) {
		t.Fatalf("the helper environment names the wrong endpoint: %q", env)
	}
}

// A helper that stops before MCP initialize has its own sentence shown in
// the contract's failure.
func TestAStoppedHelperSentenceReachesTheFailure(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "plug.stderr.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("This test would reach the OpenAbstractions installed on this computer.\nmore\n"); err != nil {
		t.Fatal(err)
	}
	if got := firstLineOf(f); got != "; it said: This test would reach the OpenAbstractions installed on this computer." {
		t.Fatalf("%q", got)
	}
}
