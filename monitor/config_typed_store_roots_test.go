package main

import (
	"strings"
	"testing"
)

// TestSettingsShowModelFolders checks the Settings page names the store
// folder setting and reads its folders out, so a changed folder is visible.
func TestSettingsShowModelFolders(t *testing.T) {
	if panelSettingLabels["storage.local_store_roots"] != "Model folders" ||
		!strings.Contains(typedSettingsScript, "'storage.local_store_roots':v=>") {
		t.Fatal("the Settings page does not show the model folders in use")
	}
}
