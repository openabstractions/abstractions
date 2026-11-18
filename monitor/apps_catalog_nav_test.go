package main

import (
	"strings"
	"testing"
)

// Apps holds what Catalog held: the sidebar has no Catalog entry, a search
// for "catalog" or "add app" finds Apps, and the old addresses land on Apps.
func TestCatalogIsPartOfApps(t *testing.T) {
	nav := panelNav("k", "status")
	if strings.Contains(nav, `>Catalog<`) || strings.Contains(nav, `data-id="setup"`) {
		t.Fatal("the sidebar still lists Catalog")
	}
	apps, _ := navItemByID("status")
	for _, q := range []string{"catalog", "add app"} {
		if !strings.Contains(strings.ToLower(navSearchText(apps)), q) {
			t.Fatalf("searching %q does not find Apps", q)
		}
	}
	for _, path := range []string{"/catalog", "/setup"} {
		if item, ok := navItemByPath(path); !ok || item.ID != "status" {
			t.Fatalf("%s lands on %+v, want Apps", path, item)
		}
	}
}
