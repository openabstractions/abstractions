//go:build windows || darwin || linux

package setup

import (
	"context"
	"errors"
	"testing"
)

func TestWindowsWritesNoPerAccountHelperCopy(t *testing.T) {
	missing := errors.New("no installed helper")
	saved := holdInstalledAgentImage
	t.Cleanup(func() { holdInstalledAgentImage = saved })
	holdInstalledAgentImage = func(context.Context, AgentParty) (*AgentImage, error) {
		return nil, errors.Join(ErrNoInstalledAgentImage, missing)
	}
	if image, err := installedOrCopiedAgentImage(t.Context(), "windows", AgentClaude); image != nil || !errors.Is(err, missing) {
		t.Fatalf("Windows without an installed helper answered %v, %v", image, err)
	}
	for _, goos := range []string{"darwin", "linux"} {
		if image, err := installedOrCopiedAgentImage(t.Context(), goos, AgentClaude); image != nil || err != nil {
			t.Fatalf("%s without an installed helper answered %v, %v; its caller copies", goos, image, err)
		}
	}
}
