//go:build windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/placetest"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// The places history holds what 0.9.0 saved for programs started through a
// junction, through an 8.3 short name, from a folder whose name ends in a
// space and from one whose name ends in a dot: a registration, an enrolled
// agent and a saved permission each, where 0.9.0 could write them, and in
// programs/places.json every probe it started beside them with the subject
// it read and its decision on each of the place's rules.

// accountHistoryPlaceFiles are the place programs under the places folder,
// each made with manifestPE of its name, as the writer made them.
var accountHistoryPlaceFiles = []struct{ rel, name string }{
	{`real\junctioned.exe`, "junctioned"}, {`real\sibling.exe`, "sibling"},
	{`Long Program Folder\longprogramname.exe`, "longprogramname"},
	{`Long Program Folder\longprogramother.exe`, "longprogramother"},
	{`spaced \spaced.exe`, "spaced"}, {`spaced\spaced.exe`, "spaced-trimmed"},
	{`dotted.\dotted.exe`, "dotted"}, {`dotted\dotted.exe`, "dotted-trimmed"},
}

// accountHistoryPlacesRoot is the places folder of a state folder.
func accountHistoryPlacesRoot(state string) string {
	return filepath.Join(state, "programs", "places")
}

// makeAccountHistoryPlaces makes the places folder under state with each
// program holding content(name), and the junction link to real.
func makeAccountHistoryPlaces(t *testing.T, state string, content func(name string) []byte) {
	t.Helper()
	root := accountHistoryPlacesRoot(state)
	if err := os.MkdirAll(state, 0o700); err != nil || ensurePrivateFolders(state, filepath.Join("programs", "places")) != nil {
		t.Fatal("places folder", err)
	}
	for _, dir := range []string{"real", "Long Program Folder", "spaced", "dotted", "spaced ", "dotted."} {
		if err := os.Mkdir(placetest.Verbatim(root+`\`+dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	makeJunction(t, filepath.Join(root, "link"), filepath.Join(root, "real"))
	writeAccountHistoryPlaces(t, state, content)
}

// writeAccountHistoryPlaces writes content(name) into each place program.
func writeAccountHistoryPlaces(t *testing.T, state string, content func(name string) []byte) {
	t.Helper()
	for _, f := range accountHistoryPlaceFiles {
		if err := os.WriteFile(placetest.Verbatim(accountHistoryPlacesRoot(state)+`\`+f.rel), content(f.name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// accountHistoryPlaceKeys adds {{KEY:places/<name>}} for each place program
// under to.
func accountHistoryPlaceKeys(t *testing.T, to string, marks map[string]string) {
	t.Helper()
	for _, f := range accountHistoryPlaceFiles {
		file, err := os.Open(placetest.Verbatim(accountHistoryPlacesRoot(to) + `\` + f.rel))
		if err != nil {
			t.Fatal(err)
		}
		key, err := fileid.FileKeyOf(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		marks["{{KEY:places/"+f.name+"}}"] = key
	}
}

// accountHistoryPlaceSpellings is the spelling each probe is started by,
// with its place: junction, short, spaced or dotted.
func accountHistoryPlaceSpellings(t *testing.T, state string) map[string][2]string {
	t.Helper()
	root := accountHistoryPlacesRoot(state)
	long := placetest.Verbatim(root)
	short := func(p string) string {
		s, err := placetest.ShortName(p)
		if err != nil {
			t.Fatalf("short name of %s: %v; the history needs one", p, err)
		}
		if filepath.Base(s) == filepath.Base(p) || filepath.Base(filepath.Dir(s)) == filepath.Base(filepath.Dir(p)) {
			t.Fatalf("%s has no short name on this volume; the history needs one", p)
		}
		return filepath.Join(root, filepath.Base(filepath.Dir(s)), filepath.Base(s))
	}
	return map[string][2]string{
		"junction":         {"junction", filepath.Join(root, "link", "junctioned.exe")},
		"junction-target":  {"junction", filepath.Join(root, "real", "junctioned.exe")},
		"junction-sibling": {"junction", filepath.Join(root, "link", "sibling.exe")},
		"short":            {"short", short(filepath.Join(root, "Long Program Folder", "longprogramname.exe"))},
		"short-long":       {"short", filepath.Join(root, "Long Program Folder", "longprogramname.exe")},
		"short-other":      {"short", short(filepath.Join(root, "Long Program Folder", "longprogramother.exe"))},
		"spaced":           {"spaced", long + `\spaced \spaced.exe`},
		"spaced-trimmed":   {"spaced", filepath.Join(root, "spaced", "spaced.exe")},
		"dotted":           {"dotted", long + `\dotted.\dotted.exe`},
		"dotted-trimmed":   {"dotted", filepath.Join(root, "dotted", "dotted.exe")},
	}
}

// startedImage starts the program at spelling suspended, reads its image
// name as identity reads a connected peer's, and stops it.
func startedImage(t *testing.T, spelling string) string {
	t.Helper()
	app, _ := windows.UTF16PtrFromString(spelling)
	line, _ := windows.UTF16PtrFromString(`"` + spelling + `"`)
	si := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{}))}
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(app, line, nil, nil, false, windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW, nil, nil, &si, &pi); err != nil {
		t.Fatalf("start %s: %v", spelling, err)
	}
	defer windows.CloseHandle(pi.Process)
	defer windows.CloseHandle(pi.Thread)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	err := windows.QueryFullProcessImageName(pi.Process, 0, &buf[0], &n)
	windows.TerminateProcess(pi.Process, 1)
	windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	if err != nil {
		t.Fatalf("image of %s: %v", spelling, err)
	}
	return windows.UTF16ToString(buf[:n])
}

// accountHistoryPlacesRecord is programs/places.json of the places history.
type accountHistoryPlacesRecord struct {
	Probes map[string]struct {
		Place, Launched, Image, Subject string
		Decisions                       map[string]bool
	}
	Enrolled map[string]string
	Outcomes map[string]string
}

// Every saved permission and enrolled agent 0.9.0 wrote for a program started
// through a junction, an 8.3 short name, a folder ending in a space and one
// ending in a dot is found after the update by the spelling 0.9.0 saved. Each
// probe started beside them, by the same spelling as in 0.9.0, gets the
// decision 0.9.0 gave it on each of its place's rules: the junction's
// target, a sibling, the trimmed neighbour of the spaced and the dotted
// folder and another 8.3 file are refused where 0.9.0 refused them. Where
// 0.9.0 saved no permission, as for the spaced and the dotted folder, the
// place's rule stays refused.
func TestAccountHistory090ProgramPlaces(t *testing.T) {
	owned, err := fileid.Resolve(context.Background(), fileid.Self, privatetest.Dir(t), fileid.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(owned.Path(), "private")
	runnable, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "where.exe"))
	if err != nil {
		t.Fatal(err)
	}
	makeAccountHistoryPlaces(t, state, func(string) []byte { return runnable })
	spellings := accountHistoryPlaceSpellings(t, state)
	images := map[string]string{}
	for label, s := range spellings {
		images[label] = startedImage(t, s[1])
	}
	writeAccountHistoryPlaces(t, state, func(name string) []byte { return manifestPE([]byte(name), false) })
	subjects := map[string]string{}
	for label, image := range images {
		// The subject identity names a peer whose image this is.
		program, ok := identity.ProgramAddress(identity.FactsOfPath(image))
		if !ok {
			t.Fatalf("%s: no subject for %s", label, image)
		}
		subjects[label] = program
	}

	a := startAccountHistoryIn(t, state, "places")
	var record accountHistoryPlacesRecord
	raw, err := os.ReadFile(filepath.Join(state, "programs", "places.json"))
	if err != nil || json.Unmarshal(raw, &record) != nil {
		t.Fatalf("the places record: %v", err)
	}
	if len(record.Probes) != len(spellings) {
		t.Fatalf("the history has %d probes, the test starts %d", len(record.Probes), len(spellings))
	}
	gateway, err := applicationsV3Client(t.Context(), a.machine)
	if err != nil {
		t.Fatal(err)
	}
	for _, place := range []string{"junction", "short", "spaced", "dotted"} {
		name := "place-" + place
		got, err := gateway.ReadAgentEnrollment(name)
		state := "none"
		if err == nil && got.Enrollment != nil {
			state = got.Enrollment.State.String()
		}
		want, enrolled := record.Enrolled[name]
		if !enrolled {
			want = "none"
		}
		if err != nil || state != want {
			t.Errorf("%s after the update: %s %v, 0.9.0 left %s (0.9.0's answers: %s; %s)", name, state, err, want, record.Outcomes["enroll "+place], record.Outcomes["rule "+place])
		}
	}
	decided := 0
	for label, probe := range record.Probes {
		s, ok := spellings[label]
		if !ok || s[0] != probe.Place || s[1] != probe.Launched {
			t.Errorf("%s: the history started %q at %s, the test starts %q at %s", label, probe.Launched, probe.Place, s[1], s[0])
			continue
		}
		subject := rights.Subject{Account: a.self.Account, Program: subjects[label]}
		decisions := probe.Decisions
		if len(decisions) == 0 {
			// 0.9.0 saved no rule for this place: its rule stays refused.
			decisions = map[string]bool{ActionApplicationMessage + " app:place-" + probe.Place: false}
		}
		for rule, permitted := range decisions {
			action, resource, _ := strings.Cut(rule, " ")
			got := a.h.messageRights.policy.DecideContext(t.Context(), subject, action, resource).Outcome == rights.DecisionOutcomePermitted
			decided++
			if got != permitted {
				t.Errorf("%s started as %s (subject %s): %s after the update permitted %v, 0.9.0 permitted %v (as %s)", label, s[1], subjects[label], rule, got, permitted, probe.Subject)
			}
		}
	}
	if decided == 0 {
		t.Fatal("the history holds no decision on a place's rule")
	}
	a.everyRuleKept(t, "places", accountHistoryRightKinds["places"])
	a.noQuestion(t)
}
