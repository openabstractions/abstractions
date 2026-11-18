package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// The Storage page (rulings 2026-11-22, STORAGE-HOLDS-AND-QUOTA) has one
// caption and shows state on arrival: the disk, each app's share with the
// per-app limit off by default, models and unused files, and one row per
// storage class with its keep rule in the collector's order with data last
// (STO-T3). Every group reads on arrival; the Device page no longer holds
// storage.
func TestStoragePageStatesEachGroupOnArrival(t *testing.T) {
	if !strings.Contains(storagePage, `<h1 class="oa-pagehead-title">Storage</h1><p class="oa-caption">Space apps and models use on this device.</p>`) {
		t.Fatal("the page head and its one caption")
	}
	for _, id := range []string{"storage-disk", "storage-apps", "storage-models", "storage-section"} {
		if !strings.Contains(storagePage, `<section id="`+id+`"`) {
			t.Fatalf("the page has no %s group", id)
		}
	}
	start := strings.Index(storagePage, `<section id="storage-section"`)
	section := storagePage[start : start+strings.Index(storagePage[start:], `</section>`)]
	classes := regexp.MustCompile(`data-storage="([a-z]+)"`).FindAllStringSubmatch(section, -1)
	var order []string
	for _, m := range classes {
		order = append(order, m[1])
	}
	if strings.Join(order, ",") != "tmp,cache,logs,data" {
		t.Fatalf("class rows %v", order)
	}
	if !strings.Contains(storagePage, `<select id="storage-budget" aria-label="Limit for each app" disabled><option value="">Off</option>`) {
		t.Fatal("the per-app limit is a choice that starts at Off")
	}
	for _, endpoint := range []string{"/storage/usage", "/storage/candidates", "/storage/inventory", "/storage/logs", "/storage/remove"} {
		if !strings.Contains(storagePage, "call('"+endpoint) {
			t.Fatalf("the page is missing its call to %s", endpoint)
		}
	}
	ready := regexp.MustCompile(`var storageReady\s*=\s*Promise\.all\(\[[^\]]*\]\)`).FindString(storagePage)
	for _, read := range []string{"storageUsage()", "storageBudgetRead()", "storageCandidates()", "storage()", "storageLogs()"} {
		if !strings.Contains(ready, read) {
			t.Fatalf("the arrival read lacks %s", read)
		}
	}
	if strings.Contains(cardPage, "storage-section") || strings.Contains(cardPage, "/card/storage") {
		t.Fatal("the Device page still holds storage")
	}
	if item, ok := navItemByID("storage"); !ok || item.Path != "/storage" || item.Label != "Storage" {
		t.Fatalf("navigation item %+v (%v)", item, ok)
	}
}

// An app's row reads by its registered title, spelled as the app spells it
// ("OpenCode"), never a word made from its lower-case file name.
func TestStorageUsageNamesAppsByTheirRegisteredTitle(t *testing.T) {
	program := filepath.Join(t.TempDir(), "opencode.exe")
	if err := os.WriteFile(program, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	titler := newProgramTitler([]fwire.ApplicationEntry{{Descriptor: fwire.ApplicationDescriptor{Name: "opencode", Program: program, Title: "OpenCode"}, Scope: fwire.ScopeLocal}})
	out := content.StoreUsageResult{Outcome: content.StoreUsageOutcomeAvailable, Usage: &content.StoreUsage{Free: 10, Floor: 1,
		Applications: []content.ApplicationUsage{{Holder: content.Holder{Program: program}, Bytes: 48, Count: 3}}}}
	view := storageUsageViewOf(out, func() *programTitler { return titler })
	if len(view.Apps) != 1 || view.Apps[0].Title != "OpenCode" || view.Apps[0].Objects != 3 {
		t.Fatalf("view %+v", view.Apps)
	}
}
