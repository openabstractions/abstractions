package setup

import (
	"context"
	"strings"
	"testing"
)

// A folder read whose caller's context ended reads as unavailable, never as
// a provider that is not installed.
func TestSelectionProviderFoldersAfterTheCallerEndedAreUnavailable(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := defaultSelectionProviderFolders(ctx)
	if err == nil || !strings.Contains(err.Error(), "answer is unavailable") || strings.Contains(err.Error(), "not installed") {
		t.Fatalf("folders after the caller ended: %v", err)
	}
}
