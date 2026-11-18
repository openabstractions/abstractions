package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The setup program links the runtime's service and host commands and none
// of the service clients: the facade client and the model, router and asks
// APIs, the rights client and TLS stay out, which keeps the program Setup carries small.
func TestSetupProgramLinksNoServiceClient(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", ".")
	cmd.Env = append(cmd.Environ(), "GOOS=windows", "GOARCH=amd64")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		for _, kept := range []string{
			"github.com/openabstractions/abstraction-facade/go/client",
			"github.com/openabstractions/abstraction-inference/go/client",
			"github.com/openabstractions/abstraction-router/go/client",
			"github.com/openabstractions/abstraction-asks/go/client",
			"github.com/openabstractions/abstraction-storage/go/client",
			"github.com/openabstractions/abstraction-rights/go",
			"crypto/tls",
		} {
			if pkg == kept {
				t.Errorf("the setup program links %s", pkg)
			}
		}
	}
}
