package main

import (
	"strings"
	"testing"
)

// Apps holds registered apps only and Catalog holds what can be added: the
// sidebar lists Catalog after Apps, /catalog serves its own page, and Apps
// carries no Add more.
func TestCatalogIsItsOwnPage(t *testing.T) {
	nav := panelNav("k", "catalog")
	apps, catalog := strings.Index(nav, `>Apps<`), strings.Index(nav, `>Catalog<`)
	if apps < 0 || catalog < apps {
		t.Fatal("the sidebar does not list Catalog after Apps")
	}
	if item, ok := navItemByPath("/catalog"); !ok || item.ID != "catalog" {
		t.Fatalf("/catalog lands on %+v, want Catalog", item)
	}
	if strings.Contains(servicePage, "Add more") || strings.Contains(servicePage, "apps-more") {
		t.Fatal("Apps still offers things to add")
	}
	for _, group := range []string{"Agent integrations", "App integrations", "Engines"} {
		if !strings.Contains(catalogPage, ">"+group+"<") {
			t.Errorf("Catalog has no group %q", group)
		}
	}
	if catalogGroup(appCatalogEntry{Application: "x", AgentHost: &appAgentHost{Program: "x.exe"}}) != "agent" || catalogGroup(appCatalogEntry{Application: "x"}) != "app" {
		t.Error("catalog entries are grouped wrong")
	}
}
