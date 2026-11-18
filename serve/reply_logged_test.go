package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
)

// TestEveryDispatchPlaceLogsARefusal requires every reply serve sends on a
// framed call to pass replyLogged, and a refused reply to write one line that
// names the contract, the method, the outcome and the caller.
func TestEveryDispatchPlaceLogsARefusal(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "reply_logged.go" {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Reply" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "call" {
					t.Errorf("%s: call.Reply bypasses replyLogged", fset.Position(c.Pos()))
				}
			}
			return true
		})
	}

	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	refused := `{"version":1,"service":"abstraction.facade/applications@3","method":"Observe","ok":false,"payload":{"code":"forbidden","message":""}}`
	accepted := `{"version":1,"service":"abstraction.facade/applications@3","method":"Observe","ok":true,"payload":{"outcome":"page"}}`
	logRefusedReply(t.Context(), []byte(accepted), "fixture.exe")
	if out.Len() != 0 {
		t.Fatalf("an accepted reply wrote %q", out.String())
	}
	logRefusedReply(t.Context(), []byte(refused), "fixture.exe")
	line := out.String()
	for _, want := range []string{"contract=abstraction.facade/applications@3", "method=Observe", "outcome=forbidden", "caller=fixture.exe"} {
		if !strings.Contains(line, want) {
			t.Fatalf("refusal line %q lacks %s", line, want)
		}
	}
	if strings.Count(line, "\n") != 1 {
		t.Fatalf("refusal wrote %q, want one line", line)
	}

	// One refused call through a running dispatch place: the retired
	// endpoint alias answers Describe with unknown_service.
	out.Reset()
	endpoint := shortMediationEndpoint(t)
	stop := serveRetiredAliases(t.Context(), []retiredAlias{{endpoint, "framed"}}, func(err error) { t.Error(err) })
	deadline, _ := t.Deadline()
	transport := listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), Timeout: time.Until(deadline), MaxFrame: 1 << 20}
	if _, err := wire.NewEndpointClient(transport).Describe(); err == nil {
		t.Fatal("the retired endpoint did not refuse Describe")
	}
	stop()
	line = out.String()
	if strings.Count(line, "serve: a call was refused") != 1 || !strings.Contains(line, "method=Describe") || !strings.Contains(line, "outcome=unknown_service") {
		t.Fatalf("the refused Describe wrote %q", line)
	}
}
