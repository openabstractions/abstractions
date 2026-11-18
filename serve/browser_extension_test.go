package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The extension's name comes from the browser's own installed-extension
// record: a Chromium profile's preferences (its manifest, localized through
// the extension's default locale) or the newest version folder under
// Extensions, and a Firefox profile's prefs.js UUID map with extensions.json.
// A program that is no known browser, an origin of the other browser's kind
// and an extension no profile records name nothing.
func TestInstalledExtensionTitleReadsTheBrowsersRecord(t *testing.T) {
	root := t.TempDir()
	prefsID, folderID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	// A record whose folder leaves the profile, or names another machine's
	// share, is not followed: only the extension's own folder is read.
	escapeID, shareID := "dddddddddddddddddddddddddddddddd", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	writeStateFile(t, filepath.Join(root, "Outside", "manifest.json"), `{"name":"Followed outside"}`)
	writeStateFile(t, filepath.Join(root, "Profile 2", "Preferences"),
		`{"extensions":{"settings":{"`+escapeID+`":{"path":"../../Outside"},"`+shareID+`":{"path":"\\\\server\\share\\ext"}}}}`)
	writeStateFile(t, filepath.Join(root, "Default", "Preferences"),
		`{"extensions":{"settings":{"`+prefsID+`":{"manifest":{"name":"Ollama\u200b UI\n"}}}}}`)
	writeStateFile(t, filepath.Join(root, "Profile 1", "Extensions", folderID, "0.9_0", "manifest.json"), `{"name":"Old name"}`)
	writeStateFile(t, filepath.Join(root, "Profile 1", "Extensions", folderID, "1.2_0", "manifest.json"),
		`{"name":"__MSG_appName__","default_locale":"en_US"}`)
	writeStateFile(t, filepath.Join(root, "Profile 1", "Extensions", folderID, "1.2_0", "_locales", "en_US", "messages.json"),
		`{"APPNAME":{"message":"Page Assist"}}`)
	firefox := t.TempDir()
	uuid := "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	writeStateFile(t, filepath.Join(firefox, "abcd.default-release", "prefs.js"),
		`user_pref("browser.startup.page", 3);`+"\n"+`user_pref("extensions.webextensions.uuids", "{\"page-assist@n4ze3m\":\"`+uuid+`\"}");`+"\n")
	writeStateFile(t, filepath.Join(firefox, "abcd.default-release", "extensions.json"),
		`{"addons":[{"id":"page-assist@n4ze3m","defaultLocale":{"name":"Page Assist for Firefox"}}]}`)
	clearExtensionTitles(t)
	saved := browserProfileRoots
	browserProfileRoots = func(b browser) []string {
		if b.kind == browserFirefox {
			return []string{firefox}
		}
		return []string{filepath.Join(root, "missing"), root}
	}
	t.Cleanup(func() { browserProfileRoots = saved })

	chrome := browserOf(`C:\Program Files\Google\Chrome\Application\chrome.exe`)
	if chrome.name != "Chrome" || chrome.kind != browserChromium {
		t.Fatalf("chrome.exe reads as %+v", chrome)
	}
	if b := browserOf("/Applications/Firefox.app/Contents/MacOS/firefox"); b.name != "Firefox" || b.kind != browserFirefox {
		t.Fatalf("firefox reads as %+v", b)
	}
	if b := browserOf(`C:\tools\curl.exe`); b.name != "curl" || b.kind != browserUnknown {
		t.Fatalf("curl.exe reads as %+v", b)
	}
	for origin, want := range map[string]string{
		"chrome-extension://" + prefsID:                 "Ollama UI",
		"chrome-extension://" + folderID:                "Page Assist",
		"chrome-extension://" + strings.Repeat("c", 32): "",
		"chrome-extension://" + escapeID:                "",
		"chrome-extension://" + shareID:                 "",
	} {
		if got, _ := installedExtensionTitle(chrome, origin); got != want {
			t.Errorf("%s: %q, want %q", origin, got, want)
		}
	}
	if got, err := installedExtensionTitle(browserOf("firefox.exe"), "moz-extension://"+uuid); err != nil || got != "Page Assist for Firefox" {
		t.Errorf("Firefox: %q %v", got, err)
	}
	if got, err := installedExtensionTitle(chrome, "moz-extension://"+uuid); got != "" || err == nil {
		t.Errorf("a Firefox origin in Chrome: %q %v", got, err)
	}
	if got, err := installedExtensionTitle(browserOf(`C:\tools\curl.exe`), "chrome-extension://"+prefsID); got != "" || err == nil {
		t.Errorf("a program that is no browser: %q %v", got, err)
	}
	if got := displayText(strings.Repeat("x", 100)); len([]rune(got)) != maxExtensionTitle || !strings.HasSuffix(got, "…") {
		t.Errorf("a long name reads %q", got)
	}
}

// clearExtensionTitles forgets the extension names read so far, now and when
// the test ends, for a test that replaces the browser profiles.
func clearExtensionTitles(t *testing.T) {
	t.Helper()
	forget := func() {
		titlesMu.Lock()
		clear(titles)
		titlesMu.Unlock()
	}
	forget()
	t.Cleanup(forget)
}
