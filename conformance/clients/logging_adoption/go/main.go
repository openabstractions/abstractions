// Command adopt-go is the Go application of the logging adoption fixture
// (run.py): it adopts logging in one statement and writes or crashes.
//
//	adopt-go write ENDPOINT   log one INFO record "first record from go" with
//	                          language=go, then Stop drains it
//	adopt-go crash ENDPOINT   force_crash panics "forced crash from go"; Stop
//	                          reports it and panics again
//
// The endpoint is the fixture runtime's resolver; OA_ADOPT_SERVER names the
// program serving it, which the client trusts by server, so the program never
// reaches an installed runtime.
package main

import (
	"fmt"
	"log/slog"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logging "github.com/openabstractions/abstraction-logging/go"
)

func forceCrash() {
	panic("forced crash from go")
}

func main() {
	if len(os.Args) != 3 || (os.Args[1] != "write" && os.Args[1] != "crash") {
		fmt.Fprintln(os.Stderr, "usage: adopt-go write|crash ENDPOINT")
		os.Exit(2)
	}
	who, err := identity.Self()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	server := listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(os.Getenv("OA_ADOPT_SERVER"))}
	defer logging.StartWith("adopt-go", os.Args[2], server).Stop()
	if os.Args[1] == "crash" {
		forceCrash()
	}
	slog.Info("first record from go", "language", "go")
}
