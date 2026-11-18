package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// The 0.8.1 records' two program records: inventoryd and lemonaded.
const (
	upgrade081Inventory = "62b7b45973c863d37d6b17968b0c5f5dab2f22573c554148.json"
	upgrade081Lemonade  = "e95003d5e57eac574de09daba7b8766b43ee9f389494f19f.json"
	inventoryProgram    = `C:\Program Files\OpenAbstractions\tools\inventoryd.exe`
	lemonadeProgram     = `C:\Program Files\OpenAbstractions\tools\lemonaded.exe`
)

// composedRuntime starts the shipped runtime on the state prepare writes and
// answers its options and applications host.
func composedRuntime(t *testing.T, prepare func(state string)) (runtimeFlags, *applicationsHost, string) {
	t.Helper()
	composed := make(chan *applicationsHost, 1)
	var state string
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(stateDir string, h *applicationsHost) {
		if stateDir == state {
			composed <- h
		}
	}
	defer func() { runtimeApplicationsComposed = previous }()
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		state = o.stateDir
		prepare(o.stateDir)
		savePriorRegistryPolicy(t, state, installationRule{ActionApplicationManage, "account"},
			installationRule{host.LogHistoryAction, host.LogHistoryResource})
	})
	select {
	case h := <-composed:
		return options, h, state
	default:
		t.Fatal("the runtime composed no applications host")
	}
	return options, nil, ""
}

// requireApplicationsServed reads the OpenCode connection and the
// application list through applications@3, as the Panel does.
func requireApplicationsServed(t *testing.T, options runtimeFlags, h *applicationsHost) {
	t.Helper()
	if h.v3 == nil {
		t.Fatal("the runtime left applications@3 unserved")
	}
	gateway, err := applicationsV3Client(t.Context(), client.NewVerified(options.endpoint, runtimeExpectation(t)))
	if err != nil {
		t.Fatalf("resolve applications@3 as the Panel does: %v", err)
	}
	if enrollment, err := gateway.ReadAgentEnrollment("oa-opencode-integration"); err != nil || enrollment.Outcome == applications.OutcomeUnavailable {
		t.Fatalf("read the OpenCode connection through applications@3: %+v %v", enrollment, err)
	}
	if page, err := gateway.Observe(applications.Query{Limit: 64}); err != nil || page.Outcome == applications.OutcomeUnavailable {
		t.Fatalf("list applications through applications@3: %+v %v", page, err)
	}
}

// programKeys lists the program records the registry serves.
func programKeys(t *testing.T, h *applicationsHost) []string {
	t.Helper()
	records, _, _, _, _, err := h.directory.programRegistrationsFor(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, r := range records {
		keys = append(keys, identity.NormalizeSubjectProgram(r.Key))
	}
	return keys
}

// requireSetAsideLines waits for the runtime's log line and its Activity
// record for each record.
func requireSetAsideLines(t *testing.T, options runtimeFlags, event string, records ...string) {
	t.Helper()
	lines, activity := map[string]bool{}, map[string]bool{}
	var out, diagnostics bytes.Buffer
	// The CLI and activity poll share the existing bounded observation window.
	const (
		recordObservationBudget   = 30 * time.Second
		recordObservationInterval = 200 * time.Millisecond
	)
	for deadline := time.Now().Add(recordObservationBudget); time.Now().Before(deadline); time.Sleep(recordObservationInterval) {
		out.Reset()
		diagnostics.Reset()
		words := "Set aside"
		if event == recordRestoredEvent {
			words = "Took back"
		}
		if err := logsCommand([]string{"--endpoint", options.endpoint, "--timeout", "30s", "--json", "--source", "oa", "--text", words}, &out, &diagnostics); err != nil {
			t.Fatalf("logs: %v\n%s", err, diagnostics.String())
		}
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			row, err := logwire.DecodeViewRow([]byte(line))
			if err != nil {
				t.Fatalf("row %q: %v", line, err)
			}
			for _, record := range records {
				if row.Record.Attrs["oa_event"] == event && row.Record.Attrs["record"] == record && row.Record.Attrs["reason"] != "" {
					activity[record] = true
				} else if strings.Contains(row.Record.Msg, ": "+record+" (") {
					lines[record] = true
				}
			}
		}
		if len(lines) == len(records) && len(activity) == len(records) {
			return
		}
	}
	t.Fatalf("log lines %v and Activity records %v for %v in:\n%s\n%s", lines, activity, records, out.String(), diagnostics.String())
}

// One program record that fails its integrity check, one descriptor that
// does not read, and one file no reader recognizes, beside good records: the
// runtime serves applications@3 and the registry, the good records work, and
// each bad one is set aside byte for byte with a log line and an Activity
// record. The bad program record grants nothing: the registry serves no
// record for it.
func TestTheRuntimeSetsAsideUnreadableRecordsAndServesTheRest(t *testing.T) {
	var corrupted []byte
	unknown := []byte(`{"written_by":"a later OpenAbstractions"}`)
	const unknownName = "0123456789abcdef0123456789abcdef0123456789abcdef.json"
	options, h, state := composedRuntime(t, func(state string) {
		copyUpgradeState(t, upgrade081State, state)
		registrations := filepath.Join(state, "applications-v3", "registrations")
		b, err := os.ReadFile(filepath.Join(registrations, upgrade081Inventory))
		if err != nil {
			t.Fatal(err)
		}
		// One byte changed: the record no longer matches the hash its
		// index entry holds.
		corrupted = bytes.Replace(b, []byte(`"state":"enabled"`), []byte(`"state":"enablex"`), 1)
		if bytes.Equal(corrupted, b) {
			t.Fatal("the fixture changed")
		}
		writeStateFile(t, filepath.Join(registrations, upgrade081Inventory), string(corrupted))
		writeStateFile(t, filepath.Join(registrations, unknownName), string(unknown))
		descriptors := filepath.Join(state, "applications", "descriptors.json")
		b, err = os.ReadFile(descriptors)
		if err != nil {
			t.Fatal(err)
		}
		var rows map[string]json.RawMessage
		if err := json.Unmarshal(b, &rows); err != nil {
			t.Fatal(err)
		}
		rows["broken"] = json.RawMessage(`{"Name":"another","Program":"C:\\nothing.exe"}`)
		b, _ = json.Marshal(rows)
		writeStateFile(t, descriptors, string(b))
	})
	requireApplicationsServed(t, options, h)
	keys := programKeys(t, h)
	if !slices.Contains(keys, identity.NormalizeSubjectProgram(lemonadeProgram)) || slices.Contains(keys, identity.NormalizeSubjectProgram(inventoryProgram)) {
		t.Fatalf("program records served: %v", keys)
	}
	registrations := filepath.Join(state, "applications-v3", "registrations")
	for _, name := range []string{upgrade081Inventory, unknownName} {
		if _, err := os.Lstat(filepath.Join(registrations, name)); !os.IsNotExist(err) {
			t.Fatalf("%s is still in the registrations folder: %v", name, err)
		}
	}
	b, meta := setAsideFile(t, setAsideFolder(registrations), upgrade081Inventory)
	if !bytes.Equal(b, corrupted) || meta.Kind != "program" || meta.Name != identity.NormalizeSubjectProgram(inventoryProgram) || meta.Reason == "" {
		t.Fatalf("set-aside program record %+v changed or misnamed", meta)
	}
	if b, _ := setAsideFile(t, setAsideFolder(registrations), unknownName); !bytes.Equal(b, unknown) {
		t.Fatal("the unrecognized file changed when it was set aside")
	}
	b, meta = setAsideFile(t, setAsideFolder(filepath.Join(state, "applications")), descriptorsItemFile)
	if meta.Kind != "descriptor" || meta.Name != "broken" || !strings.Contains(string(b), `"another"`) {
		t.Fatalf("set-aside descriptor %+v: %s", meta, b)
	}
	if _, ok := h.directory.descriptors["broken"]; ok {
		t.Fatal("the set-aside descriptor is still served")
	}
	requireSetAsideLines(t, options, recordSetAsideEvent, identity.NormalizeSubjectProgram(inventoryProgram), unknownName, "broken")
}

// The 0.9.0 upgrade outage, as a set-aside: a runtime that cannot read the
// 0.8.1 program records (one without retainedCodeMembers) still serves
// applications@3, and sets both records aside byte for byte. The runtime
// that reads them takes both back on the same records and serves them.
func TestARecordSetAsideByAnOlderReaderComesBackAfterTheUpgrade(t *testing.T) {
	retainedEarlierLayouts = false
	t.Cleanup(func() { retainedEarlierLayouts = true })
	options, h, before := composedRuntime(t, func(state string) { copyUpgradeState(t, upgrade081State, state) })
	requireApplicationsServed(t, options, h)
	if keys := programKeys(t, h); len(keys) != 0 {
		t.Fatalf("a reader without the earlier layout served %v", keys)
	}
	registrations := filepath.Join(before, "applications-v3", "registrations")
	for _, name := range []string{upgrade081Inventory, upgrade081Lemonade} {
		want, err := os.ReadFile(filepath.Join(upgrade081State, "applications-v3", "registrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := setAsideFile(t, setAsideFolder(registrations), name); !bytes.Equal(b, want) {
			t.Fatalf("%s changed when it was set aside", name)
		}
	}
	requireSetAsideLines(t, options, recordSetAsideEvent, identity.NormalizeSubjectProgram(inventoryProgram), identity.NormalizeSubjectProgram(lemonadeProgram))

	retainedEarlierLayouts = true
	options, h, after := composedRuntime(t, func(state string) {
		for _, folder := range []string{"applications", "applications-v3"} {
			copyRecords(t, filepath.Join(before, folder), filepath.Join(state, folder))
		}
	})
	requireApplicationsServed(t, options, h)
	keys := programKeys(t, h)
	for _, program := range []string{inventoryProgram, lemonadeProgram} {
		if !slices.Contains(keys, identity.NormalizeSubjectProgram(program)) {
			t.Fatalf("the upgraded runtime did not take back %s: %v", program, keys)
		}
	}
	if items, _ := setAsideItems(setAsideFolder(filepath.Join(after, "applications-v3", "registrations"))); len(items) != 0 {
		t.Fatalf("records stay set aside after the upgrade: %v", items)
	}
	requireSetAsideLines(t, options, recordRestoredEvent, identity.NormalizeSubjectProgram(inventoryProgram), identity.NormalizeSubjectProgram(lemonadeProgram))
}

// copyRecords copies the record files of a state folder whose runtime still
// runs. Its .lock files are held by that runtime and carry no records; an
// upgrade's new runtime starts without them.
func copyRecords(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.HasSuffix(entry.Name(), ".lock") {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}
