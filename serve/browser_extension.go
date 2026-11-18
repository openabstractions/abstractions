package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// A browser extension that calls the gateway window is named in its
// first-use question by the browser's own record of the installed extension
// (inference ruling 39). The record is display text the extension wrote: the
// question shows it as unverified, and it decides nothing. A record that
// cannot be read leaves the name empty and writes a log line.

// browserKind is the family of a browser's installed-extension record.
type browserKind int

const (
	browserUnknown browserKind = iota
	browserChromium
	browserFirefox
)

// browser is a browser program as the question names it, and where its
// profiles keep their records.
type browser struct {
	name string
	kind browserKind
	// dirs are the browser's user data folders, relative to the account's
	// local application data (Windows), application support (macOS) or
	// configuration (Linux) folder, each holding profile folders.
	dirs []string
	// signers are the publishers whose verified signature makes a program
	// of this name this browser: the Authenticode signer's name on Windows,
	// and the Developer ID Application certificate's organization on macOS.
	signers []string
}

// knownBrowsers maps a browser executable's lowercase base name, without
// .exe, to the browser.
var knownBrowsers = map[string]browser{
	"chrome":         {"Chrome", browserChromium, []string{filepath.Join("Google", "Chrome", "User Data"), filepath.Join("Google", "Chrome"), "google-chrome"}, []string{"Google LLC"}},
	"google chrome":  {"Chrome", browserChromium, []string{filepath.Join("Google", "Chrome")}, []string{"Google LLC"}},
	"msedge":         {"Edge", browserChromium, []string{filepath.Join("Microsoft", "Edge", "User Data"), "microsoft-edge"}, []string{"Microsoft Corporation"}},
	"microsoft edge": {"Edge", browserChromium, []string{"Microsoft Edge"}, []string{"Microsoft Corporation"}},
	"brave":          {"Brave", browserChromium, []string{filepath.Join("BraveSoftware", "Brave-Browser", "User Data"), filepath.Join("BraveSoftware", "Brave-Browser")}, []string{"Brave Software, Inc."}},
	"brave browser":  {"Brave", browserChromium, []string{filepath.Join("BraveSoftware", "Brave-Browser")}, []string{"Brave Software, Inc."}},
	"vivaldi":        {"Vivaldi", browserChromium, []string{filepath.Join("Vivaldi", "User Data"), "Vivaldi", "vivaldi"}, []string{"Vivaldi Technologies AS"}},
	"chromium":       {"Chromium", browserChromium, []string{filepath.Join("Chromium", "User Data"), "Chromium", "chromium"}, nil},
	"firefox":        {"Firefox", browserFirefox, []string{filepath.Join("Mozilla", "Firefox", "Profiles"), filepath.Join("Firefox", "Profiles")}, []string{"Mozilla Corporation"}},
}

// browserOf is the browser the bound program is: a known browser by its
// executable's name, or the executable's own name.
func browserOf(program string) browser {
	base := filepath.Base(strings.ReplaceAll(program, `\`, "/"))
	stem := strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
	if b, ok := knownBrowsers[stem]; ok {
		return b
	}
	name := strings.TrimSuffix(base, filepath.Ext(base))
	if name == "" || name == "." || name == "/" {
		name = "this program"
	}
	return browser{name: name}
}

// browserProfileRoots are the folders that hold b's profile folders. Tests
// replace it with a fixture profile.
var browserProfileRoots = func(b browser) []string {
	var bases []string
	switch runtime.GOOS {
	case "windows":
		if local, err := layout.AccountLocalAppData(); err == nil {
			bases = append(bases, local)
		}
		if roaming := os.Getenv("APPDATA"); roaming != "" {
			bases = append(bases, roaming)
		}
	case "darwin":
		if home, err := layout.AccountHome(); err == nil {
			bases = append(bases, filepath.Join(home, "Library", "Application Support"))
		}
	default:
		if home, err := layout.AccountHome(); err == nil {
			bases = append(bases, filepath.Join(home, ".config"), filepath.Join(home, ".mozilla", "firefox"))
		}
	}
	var roots []string
	for _, base := range bases {
		for _, dir := range b.dirs {
			roots = append(roots, filepath.Join(base, dir))
		}
		if b.kind == browserFirefox {
			roots = append(roots, base)
		}
	}
	return roots
}

// maxRecordBytes bounds one browser record file read for a name.
const maxRecordBytes = 16 << 20

// maxExtensionTitle bounds the name shown, in runes.
const maxExtensionTitle = 80

// extensionDisplay is how the first-use question names the extension at
// origin that called through program, the bound browser. publisher is the
// verified code evidence of the bound program. Any local program can send an
// extension's Origin header, and the display is given only to a program that
// is a known browser by its file name and by its verified signer. ok is false
// for every other program; its question names the program itself.
func (r *runtimeRights) extensionDisplay(program, origin string, publisher asks.Publisher) (asks.ExtensionDisplay, bool) {
	b := browserOf(program)
	if b.kind == browserUnknown || !verifiedBrowser(b, publisher) {
		r.reportExtension(fmt.Errorf("inference: %s sent the extension origin %s and is no browser whose signer OpenAbstractions verified; its question names the program", program, origin))
		return asks.ExtensionDisplay{}, false
	}
	title, err := installedExtensionTitle(b, origin)
	if err != nil {
		r.reportExtension(fmt.Errorf("inference: the name of %s in %s could not be read: %w", origin, b.name, err))
	}
	return asks.ExtensionDisplay{Origin: origin, Title: title, Browser: displayText(b.name)}, true
}

// verifiedBrowser is browserSigned. Tests that run as a fixture browser
// replace it.
var verifiedBrowser = browserSigned

// browserSigned reports whether publisher is a verified signature by one of
// b's signers: that Authenticode signer name, or a macOS Developer ID
// Application certificate of that organization.
func browserSigned(b browser, publisher asks.Publisher) bool {
	if !publisher.Trusted {
		return false
	}
	for _, signer := range b.signers {
		if publisher.Subject == signer || strings.HasPrefix(publisher.Subject, "Developer ID Application: "+signer+" (") {
			return true
		}
	}
	return false
}

func (r *runtimeRights) reportExtension(err error) {
	runtimeDiagnostic(logstore.LevelWarn, err.Error())
}

// installedExtensionTitle reads the extension's name from the browser's
// installed-extension record in each of its profiles: the first profile that
// records the extension names it. A reading is kept for titleLifetime, so a
// browser that calls again while its question is pending reads no files.
func installedExtensionTitle(b browser, origin string) (string, error) {
	key := b.name + "\x00" + origin
	titlesMu.Lock()
	kept, ok := titles[key]
	titlesMu.Unlock()
	if ok && time.Since(kept.at) < titleLifetime {
		return kept.title, kept.err
	}
	title, err := readExtensionTitle(b, origin)
	titlesMu.Lock()
	if len(titles) >= maxTitles {
		clear(titles)
	}
	titles[key] = titleReading{title: title, err: err, at: time.Now()}
	titlesMu.Unlock()
	return title, err
}

// titleLifetime is how long one reading of an extension's name is reused;
// maxTitles bounds the readings kept.
const (
	titleLifetime = time.Minute
	maxTitles     = 64
)

type titleReading struct {
	title string
	err   error
	at    time.Time
}

var (
	titlesMu sync.Mutex
	titles   = map[string]titleReading{}
)

// readExtensionTitle reads the extension's name from the browser's record.
func readExtensionTitle(b browser, origin string) (string, error) {
	var lookup func(profile, key string) (string, bool)
	var key string
	switch {
	case b.kind == browserChromium && strings.HasPrefix(origin, "chrome-extension://"):
		key, lookup = strings.TrimPrefix(origin, "chrome-extension://"), chromiumExtensionTitle
	case b.kind == browserFirefox && strings.HasPrefix(origin, "moz-extension://"):
		key, lookup = strings.TrimPrefix(origin, "moz-extension://"), firefoxExtensionTitle
	case b.kind == browserUnknown:
		return "", errors.New("the program is no browser OpenAbstractions knows")
	default:
		return "", errors.New("the origin is not this browser's kind of extension")
	}
	for _, root := range browserProfileRoots(b) {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if title, ok := lookup(filepath.Join(root, name), key); ok {
				return displayText(title), nil
			}
		}
	}
	return "", errors.New("no profile records it")
}

// readRecord reads a browser record file within maxRecordBytes.
func readRecord(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxRecordBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxRecordBytes)
	}
	return raw, nil
}

// chromiumExtensionTitle reads extension id's name in one Chromium profile:
// from the profile's preferences, which record each extension's manifest or
// its folder, and else from the newest version folder under Extensions.
func chromiumExtensionTitle(profile, id string) (string, bool) {
	for _, file := range []string{"Secure Preferences", "Preferences"} {
		raw, err := readRecord(filepath.Join(profile, file))
		if err != nil {
			continue
		}
		var prefs struct {
			Extensions struct {
				Settings map[string]struct {
					Manifest *chromiumManifest `json:"manifest"`
					Path     string            `json:"path"`
				} `json:"settings"`
			} `json:"extensions"`
		}
		if json.Unmarshal(raw, &prefs) != nil {
			continue
		}
		setting, ok := prefs.Extensions.Settings[id]
		if !ok {
			continue
		}
		// The record names an installed extension's folder under the
		// profile's Extensions, and an unpacked one's by its absolute path.
		// Only a folder on this machine is read.
		folder := setting.Path
		switch {
		case folder == "":
		case filepath.IsAbs(folder):
			if strings.HasPrefix(folder, `\\`) || strings.HasPrefix(folder, "//") {
				folder = ""
			}
		case filepath.IsLocal(folder):
			folder = filepath.Join(profile, "Extensions", folder)
		default:
			folder = ""
		}
		if setting.Manifest != nil {
			if title := setting.Manifest.title(folder); title != "" {
				return title, true
			}
		}
		if folder != "" {
			if title, ok := manifestTitle(folder); ok {
				return title, true
			}
		}
	}
	versions, err := os.ReadDir(filepath.Join(profile, "Extensions", id))
	if err != nil {
		return "", false
	}
	for i := len(versions) - 1; i >= 0; i-- {
		if versions[i].IsDir() {
			if title, ok := manifestTitle(filepath.Join(profile, "Extensions", id, versions[i].Name())); ok {
				return title, true
			}
		}
	}
	return "", false
}

type chromiumManifest struct {
	Name          string `json:"name"`
	DefaultLocale string `json:"default_locale"`
}

// messageKey is a manifest's localized name, __MSG_<key>__.
var messageKey = regexp.MustCompile(`^__MSG_([A-Za-z0-9_@]+)__$`)

// title is the manifest's name, its localized message read from folder's
// default locale when it names one.
func (m chromiumManifest) title(folder string) string {
	match := messageKey.FindStringSubmatch(m.Name)
	if match == nil {
		return m.Name
	}
	if folder == "" || m.DefaultLocale == "" || strings.ContainsAny(m.DefaultLocale, `/\.`) {
		return ""
	}
	raw, err := readRecord(filepath.Join(folder, "_locales", m.DefaultLocale, "messages.json"))
	if err != nil {
		return ""
	}
	var messages map[string]struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &messages) != nil {
		return ""
	}
	for key, message := range messages {
		if strings.EqualFold(key, match[1]) {
			return message.Message
		}
	}
	return ""
}

// manifestTitle reads the name of the extension installed in folder.
func manifestTitle(folder string) (string, bool) {
	raw, err := readRecord(filepath.Join(folder, "manifest.json"))
	if err != nil {
		return "", false
	}
	var m chromiumManifest
	if json.Unmarshal(raw, &m) != nil {
		return "", false
	}
	title := m.title(folder)
	return title, title != ""
}

// firefoxUUIDs is the profile preference that maps each add-on id to its
// per-profile moz-extension UUID.
var firefoxUUIDs = regexp.MustCompile(`(?m)^user_pref\("extensions\.webextensions\.uuids",\s*("(?:[^"\\]|\\.)*")\);`)

// firefoxExtensionTitle reads the name of the add-on whose moz-extension UUID
// is uuid in one Firefox profile: prefs.js maps the UUID to the add-on id, and
// extensions.json records the add-on's name.
func firefoxExtensionTitle(profile, uuid string) (string, bool) {
	raw, err := readRecord(filepath.Join(profile, "prefs.js"))
	if err != nil {
		return "", false
	}
	match := firefoxUUIDs.FindSubmatch(raw)
	if match == nil {
		return "", false
	}
	var encoded string
	if json.Unmarshal(match[1], &encoded) != nil {
		return "", false
	}
	var uuids map[string]string
	if json.Unmarshal([]byte(encoded), &uuids) != nil {
		return "", false
	}
	addon := ""
	for id, u := range uuids {
		if strings.EqualFold(u, uuid) {
			addon = id
		}
	}
	if addon == "" {
		return "", false
	}
	raw, err = readRecord(filepath.Join(profile, "extensions.json"))
	if err != nil {
		return "", false
	}
	var record struct {
		Addons []struct {
			ID            string `json:"id"`
			DefaultLocale struct {
				Name string `json:"name"`
			} `json:"defaultLocale"`
		} `json:"addons"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return "", false
	}
	for _, a := range record.Addons {
		if a.ID == addon && a.DefaultLocale.Name != "" {
			return a.DefaultLocale.Name, true
		}
	}
	return "", false
}

// displayText is s as a question shows it: control and format characters
// removed, spaces collapsed, and at most maxExtensionTitle runes.
func displayText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxExtensionTitle {
		s = string([]rune(s)[:maxExtensionTitle-1]) + "…"
	}
	return s
}
