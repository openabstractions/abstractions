package setup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

func batchImageFixture(t *testing.T) *StagedAgentUpdate {
	return batchImageFixtureAt(t, "", AgentClaude)
}

func batchImageFixtureAt(t *testing.T, root string, party AgentParty) *StagedAgentUpdate {
	t.Helper()
	return batchImageFixtureImage(t, root, party, []byte("fixture image; never executed"))
}

func batchImageFixtureImage(t *testing.T, root string, party AgentParty, image []byte) *StagedAgentUpdate {
	t.Helper()
	return batchImageFixtureBytes(t, root, party, image, []byte("new installed batch component"))
}

func batchImageFixtureBytes(t *testing.T, root string, party AgentParty, image, installed []byte) *StagedAgentUpdate {
	t.Helper()
	if root == "" {
		root = t.TempDir()
	}
	if err := privatedir.Tighten(root); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, agentImageName(party))
	if err := os.WriteFile(program, image, 0600); err != nil {
		t.Fatal(err)
	}
	old, err := holdEnrolledAgentImage(context.Background(), root, party, func(context.Context, string) (applications.AgentEnrollmentResult, error) {
		reply := enrolledImageReply(program)
		reply.Enrollment.Application = "oa-" + string(party) + "-integration"
		return reply, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := t.TempDir()
	if err := privatedir.Tighten(sourceRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, agentImageName(party)), installed, 0600); err != nil {
		t.Fatal(err)
	}
	source, err := holdAgentImageForReview(context.Background(), sourceRoot, party)
	if err != nil {
		t.Fatal(err)
	}
	s, err := stageHeldAgentUpdate(context.Background(), old, source, party, func(context.Context, string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
