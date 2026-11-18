package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type heldHelperFixture struct{ closed *int }

func (h heldHelperFixture) Close() error { *h.closed++; return nil }

// gateFixture is the Claude page with the production gate over a stand-in
// installed helper and the person's removals.
func gateFixture(t *testing.T, hold func(context.Context) (io.Closer, error), removals []applications.Removal) (*claudePanelConnections, *[]string, *bytes.Buffer) {
	t.Helper()
	c, commands := backgroundFixture(t)
	c.userMod = true
	p := new(servicePanel)
	c.hostPieces = func(ctx context.Context) error { return p.hostPiecesGate(ctx, setup.AgentClaude) }
	savedHold, savedOperator := holdInstalledHelper, appRemovedOperator
	holdInstalledHelper = func(ctx context.Context, _ setup.AgentParty) (io.Closer, error) { return hold(ctx) }
	appRemovedOperator = func(*servicePanel, context.Context) (removedAppsOperator, error) {
		return &removedOperatorFixture{removals: removals}, nil
	}
	var logs bytes.Buffer
	savedOut, savedFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() {
		holdInstalledHelper, appRemovedOperator = savedHold, savedOperator
		log.SetOutput(savedOut)
		log.SetFlags(savedFlags)
	})
	return c, commands, &logs
}

// writes are the commands that change Claude's settings, Mod or allow rule.
func writes(commands []string) []string {
	var out []string
	for _, c := range commands {
		if strings.HasPrefix(c, "[connections") || strings.Contains(c, " status ") {
			continue
		}
		out = append(out, c)
	}
	return out
}

func noInstalledHelper(context.Context) (io.Closer, error) {
	return nil, setup.ErrNoInstalledAgentImage
}

// TestCoreWritesClaudePiecesOnlyWithoutAnInstalledIntegration runs the
// Claude page's background enable, Mod update and disconnect through the
// gate: with the integration's helper installed, or a removal naming it,
// the core writes nothing; with neither it writes as before; an unreadable
// installed folder writes nothing and logs one line.
func TestCoreWritesClaudePiecesOnlyWithoutAnInstalledIntegration(t *testing.T) {
	ctx := context.Background()
	run := func(c *claudePanelConnections) error {
		_, err1 := c.setBackground(ctx, "1", "enable")
		err2 := c.updateUserMod(ctx, &claudePanelFixtureImage{program: keptHelperProgram})
		return errors.Join(err1, err2)
	}
	t.Run("installed", func(t *testing.T) {
		closed := 0
		c, commands, logs := gateFixture(t, func(context.Context) (io.Closer, error) { return heldHelperFixture{&closed}, nil }, nil)
		if err := run(c); !errors.Is(err, errHostPiecesOwned) || len(writes(*commands)) != 0 || closed != 2 || logs.Len() != 0 {
			t.Fatal(err, *commands, closed, logs.String())
		}
	})
	t.Run("removed", func(t *testing.T) {
		c, commands, _ := gateFixture(t, noInstalledHelper, []applications.Removal{{Application: "oa-claude-integration"}})
		if err := run(c); !errors.Is(err, errHostPiecesOwned) || len(writes(*commands)) != 0 {
			t.Fatal(err, *commands)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		c, commands, logs := gateFixture(t, func(context.Context) (io.Closer, error) {
			return nil, errors.New("the installed helper is unavailable: held open")
		}, nil)
		_, err := c.setBackground(ctx, "1", "enable")
		if err == nil || len(writes(*commands)) != 0 || strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), "held open") {
			t.Fatal(err, *commands, logs.String())
		}
	})
	t.Run("absent", func(t *testing.T) {
		c, commands, _ := gateFixture(t, noInstalledHelper, []applications.Removal{{Application: "comfyui"}})
		if err := run(c); err != nil {
			t.Fatal(err, *commands)
		}
		got := writes(*commands)
		if len(got) != 3 || !strings.HasPrefix(got[0], "[watch-permission claude enable") || !strings.HasPrefix(got[1], "[plugin claude install") || !strings.HasPrefix(got[2], "[plugin claude install") {
			t.Fatal(got)
		}
	})
}

// TestCoreHelperUpdateAsksTheGate: with the integration's helper installed,
// the core's helper update rewrites nothing in Claude's settings.
func TestCoreHelperUpdateAsksTheGate(t *testing.T) {
	closed := 0
	c, commands, _ := gateFixture(t, func(context.Context) (io.Closer, error) { return heldHelperFixture{&closed}, nil }, nil)
	err := c.transitionHelper(context.Background(), claudeSavedConnection{}, &claudePanelFixtureImage{program: keptHelperProgram}, setup.AgentEnrollmentCapture{})
	if !errors.Is(err, errHostPiecesOwned) || len(writes(*commands)) != 0 || closed != 1 {
		t.Fatal(err, *commands, closed)
	}
}
