package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// TestThePackageFeedKeepsItsLastCheckedCopy reads a feed signed by a test
// release key: the copy is kept. A feed signed by another key keeps nothing,
// and an unreadable feed leaves the checked copy, so the Catalog reads offline
// with the time the copy was kept.
func TestThePackageFeedKeepsItsLastCheckedCopy(t *testing.T) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, stranger, _ := ed25519.GenerateKey(nil)
	folder, fetch, key := appFeedFolder, appFeedFetch, appFeedKey
	t.Cleanup(func() { appFeedFolder, appFeedFetch, appFeedKey = folder, fetch, key })
	dir := t.TempDir()
	appFeedFolder = func() (string, error) { return dir, nil }
	appFeedKey = func() ed25519.PublicKey { return public }
	doc := []byte(`{"release_tag":"v0.9.1","integrations":[{"upgrade_code":"{01234567-89AB-CDEF-0123-456789ABCDEF}","app":"opencode","version":"0.9.1","min_core":"0.9.1","file":"OpenAbstractions-for-OpenCode-0.9.1.msi","sha256":"aa","bytes":10,"installer_url":"https://example.invalid/o.msi","publisher":"publisher:x"}]}`)
	serve := func(body, sig []byte, fail error) {
		appFeedFetch = func(_ context.Context, address string, _ int64) ([]byte, error) {
			if fail != nil {
				return nil, fail
			}
			if address == releases.FeedSignatureAddress {
				return sig, nil
			}
			return body, nil
		}
	}
	serve(doc, releases.SignFeed(doc, stranger), nil)
	if refreshAppFeed(t.Context()) == nil {
		t.Fatal("a feed signed by another key was kept")
	}
	if _, _, ok := checkedAppFeed(); ok {
		t.Fatal("a checked copy exists after a refused feed")
	}
	serve(doc, releases.SignFeed(doc, private), nil)
	if err := refreshAppFeed(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, _, ok := checkedAppFeed()
	if !ok || len(rows) != 1 || rows[0].InstallerURL != "https://example.invalid/o.msi" || rows[0].Publisher != "publisher:x" {
		t.Fatalf("checked copy: %+v %v", rows, ok)
	}
	if _, offline := appFeedOffline(); offline {
		t.Fatal("offline after a read that worked")
	}
	serve(nil, nil, errors.New("no network"))
	refreshAppFeed(t.Context())
	if checked, offline := appFeedOffline(); !offline || checked.IsZero() {
		t.Fatalf("offline %v at %v", offline, checked)
	}
}

// TestTheCatalogListsTheSignedFeedOrTheInstalledList lists the Catalog from
// the one record: a feed signed by the release key gives the rows; with no
// release key, the same feed verifies nothing and the Catalog lists the
// releases table that came with the installation.
func TestTheCatalogListsTheSignedFeedOrTheInstalledList(t *testing.T) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	folder, fetch, key, path := appFeedFolder, appFeedFetch, appFeedKey, appCatalogPath
	t.Cleanup(func() { appFeedFolder, appFeedFetch, appFeedKey, appCatalogPath = folder, fetch, key, path })
	feedDir, installed := t.TempDir(), t.TempDir()
	appFeedFolder = func() (string, error) { return feedDir, nil }
	appCatalogPath = func() (string, error) { return filepath.Join(installed, releases.InstalledTableName), nil }
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(installed, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listed := func() string {
		list, _, err := readAppCatalog()
		if err != nil || len(list.Entries) != 1 {
			t.Fatalf("the Catalog lists %+v, %v", list, err)
		}
		return list.Entries[0].Application
	}
	write(releases.InstalledTableName, `{"release_tag":"v0.9.1","integrations":[],"catalog":{"serial":2,"entries":[{"application":"from-installation","title":"B"}]}}`)
	if got := listed(); got != "from-installation" {
		t.Fatalf("the installation's releases table lists %s", got)
	}
	doc := []byte(`{"release_tag":"v0.9.2","integrations":[],"catalog":{"serial":3,"entries":[{"application":"from-feed","title":"C"}]}}`)
	appFeedFetch = func(_ context.Context, address string, _ int64) ([]byte, error) {
		if address == releases.FeedSignatureAddress {
			return releases.SignFeed(doc, private), nil
		}
		return doc, nil
	}
	appFeedKey = func() ed25519.PublicKey { return nil }
	if refreshAppFeed(t.Context()) == nil {
		t.Fatal("a build with no release key kept a feed")
	}
	if got := listed(); got != "from-installation" {
		t.Fatalf("with no release key the Catalog lists %s", got)
	}
	appFeedKey = func() ed25519.PublicKey { return public }
	if err := refreshAppFeed(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := listed(); got != "from-feed" {
		t.Fatalf("with the release key the Catalog lists %s", got)
	}
	appFeedKey = func() ed25519.PublicKey { return nil }
	if got := listed(); got != "from-installation" {
		t.Fatalf("a kept feed listed without the release key: %s", got)
	}
}

// catalogDoc is a releases table that carries list as its list of things
// to add.
func catalogDoc(list string) []byte { return []byte(`{"catalog":` + list + `}`) }

// A fetched feed with an older list than the kept copy is refused and the
// copy stays; a kept copy older than the installation's table gives way to
// the table; a build with no release key reads no feed.
func TestTheFeedNeverGoesBackAndGivesWayToANewerInstallation(t *testing.T) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	folder, fetch, key, path := appFeedFolder, appFeedFetch, appFeedKey, appCatalogPath
	t.Cleanup(func() { appFeedFolder, appFeedFetch, appFeedKey, appCatalogPath = folder, fetch, key, path })
	feedDir, installed := t.TempDir(), t.TempDir()
	appFeedFolder = func() (string, error) { return feedDir, nil }
	table := filepath.Join(installed, releases.InstalledTableName)
	appCatalogPath = func() (string, error) { return table, nil }
	appFeedKey = func() ed25519.PublicKey { return public }
	feed := func(serial int) []byte {
		return []byte(fmt.Sprintf(`{"release_tag":"v0.9.1","integrations":[],"catalog":{"serial":%d,"entries":[{"application":"feed-%d","title":"F"}]}}`, serial, serial))
	}
	var doc []byte
	appFeedFetch = func(_ context.Context, address string, _ int64) ([]byte, error) {
		if address == releases.FeedSignatureAddress {
			return releases.SignFeed(doc, private), nil
		}
		return doc, nil
	}
	listed := func() string {
		list, _, err := readAppCatalog()
		if err != nil || len(list.Entries) != 1 {
			t.Fatalf("the Catalog lists %+v, %v", list, err)
		}
		return list.Entries[0].Application
	}
	if err := os.WriteFile(table, catalogDoc(`{"serial":1,"entries":[{"application":"installed-1","title":"I"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	doc = feed(2)
	if err := refreshAppFeed(t.Context()); err != nil {
		t.Fatal(err)
	}
	doc = feed(1)
	if !errors.Is(refreshAppFeed(t.Context()), errOlderFeed) {
		t.Fatal("an older feed was not refused")
	}
	if got := listed(); got != "feed-2" {
		t.Fatalf("after an older feed the Catalog lists %s", got)
	}
	if err := os.WriteFile(table, catalogDoc(`{"serial":3,"entries":[{"application":"installed-3","title":"I"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := listed(); got != "installed-3" {
		t.Fatalf("with a newer installation the Catalog lists %s", got)
	}
	fetched := false
	appFeedFetch = func(context.Context, string, int64) ([]byte, error) {
		fetched = true
		return nil, errors.New("no network")
	}
	appFeedKey = func() ed25519.PublicKey { return nil }
	startAppFeedRead()
	if fetched {
		t.Fatal("a build with no release key read the feed")
	}
}
