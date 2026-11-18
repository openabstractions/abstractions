package plug

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The setup command lines an earlier Panel runs on the integration's image:
// "connections <entry>", "connect <entry>" and "disconnect <entry>", each with
// "--state-dir <folder>" and "--<entry> <program>", and for disconnect
// "--registered-program <file>". <entry> is the catalogue name whose helper
// this plug is. The plug finds the host program itself; the program the
// Panel names is accepted and not used, as no person chose it.
const (
	formerRead       = "connections"
	formerConnect    = "connect"
	formerDisconnect = "disconnect"
)

// formerSetupView is the page an earlier Panel decodes: exactly these
// fields, outcome page and scope user.
type formerSetupView struct {
	Supported    bool   `json:"supported"`
	Outcome      string `json:"outcome"`
	Scope        string `json:"scope"`
	Registration string `json:"registration"`
	Name         string `json:"name"`
	Program      string `json:"program"`
	Owned        bool   `json:"owned"`
	Revision     string `json:"revision"`
	Available    bool   `json:"available"`
	SessionStart string `json:"session_start,omitempty"`
}

// formerSetup is the parsed command line.
type formerSetup struct {
	verb, entry, registered string
}

// parseFormerSetup reads an earlier Panel's setup command line for the plug
// whose Panel manifest is named plugName.
func parseFormerSetup(plugName string, args []string) (formerSetup, bool) {
	if len(args) < 2 {
		return formerSetup{}, false
	}
	s := formerSetup{verb: args[0], entry: args[1]}
	switch s.verb {
	case formerRead, formerConnect, formerDisconnect:
	default:
		return formerSetup{}, false
	}
	if s.entry == "" || integrations.NameOf(plugName) != s.entry {
		return formerSetup{}, false
	}
	seen := map[string]bool{}
	for rest := args[2:]; len(rest) > 0; rest = rest[2:] {
		if len(rest) < 2 || seen[rest[0]] || !filepath.IsAbs(rest[1]) {
			return formerSetup{}, false
		}
		seen[rest[0]] = true
		switch rest[0] {
		case "--state-dir", "--" + s.entry:
		case "--registered-program":
			if s.verb != formerDisconnect {
				return formerSetup{}, false
			}
			s.registered = rest[1]
		default:
			return formerSetup{}, false
		}
	}
	return s, seen["--state-dir"]
}

// runFormerSetup answers one earlier Panel's setup command with the page on
// stdout and returns the exit code: 0 with the page, 1 with one line on
// stderr.
func runFormerSetup(ctx context.Context, host Host, s formerSetup, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "agent plug: %s %s: %v\n", s.verb, s.entry, err)
		return 1
	}
	if host == nil {
		return fail(ErrUnavailable)
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if _, err := host.Program(ctx); err != nil {
		return fail(err)
	}
	switch s.verb {
	case formerConnect:
		err = host.UpdateConnection(ctx)
	case formerDisconnect:
		// A connection the Panel read from another file is not this plug's
		// to remove; the page then reads it as it is.
		if sameFile(s.registered, self) {
			err = host.RemoveConnection(ctx)
		}
	}
	if err != nil {
		return fail(err)
	}
	c, err := host.Connection(ctx)
	if err != nil {
		return fail(err)
	}
	view := formerSetupView{Supported: true, Outcome: "page", Scope: "user", Registration: "absent", Name: s.entry, Available: true}
	if c.Connected {
		view.Registration, view.Program, view.Owned, view.SessionStart = "saved", self, true, "installed"
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return fail(err)
	}
	if _, err := stdout.Write(raw); err != nil {
		return fail(err)
	}
	return 0
}

// sameFile reports whether a and b name one file, by file identity.
func sameFile(a, b string) bool {
	same, err := fileid.SameFile(a, b)
	return err == nil && same
}

// formerSetupMain runs an earlier Panel's setup command with the process's
// one root context.
func formerSetupMain(host Host, s formerSetup) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runFormerSetup(ctx, host, s, os.Stdout, os.Stderr)
}
