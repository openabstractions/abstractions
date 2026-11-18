//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
	"golang.org/x/sys/windows"
)

const testChain = "0123456789abcdef0123456789abcdef"

// withChoiceFakes gives the modes recorded facts, adders that record the
// rows they add, and a step claim of the test's own.
func withChoiceFakes(t *testing.T, facts setup.ChoiceFacts, added func(setup.ChoiceRow)) {
	t.Helper()
	savedFacts, savedAdders, savedName, savedFolder := setupChoicesFacts, setupAdders, setupStepClaimName, setupChoicesFolder
	t.Cleanup(func() {
		setupChoicesFacts, setupAdders, setupStepClaimName, setupChoicesFolder = savedFacts, savedAdders, savedName, savedFolder
	})
	folder := filepath.Join(t.TempDir(), "setup-choices")
	setupChoicesFolder = func() (string, bool) { return folder, true }
	setupStepClaimName = `Local\OpenAbstractions.SetupStep.` + strings.ReplaceAll(t.Name(), "/", ".")
	setupChoicesFacts = func(context.Context, bool) (setup.ChoiceFacts, error) { return facts, nil }
	record := func(_ context.Context, _ *servicePanel, chain string, row setup.ChoiceRow) error {
		if chain != testChain {
			t.Errorf("the adder got the nonce %q", chain)
		}
		added(row)
		return nil
	}
	setupAdders = map[string]func(context.Context, *servicePanel, string, setup.ChoiceRow) error{
		setup.ChoiceIntegration: record, setup.ChoiceChat: record, setup.ChoicePictures: record,
	}
}

func choiceFacts() setup.ChoiceFacts {
	return setup.ChoiceFacts{Fresh: true, Agents: []setup.ChoiceAgent{
		{App: "fixture", Title: "Fixture Agent", Version: "1.0.0", Bytes: 14 << 20, Present: true, Addable: true},
		{App: "absent", Title: "Absent Agent", Version: "1.0.0", Bytes: 1, Addable: true},
	}}
}

// The rows mode writes one document with the agents group, the ticked row
// and its size; adding takes only ids the rows hold.
func TestSetupChoicesDocumentAndAddingAgree(t *testing.T) {
	var added []string
	withChoiceFakes(t, choiceFacts(), func(r setup.ChoiceRow) { added = append(added, r.ID) })
	var out strings.Builder
	if code := runSetupChoices(t.Context(), "fresh", testChain, "15000", &out); code != setupChoicesAnswered {
		t.Fatalf("rows exit %d", code)
	}
	var doc setupChoicesDocument
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 || doc.LicencesLabel != "Licences:" || len(doc.Groups) != 1 || doc.Groups[0].ID != "agents" ||
		len(doc.Groups[0].Rows) != 1 || doc.Groups[0].Rows[0] != (setupChoicesRow{ID: "integration:fixture",
		Name: "OpenAbstractions for Fixture Agent", Reason: "Fixture Agent is on this PC", Size: 14 << 20, Ticked: true}) {
		t.Fatalf("document %s", out.String())
	}
	if code := runSetupChoices(t.Context(), "fresh", "../escape", "15000", &out); code != setupChoicesRefused {
		t.Fatalf("a malformed nonce gave exit %d", code)
	}
	if code := runSetupAdd(t.Context(), testChain, "integration:fixture,integration:absent,chat"); code != setupChoicesAnswered {
		t.Fatalf("adding exit %d", code)
	}
	if len(added) != 1 || added[0] != "integration:fixture" {
		t.Fatalf("added %v", added)
	}
}

// Setup starts --setup-add and --finish in either order. Adding that finds
// the step claim held waits and then runs; Finish that finds it held opens
// the Panel and runs no step.
func TestSetupAddAndFinishShareTheStepClaim(t *testing.T) {
	t.Run("finish first", func(t *testing.T) {
		var finished atomic.Bool
		done := make(chan setup.ChoiceRow, 1)
		withChoiceFakes(t, choiceFacts(), func(r setup.ChoiceRow) {
			if !finished.Load() {
				t.Error("the chat part ran while Finish held the step claim")
			}
			done <- r
		})
		release, acquired, err := setupStepClaim()
		if err != nil || !acquired {
			t.Fatalf("claim = %v %v", acquired, err)
		}
		exit := make(chan error, 1)
		go func() {
			exit <- addSetupPart(t.Context(), nil, testChain, setup.ChoiceRow{ID: setup.ChoiceChat, Kind: setup.ChoiceChat})
		}()
		finished.Store(true)
		release()
		select {
		case err := <-exit:
			if err != nil {
				t.Fatal(err)
			}
		case <-t.Context().Done():
			t.Fatal("the chat part never took the claim")
		}
		if (<-done).ID != setup.ChoiceChat {
			t.Fatal("adding added another row")
		}
	})
	t.Run("adding first", func(t *testing.T) {
		withChoiceFakes(t, choiceFacts(), func(setup.ChoiceRow) {})
		release, err := waitSetupStepClaim(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		open, err := runSetupStep(t.Context(), nil, nil, true)
		if err != nil || !open {
			t.Fatalf("Finish while adding holds the claim = %v, %v", open, err)
		}
	})
}

// The Chat row's step holds nothing but chat.
func TestChatChoiceStepIsChatAlone(t *testing.T) {
	var step setup.SetupStep
	step.Owners.Pictures = &setup.StepPictures{}
	step.Owners.Video = &setup.StepVideo{}
	step.Owners.Selected = func(context.Context, string) (bool, error) { return false, nil }
	step = chatChoiceStep(step, testChain)
	if step.Owners.Pictures != nil || step.Owners.Video != nil {
		t.Fatal("ticking Chat runs a step that can add pictures or videos")
	}
	if got := step.Owners.ApprovalOccurrence(); got != setup.SetupAddOccurrence(testChain) {
		t.Fatalf("the step's approval is %q", got)
	}
}

func twoAgents() setup.ChoiceFacts {
	f := choiceFacts()
	f.Agents = append(f.Agents, setup.ChoiceAgent{App: "second", Title: "Second Agent", Version: "1.0.0", Bytes: 1, Present: true, Addable: true})
	return f
}

// Finish records the chosen parts under its nonce. A part that is added
// leaves the record, a failed one stays with its reason and is not run
// again by itself, and a part a restart interrupted continues at the
// Presenter's start. While a part waits, the page does not offer it.
func TestSetupAddRecordsPartsAndResumes(t *testing.T) {
	var added []string
	withChoiceFakes(t, twoAgents(), func(r setup.ChoiceRow) { added = append(added, r.ID) })
	fail := func(_ context.Context, _ *servicePanel, _ string, r setup.ChoiceRow) error {
		if r.ID == "integration:second" {
			return errors.New("the package was refused")
		}
		added = append(added, r.ID)
		return nil
	}
	setupAdders[setup.ChoiceIntegration] = fail
	if code := runSetupAdd(t.Context(), testChain, "integration:fixture,integration:second,chat"); code != setupChoicesUnread {
		t.Fatalf("adding exit %d", code)
	}
	path, _ := setupAddRecordPath(testChain)
	record := readSetupAddRecord(path)
	if len(record.Parts) != 1 || record.Parts["integration:second"] != "the package was refused" {
		t.Fatalf("record %v", record.Parts)
	}
	added = nil
	resumeSetupAdd(t.Context())
	if len(added) != 0 {
		t.Fatalf("a failed part ran again by itself: %v", added)
	}
	// A restart in the middle of adding leaves the part waiting.
	changeSetupAddRecord(t.Context(), testChain, func(parts map[string]string) { parts["integration:fixture"] = "" })
	var out strings.Builder
	if code := runSetupChoices(t.Context(), "fresh", "fedcba9876543210fedcba9876543210", "15000", &out); code != setupChoicesAnswered {
		t.Fatalf("rows exit %d", code)
	}
	if strings.Contains(out.String(), "integration:fixture") {
		t.Fatalf("the page offers a part a Finish still adds: %s", out.String())
	}
	resumeSetupAdd(t.Context())
	if len(added) != 1 || added[0] != "integration:fixture" {
		t.Fatalf("the Presenter's start continued %v", added)
	}
	if record := readSetupAddRecord(path); len(record.Parts) != 1 || record.Parts["integration:second"] == "" {
		t.Fatalf("after resuming the record holds %v; only the failed part stays", record.Parts)
	}
}

// An update shows the page only for rows the window did not show before;
// rows count as shown once the window says it showed them.
func TestShownRowsAreThoseTheWindowShowed(t *testing.T) {
	withChoiceFakes(t, choiceFacts(), func(setup.ChoiceRow) {})
	rows := func() string {
		var out strings.Builder
		if code := runSetupChoices(t.Context(), "update", testChain, "15000", &out); code != setupChoicesAnswered {
			t.Fatalf("rows exit %d", code)
		}
		return out.String()
	}
	if !strings.Contains(rows(), "integration:fixture") {
		t.Fatal("a new row is not offered")
	}
	if !strings.Contains(rows(), "integration:fixture") {
		t.Fatal("rows the window never showed count as shown")
	}
	if code := runSetupChoicesShown(t.Context(), testChain); code != setupChoicesAnswered {
		t.Fatalf("shown exit %d", code)
	}
	if strings.Contains(rows(), "integration:fixture") {
		t.Fatal("an update offers again what the window showed")
	}
	if code := runSetupChoicesShown(t.Context(), "../escape"); code != setupChoicesRefused {
		t.Fatalf("a malformed nonce gave exit %d", code)
	}
}

// Another installation running (Windows Installer 1618) or downloads that
// are unavailable make a part wait and try again; other failures end it.
func TestAPartWaitsWhileAnotherInstallationRuns(t *testing.T) {
	saved := setupAddRetryWait
	t.Cleanup(func() { setupAddRetryWait = saved })
	waits := 0
	setupAddRetryWait = func(context.Context, int) error { waits++; return nil }
	answers := []error{setup.ErrFixupInstallerBusy, setup.ErrDownloadsUnavailable, nil}
	if err := retryWhileBusy(t.Context(), testChain, "integration:fixture", func() error { a := answers[0]; answers = answers[1:]; return a }); err != nil || waits != 2 {
		t.Fatalf("retry = %v after %d waits", err, waits)
	}
	refused := errors.New("refused")
	if err := retryWhileBusy(t.Context(), testChain, "integration:fixture", func() error { return refused }); !errors.Is(err, refused) || waits != 2 {
		t.Fatalf("a refusal = %v after %d waits", err, waits)
	}
}

// A Panel of 0.9.0 holds the step by keeping the name open without owning
// it. This version neither takes the step beside it nor waits forever.
func TestTheStepClaimSeesAnOlderPanel(t *testing.T) {
	saved, savedWait := setupStepClaimName, setupStepEarlierWait
	t.Cleanup(func() { setupStepClaimName, setupStepEarlierWait = saved, savedWait })
	setupStepClaimName = `Local\OpenAbstractions.SetupStep.` + strings.ReplaceAll(t.Name(), "/", ".")
	name, _ := windows.UTF16PtrFromString(setupStepClaimName)
	older, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, acquired, err := claimSetupStep(); err != nil || acquired {
		windows.CloseHandle(older)
		t.Fatalf("claim beside an older Panel = %v %v", acquired, err)
	}
	setupStepEarlierWait = func(context.Context, int) error {
		if older != 0 {
			windows.CloseHandle(older)
			older = 0
		}
		return nil
	}
	release, err := waitSetupStepClaim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if older != 0 {
		t.Fatal("the step was taken while the older Panel held it")
	}
}

// An integration that waits for the internet holds no step claim: Models'
// Set up, an app's setup request and the chat step take it meanwhile.
func TestAnIntegrationWaitingOfflineLeavesTheStepFree(t *testing.T) {
	withChoiceFakes(t, choiceFacts(), func(setup.ChoiceRow) {})
	waiting, finish := make(chan struct{}), make(chan struct{})
	setupAdders[setup.ChoiceIntegration] = func(ctx context.Context, _ *servicePanel, chain string, row setup.ChoiceRow) error {
		return retryWhileBusy(ctx, chain, row.ID, func() error {
			select {
			case <-finish:
				return nil
			default:
			}
			return setup.ErrDownloadsUnavailable
		})
	}
	saved := setupAddRetryWait
	t.Cleanup(func() { setupAddRetryWait = saved })
	var once atomic.Bool
	setupAddRetryWait = func(ctx context.Context, _ int) error {
		if once.CompareAndSwap(false, true) {
			close(waiting)
		}
		select {
		case <-finish:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	}
	exit := make(chan int, 1)
	go func() { exit <- runSetupAdd(t.Context(), testChain, "integration:fixture") }()
	<-waiting
	release, acquired, err := setupStepClaim()
	if err != nil || !acquired {
		close(finish)
		t.Fatalf("another step found the claim held while an integration waited offline: %v %v", acquired, err)
	}
	release()
	close(finish)
	if code := <-exit; code != setupChoicesAnswered {
		t.Fatalf("adding exit %d", code)
	}
}

// A part whose run ends the Panel each time is started three times and then
// is a failed part with its reason; an id "chat" in the record is ignored.
func TestAPartThatEndsEveryRunFailsAfterThreeStarts(t *testing.T) {
	var runs int
	withChoiceFakes(t, choiceFacts(), func(setup.ChoiceRow) { runs++ })
	changeSetupAddRecord(t.Context(), testChain, func(parts map[string]string) {
		parts["integration:fixture"], parts[setup.ChoiceChat] = "", ""
	})
	path, _ := setupAddRecordPath(testChain)
	if _, kept := readSetupAddRecord(path).Parts[setup.ChoiceChat]; kept {
		t.Fatal("an id chat is read from the record")
	}
	for i := 0; i < setupAddMostStarts; i++ {
		if !startSetupAddPart(t.Context(), testChain, "integration:fixture") {
			t.Fatalf("start %d refused", i+1)
		}
	}
	resumeSetupAdd(t.Context())
	if runs != 0 {
		t.Fatalf("a part started %d times ran again", setupAddMostStarts)
	}
	if got := readSetupAddRecord(path).Parts["integration:fixture"]; got != setupAddStoppedReason {
		t.Fatalf("the part's reason is %q", got)
	}
}

// A part that waits for the internet across four Panel runs, each ended
// while it waits, is added once the internet is back.
func TestAPartWaitingOfflineAcrossRunsIsAddedLater(t *testing.T) {
	withChoiceFakes(t, choiceFacts(), func(setup.ChoiceRow) {})
	var online atomic.Bool
	added := 0
	setupAdders[setup.ChoiceIntegration] = func(ctx context.Context, _ *servicePanel, chain string, row setup.ChoiceRow) error {
		return retryWhileBusy(ctx, chain, row.ID, func() error {
			if !online.Load() {
				return setup.ErrDownloadsUnavailable
			}
			added++
			return nil
		})
	}
	saved := setupAddRetryWait
	t.Cleanup(func() { setupAddRetryWait = saved })
	var end context.CancelFunc
	setupAddRetryWait = func(ctx context.Context, _ int) error {
		end()
		return ctx.Err()
	}
	for run := 0; run < 4; run++ {
		ctx, cancel := context.WithCancel(t.Context())
		end = cancel
		if run == 0 {
			runSetupAdd(ctx, testChain, "integration:fixture")
		} else {
			resumeSetupAdd(ctx)
		}
		cancel()
	}
	online.Store(true)
	resumeSetupAdd(t.Context())
	path, _ := setupAddRecordPath(testChain)
	if reason, left := readSetupAddRecord(path).Parts["integration:fixture"]; added != 1 || left {
		t.Fatalf("added %d times; the record keeps %v %q", added, left, reason)
	}
}
