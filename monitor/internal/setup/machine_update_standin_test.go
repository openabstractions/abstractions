package setup

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// standInMachineInstall replaces the staging and the elevated install: the
// elevated run applies each staged package through applyIntegrationUpdate,
// and Windows Installer then holds the product code of each one applied
// without an error.
func standInMachineInstall(t *testing.T) {
	t.Helper()
	restoreStage, restoreDir, restoreElevated, restoreProduct := stageMachinePackage, machineUpdateStage, elevatedPackageInstall, installedProduct
	t.Cleanup(func() {
		stageMachinePackage, machineUpdateStage, elevatedPackageInstall, installedProduct = restoreStage, restoreDir, restoreElevated, restoreProduct
	})
	var mu sync.Mutex
	var staged []DesktopIntegration
	installed := map[string]string{}
	machineUpdateStage = func() (string, error) { return t.TempDir(), nil }
	stageMachinePackage = func(_ context.Context, p DesktopIntegration, _ Transfer, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		staged = append(staged, p)
		return nil
	}
	elevatedPackageInstall = func(ctx context.Context, _ string) error {
		mu.Lock()
		list := staged
		staged = nil
		mu.Unlock()
		for _, p := range list {
			if applyIntegrationUpdate(ctx, p, nil) == nil {
				installed[strings.ToUpper(p.UpgradeCode)] = p.ProductCode
			}
		}
		return nil
	}
	earlier := installedProduct
	installedProduct = func(code string) (string, error) {
		if product, ok := installed[strings.ToUpper(code)]; ok {
			return product, nil
		}
		return earlier(code)
	}
}
