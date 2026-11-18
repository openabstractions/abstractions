//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-identity/go/recordfile"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The page after the installation: Setup starts this program as the person
// with --setup-choices to read the rows and, at Finish, --setup-add with the
// ticked ids. Both compose the rows with setup.ComposeChoices from the facts
// of this PC, so adding installs exactly what a row says.

// Exit codes of --setup-choices and --setup-add.
const (
	setupChoicesAnswered = 0
	setupChoicesRefused  = 2
	setupChoicesUnread   = 3
)

// setupChoicesDocument is the one JSON document --setup-choices writes.
type setupChoicesDocument struct {
	Version       int                 `json:"version"`
	Groups        []setupChoicesGroup `json:"groups"`
	LicencesLabel string              `json:"licences_label"`
}

type setupChoicesGroup struct {
	ID   string            `json:"id"`
	Name string            `json:"name"`
	Rows []setupChoicesRow `json:"rows"`
}

type setupChoicesRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
	Size    int64  `json:"size"`
	Ticked  bool   `json:"ticked"`
	Licence string `json:"licence"`
}

// setupChoicesDocumentOf groups rows as the page lists them.
func setupChoicesDocumentOf(rows []setup.ChoiceRow) setupChoicesDocument {
	doc := setupChoicesDocument{Version: 1, Groups: []setupChoicesGroup{}, LicencesLabel: "Licences:"}
	agents := setupChoicesGroup{ID: "agents", Name: "Agent integrations"}
	jobs := setupChoicesGroup{ID: "jobs", Name: "AI models on this PC"}
	for _, r := range rows {
		row := setupChoicesRow{ID: r.ID, Name: r.Title, Reason: r.Detail, Size: r.Bytes, Ticked: r.Ticked, Licence: r.License}
		if r.Kind == setup.ChoiceIntegration {
			agents.Rows = append(agents.Rows, row)
		} else {
			jobs.Rows = append(jobs.Rows, row)
		}
	}
	for _, g := range []setupChoicesGroup{agents, jobs} {
		if len(g.Rows) > 0 {
			doc.Groups = append(doc.Groups, g)
		}
	}
	return doc
}

// setupChoicesFacts reads the facts the rows come from. A fact that cannot
// be read leaves its rows out, with one log line.
var setupChoicesFacts = func(ctx context.Context, fresh bool) (setup.ChoiceFacts, error) {
	facts := setup.ChoiceFacts{Fresh: fresh, Packages: setup.CatalogPackages(), ChatPlan: setup.CodingModelPlan(), Installed: map[string]bool{}, Families: setup.MachineFamilies()}
	for _, root := range product.InstalledPackageRoots() {
		facts.Installed[root.Name] = true
	}
	facts.Agents = setupChoiceAgents(ctx)
	if fit, err := stepFit(ctx, setup.UseCode); err != nil {
		slog.Warn("Fit for chat is not read; no job rows: {cause}", "component", "setup choices", "cause", err)
	} else {
		facts.Chat, facts.Pool = &fit, fit.PoolBytes
	}
	inFlight := inFlightDigests(ctx, new(servicePanel).downloadWork())
	facts.Fetching = func(digest string) bool { return inFlight[digest] }
	facts.Beside = setupChoicesBeside
	if inventory, err := stepResolveInventory(ctx); err != nil {
		slog.Warn("the model inventory is not read; sizes count every file: {cause}", "component", "setup choices", "cause", err)
	} else {
		// A file the inventory cannot answer for yet counts at its whole size.
		facts.Held = func(digest string) bool {
			page, err := inventory(ctx).Find(digest)
			if err == nil && page.Outcome == content.InventoryOutcomeUnavailable {
				slog.Info("the model inventory does not know {digest} yet; its size counts the whole file", "component", "setup choices", "digest", digest)
			}
			return err == nil && page.Outcome == content.InventoryOutcomePage && len(page.Manifests) > 0
		}
	}
	return facts, ctx.Err()
}

// setupChoiceAgents are the integrations the list of things to add names, each with whether
// its agent is on this PC and whether this core installs it.
func setupChoiceAgents(ctx context.Context) []setup.ChoiceAgent {
	list, _, err := readAppCatalog()
	if err != nil {
		slog.Warn("the list of apps is not read; no agent rows: {cause}", "component", "setup choices", "cause", err)
		return nil
	}
	catalog, core, ok := setupChoicesCatalog(ctx)
	if !ok {
		return nil
	}
	var out []setup.ChoiceAgent
	for _, e := range list.Entries {
		if e.Kind != "integration" || e.AgentHost == nil {
			continue
		}
		release, addable := catalog.IntegrationChoice(setup.AppID(e.Application), core)
		agent := setup.ChoiceAgent{App: e.Application, Title: e.Title, Version: release.Version, Bytes: release.Bytes,
			Addable: addable && e.InstallerURL != ""}
		agent.Present = nativecli.AgentHostPresent(ctx, e.Application, e.AgentHost.declaration())
		if addable {
			agent.Installed = setup.IntegrationInstalled(release)
			agent.NeedsClose = agent.Present && !agent.Installed && catalog.IntegrationNeedsHostClosed(release, e.Title)
		}
		out = append(out, agent)
	}
	return out
}

// setupChoicesCatalog is Setup's catalog and the core version.
func setupChoicesCatalog(ctx context.Context) (setup.Catalog, string, bool) {
	core, err := setup.ReleaseVersion()
	if err != nil {
		slog.Warn("the core version is not read: {cause}", "component", "setup choices", "cause", err)
		return setup.Catalog{}, "", false
	}
	catalog, err := new(servicePanel).panelIntegrationCatalog(ctx)
	if err != nil {
		slog.Warn("Setup's catalog is not read: {cause}", "component", "setup choices", "cause", err)
		return setup.Catalog{}, "", false
	}
	return catalog, core, true
}

// setupChoicesFolder is the account's folder of the page's records: the
// keys the last page showed, each answer's keys until the window shows them,
// and each Finish's parts until they are added. Tests replace it.
var setupChoicesFolder = func() (string, bool) {
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		return "", false
	}
	return filepath.Join(home.Config, "setup-choices"), true
}

// setupChoicesShownName is the file of the keys the last page showed.
const setupChoicesShownName = "shown.json"

// setupChoicesBeside reports a package archive with its pinned name and size
// in a folder `engine install` reads before it downloads: beside the core
// program or in an engine folder's downloads.
func setupChoicesBeside(pkg setup.CatalogPackage) bool {
	name := pkg.Download.Label
	if name == "" || filepath.Base(name) != name || pkg.Download.Bytes <= 0 {
		return false
	}
	for _, dir := range enginePackageCopyFolders() {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() && info.Size() == pkg.Download.Bytes {
			return true
		}
	}
	return false
}

// enginePackageCopyFolders are the folders `engine install` takes a pinned
// archive from: the core program's folder, beside this Panel, and the
// downloads folders of the installation's and the account's engine folders.
func enginePackageCopyFolders() []string {
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	if roots, err := layout.Resolve(layout.Current()); err == nil {
		packages := filepath.Dir(roots.Engines("packages", "x"))
		dirs = append(dirs, filepath.Join(packages, ".downloads"), filepath.Join(filepath.Dir(packages), "roots", ".downloads"))
	}
	return dirs
}

// writeSetupChoicesFile replaces the record at path with data.
func writeSetupChoicesFile(ctx context.Context, path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		//unchecked: a staged copy that failed to write is never read
		_ = os.Remove(file.Name())
		return err
	}
	if err := recordfile.Replace(ctx, file.Name(), path); err != nil {
		//unchecked: a staged copy that failed to replace is never read
		_ = os.Remove(file.Name())
		return err
	}
	return nil
}

// composeSetupChoices is the rows of this PC, for the page and for
// adding alike. The page leaves out the parts an earlier Finish is still
// adding.
func composeSetupChoices(ctx context.Context, fresh, page bool) ([]setup.ChoiceRow, error) {
	facts, err := setupChoicesFacts(ctx, fresh)
	if err != nil {
		return nil, err
	}
	if page {
		facts.Adding = setupAddingNow()
	}
	return setup.ComposeChoices(facts), nil
}

// runSetupChoices is --setup-choices=fresh|update <chain> <wait-ms>.
func runSetupChoices(root context.Context, mode, chain, wait string, out io.Writer) int {
	ms, err := strconv.ParseInt(wait, 10, 64)
	if (mode != "fresh" && mode != "update") || !installerFinishChain.MatchString(chain) || err != nil || ms <= 0 {
		return setupChoicesRefused
	}
	if elevated, err := processElevated(); err != nil || elevated {
		return setupChoicesRefused
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		return setupChoicesRefused
	}
	// Setup's own wait for the answer is the deadline.
	ctx, cancel := context.WithTimeout(root, time.Duration(ms)*time.Millisecond)
	defer cancel()
	rows, err := composeSetupChoices(ctx, mode == "fresh", true)
	if err != nil {
		slog.Warn("setup choices failed", "component", "setup choices", "cause", err)
		return setupChoicesUnread
	}
	folder, kept := setupChoicesFolder()
	var shown []string
	if raw, err := os.ReadFile(filepath.Join(folder, setupChoicesShownName)); kept && err == nil {
		if err := json.Unmarshal(raw, &shown); err != nil {
			slog.Warn("the shown rows are not read; every row is new: {cause}", "component", "setup choices", "cause", err)
		}
	}
	rows = setup.NewChoices(rows, mode == "fresh", shown)
	// The keys count as shown once the window has shown the rows
	// (--setup-choices=shown).
	if len(rows) > 0 && kept {
		keys := make([]string, 0, len(rows))
		for _, r := range rows {
			keys = append(keys, r.Key)
		}
		removeSetupChoicesAnswers(folder)
		if data, err := json.Marshal(keys); err == nil {
			if err := writeSetupChoicesFile(ctx, filepath.Join(folder, chain+".answer.json"), data); err != nil {
				slog.Warn("the answer's keys are not kept: {cause}", "component", "setup choices", "cause", err)
			}
		}
	}
	if err := json.NewEncoder(out).Encode(setupChoicesDocumentOf(rows)); err != nil {
		return setupChoicesUnread
	}
	return setupChoicesAnswered
}

// removeSetupChoicesAnswers removes the answers of earlier Setups whose
// window never showed their rows.
func removeSetupChoicesAnswers(folder string) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, e := range entries {
		if chain, ok := strings.CutSuffix(e.Name(), ".answer.json"); ok && installerFinishChain.MatchString(chain) {
			//unchecked: an answer that stays is never read for another nonce
			_ = os.Remove(filepath.Join(folder, e.Name()))
		}
	}
}

// runSetupChoicesShown is --setup-choices=shown <chain>: the window showed
// the rows of that answer, and their keys become the shown ones.
func runSetupChoicesShown(ctx context.Context, chain string) int {
	if !installerFinishChain.MatchString(chain) {
		return setupChoicesRefused
	}
	folder, kept := setupChoicesFolder()
	if !kept {
		return setupChoicesRefused
	}
	answer := filepath.Join(folder, chain+".answer.json")
	raw, err := os.ReadFile(answer)
	if err != nil {
		slog.Warn("no answer of {chain} to record as shown: {cause}", "component", "setup choices", "chain", chain, "cause", err)
		return setupChoicesUnread
	}
	if err := writeSetupChoicesFile(ctx, filepath.Join(folder, setupChoicesShownName), raw); err != nil {
		slog.Warn("the shown rows are not written: {cause}", "component", "setup choices", "cause", err)
		return setupChoicesUnread
	}
	//unchecked: an answer left behind is replaced by the next answer of its nonce
	_ = os.Remove(answer)
	return setupChoicesAnswered
}

// setupAddRecord is one Finish's parts that are not added yet: each id with
// "" while it waits or runs, or the reason it failed, and how many runs
// started it. The chat part is the setup step's, which keeps its own
// journal; an id "chat" is ignored when read.
type setupAddRecord struct {
	Parts  map[string]string `json:"parts"`
	Starts map[string]int    `json:"starts,omitempty"`
}

// setupAddMostStarts is how many runs may start a part that never ends; the
// next start records it as failed.
const setupAddMostStarts = 3

// setupAddStoppedReason is the reason of a part that ended its run each time.
const setupAddStoppedReason = "adding it stopped three times before it finished"

var setupAddRecordMu sync.Mutex

func setupAddRecordPath(chain string) (string, bool) {
	folder, kept := setupChoicesFolder()
	if !kept {
		return "", false
	}
	return filepath.Join(folder, chain+".add.json"), true
}

func readSetupAddRecord(path string) setupAddRecord {
	record := setupAddRecord{Parts: map[string]string{}, Starts: map[string]int{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return record
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		slog.Warn("{path} is not read; it starts again: {cause}", "component", "setup add", "path", path, "cause", err)
	}
	if record.Parts == nil {
		record.Parts = map[string]string{}
	}
	if record.Starts == nil {
		record.Starts = map[string]int{}
	}
	delete(record.Parts, setup.ChoiceChat)
	return record
}

// changeSetupAddRecord applies change to chain's record; a record without
// parts is removed.
func changeSetupAddRecord(ctx context.Context, chain string, change func(parts map[string]string)) {
	path, kept := setupAddRecordPath(chain)
	if !kept {
		return
	}
	setupAddRecordMu.Lock()
	defer setupAddRecordMu.Unlock()
	record := readSetupAddRecord(path)
	change(record.Parts)
	for id := range record.Starts {
		if _, kept := record.Parts[id]; !kept {
			delete(record.Starts, id)
		}
	}
	var err error
	if len(record.Parts) == 0 {
		if err = os.Remove(path); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else if data, marshalErr := json.Marshal(record); marshalErr != nil {
		err = marshalErr
	} else {
		err = writeSetupChoicesFile(ctx, path, data)
	}
	if err != nil {
		slog.Warn("the record of {chain} is not written: {cause}", "component", "setup add", "chain", chain, "cause", err)
	}
}

// setupAddRecords are the chains with a record and their records.
func setupAddRecords() map[string]setupAddRecord {
	folder, kept := setupChoicesFolder()
	if !kept {
		return nil
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	out := map[string]setupAddRecord{}
	for _, e := range entries {
		chain, ok := strings.CutSuffix(e.Name(), ".add.json")
		if !ok || !installerFinishChain.MatchString(chain) {
			continue
		}
		setupAddRecordMu.Lock()
		out[chain] = readSetupAddRecord(filepath.Join(folder, e.Name()))
		setupAddRecordMu.Unlock()
	}
	return out
}

// setupAddingNow reports the row ids a Finish chose that are not added and
// have not failed; the page offers none of them again.
func setupAddingNow() map[string]bool {
	out := map[string]bool{}
	for _, record := range setupAddRecords() {
		for id, failed := range record.Parts {
			if failed == "" {
				out[id] = true
			}
		}
	}
	return out
}

// setupAdders run each kind of row; tests replace them.
var setupAdders = map[string]func(ctx context.Context, p *servicePanel, chain string, row setup.ChoiceRow) error{
	setup.ChoiceIntegration: addIntegrationChoice,
	setup.ChoiceChat:        addChatChoice,
	setup.ChoicePictures:    addPicturesChoice,
}

// runSetupAdd is --setup-add <chain> <id>,<id>,...: it records the ids,
// composes the rows again and adds those whose ids it finds, each part on
// its own. It ends when every part has ended; a part that fails stays in the
// record with its reason and shows on the Panel's pages.
func runSetupAdd(ctx context.Context, chain, ids string) int {
	if !installerFinishChain.MatchString(chain) || ids == "" {
		return setupChoicesRefused
	}
	if elevated, err := processElevated(); err != nil || elevated {
		return setupChoicesRefused
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		return setupChoicesRefused
	}
	chosen := strings.Split(ids, ",")
	changeSetupAddRecord(ctx, chain, func(parts map[string]string) {
		for _, id := range chosen {
			if id != setup.ChoiceChat && id != "" {
				parts[id] = ""
			}
		}
	})
	path, _ := setupAddRecordPath(chain)
	setupAddRecordMu.Lock()
	record := readSetupAddRecord(path)
	setupAddRecordMu.Unlock()
	for _, id := range chosen {
		if record.Starts[id] > 0 {
			changeSetupAddStarts(ctx, chain, id, 0)
		}
	}
	return addSetupChoices(ctx, chain, chosen)
}

// resumeSetupAdd continues, at the Presenter's start, every part a Finish
// chose that is neither added nor failed. A failed part waits for the
// person's Try again.
func resumeSetupAdd(ctx context.Context) {
	for chain, record := range setupAddRecords() {
		var waiting []string
		for id, failed := range record.Parts {
			if failed == "" {
				waiting = append(waiting, id)
			}
		}
		if len(waiting) > 0 {
			addSetupChoices(ctx, chain, waiting)
		}
	}
}

// changeSetupAddStarts sets how many runs started chain's part id.
func changeSetupAddStarts(ctx context.Context, chain, id string, starts int) {
	path, kept := setupAddRecordPath(chain)
	if !kept {
		return
	}
	setupAddRecordMu.Lock()
	defer setupAddRecordMu.Unlock()
	record := readSetupAddRecord(path)
	if _, recorded := record.Parts[id]; !recorded {
		return
	}
	record.Starts[id] = starts
	if data, err := json.Marshal(record); err == nil {
		if err := writeSetupChoicesFile(ctx, path, data); err != nil {
			slog.Warn("the record of {chain} is not written: {cause}", "component", "setup add", "chain", chain, "cause", err)
		}
	}
}

// startSetupAddPart counts a run's start of a recorded part. A part three
// runs started without an end becomes a failed part, and false says not to
// run it.
func startSetupAddPart(ctx context.Context, chain, id string) bool {
	path, kept := setupAddRecordPath(chain)
	if !kept {
		return true
	}
	setupAddRecordMu.Lock()
	record := readSetupAddRecord(path)
	setupAddRecordMu.Unlock()
	if _, recorded := record.Parts[id]; !recorded {
		return true
	}
	if record.Starts[id] >= setupAddMostStarts {
		changeSetupAddRecord(ctx, chain, func(parts map[string]string) { parts[id] = setupAddStoppedReason })
		return false
	}
	changeSetupAddStarts(ctx, chain, id, record.Starts[id]+1)
	return true
}

// addSetupPart runs row's adder; the chat part holds the session's setup
// step while it runs.
func addSetupPart(ctx context.Context, p *servicePanel, chain string, row setup.ChoiceRow) error {
	if row.Kind == setup.ChoiceChat {
		release, err := waitSetupStepClaim(ctx)
		if err != nil {
			return fmt.Errorf("the setup step is not held: %w", err)
		}
		defer release()
	}
	return setupAdders[row.Kind](ctx, p, chain, row)
}

// addSetupChoices adds each part on its own. Only the chat part takes the
// session's setup step; integrations queue on Windows Installer's own lock
// and engine packages need none.
func addSetupChoices(ctx context.Context, chain string, ids []string) int {
	rows, err := composeSetupChoices(ctx, false, false)
	if err != nil {
		slog.Warn("setup add failed", "component", "setup add", "cause", err)
		return setupChoicesUnread
	}
	p := new(servicePanel)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed error
	for _, id := range ids {
		row, ok := setup.ChoiceByID(rows, id)
		if !ok {
			slog.Info("{id} is no row here now; it is left", "component", "setup add", "id", id)
			changeSetupAddRecord(ctx, chain, func(parts map[string]string) { delete(parts, id) })
			continue
		}
		if !startSetupAddPart(ctx, chain, row.ID) {
			slog.Info("{id}: {setup_add_stopped_reason}", "component", "setup add", "id", row.ID, "setup_add_stopped_reason", setupAddStoppedReason)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := addSetupPart(ctx, p, chain, row)
			if err != nil && ctx.Err() != nil {
				// A run that ends before its part keeps the part waiting.
				return
			}
			changeSetupAddRecord(ctx, chain, func(parts map[string]string) {
				if _, recorded := parts[row.ID]; !recorded {
					return
				}
				if err == nil {
					delete(parts, row.ID)
				} else {
					parts[row.ID] = err.Error()
				}
			})
			if err != nil {
				slog.Warn("{id}: {cause}", "component", "setup add", "id", row.ID, "cause", err)
				p.appActivity.add(applicationActivity{App: row.Title, What: "Couldn't add " + row.Title + ".", Outcome: "Refused"})
				mu.Lock()
				failed = errors.Join(failed, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if failed != nil {
		return setupChoicesUnread
	}
	return setupChoicesAnswered
}

// setupAddRetryWait is how long a part waits before it tries again while
// another installation runs or downloads are unavailable; tests replace it.
var setupAddRetryWait = func(ctx context.Context, attempt int) error {
	wait := time.Duration(min(attempt+1, 10)) * 30 * time.Second
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// retryWhileBusy runs op again after a wait while it answers that another
// installation runs (Windows Installer 1618) or that downloads are
// unavailable, as offline; any other answer ends it. A part that waits
// sets its start count back to 0, so runs that end while it waits for the
// internet or for Windows Installer never make it a failed part.
func retryWhileBusy(ctx context.Context, chain, id string, op func() error) error {
	for attempt := 0; ; attempt++ {
		err := op()
		if !errors.Is(err, setup.ErrFixupInstallerBusy) && !errors.Is(err, setup.ErrDownloadsUnavailable) {
			return err
		}
		slog.Warn("waiting to try again: {cause}", "component", "setup add", "cause", err)
		changeSetupAddStarts(ctx, chain, id, 0)
		if waitErr := setupAddRetryWait(ctx, attempt); waitErr != nil {
			return errors.Join(err, waitErr)
		}
	}
}

// addIntegrationChoice installs the row's integration from its pinned
// package.
func addIntegrationChoice(ctx context.Context, p *servicePanel, chain string, row setup.ChoiceRow) error {
	catalog, core, ok := setupChoicesCatalog(ctx)
	if !ok {
		return errors.New("Setup's catalog is not read")
	}
	return retryWhileBusy(ctx, chain, row.ID, func() error {
		return catalog.InstallIntegration(ctx, setup.AppID(row.App), row.Title, core, setup.PublicTransfer{Machine: panelMachine(), LocalOnly: true})
	})
}

// addChatChoice runs the setup step with the page's Finish as the person's
// answer, recorded under the nonce so Setup's own Finish leaves it running
// and sign-in resumes it.
func addChatChoice(ctx context.Context, p *servicePanel, chain string, row setup.ChoiceRow) error {
	step, err := p.setupStep(ctx, func(context.Context, setup.StepQuestion) (bool, error) { return true, nil }, nil)
	if err != nil {
		return err
	}
	if plan := step.Owners.Model.ReviewedPlan(); plan.ID != row.PlanID {
		return fmt.Errorf("the reviewed chat plan changed from %s to %s", row.PlanID, plan.ID)
	}
	step = chatChoiceStep(step, chain)
	step.Owners.Notify = presenterFirst(launchPresenter, stepNotify)
	step.Owners.Failure = stepFailureNotice
	step.Owners.Record = p.recordStepStopped
	_, err = step.RunAndReport(ctx)
	return err
}

// chatChoiceStep is the setup step as the page's Chat row runs it: chat
// alone, with neither pictures nor videos.
func chatChoiceStep(step setup.SetupStep, chain string) setup.SetupStep {
	step.Owners.Pictures, step.Owners.Video = nil, nil
	step.Owners.ApprovalOccurrence = func() string { return setup.SetupAddOccurrence(chain) }
	return step
}

// addPicturesChoice installs the row's engine package with the one engine
// installer, then reserves the row's offer as the Models page's Download
// does, once the runtime lists the package's provider.
func addPicturesChoice(ctx context.Context, p *servicePanel, _ string, row setup.ChoiceRow) error {
	raw, err := p.modelHostOpenAbstractions(ctx, "engine", "install", row.Package, "--json")
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var placed placedEnginePackage
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &placed); err != nil || placed.Provider == "" {
		return fmt.Errorf("the engine installer's answer names no engine: %s", strings.TrimSpace(string(raw)))
	}
	door, err := offerDownloadDoor(ctx)
	if err != nil {
		return err
	}
	offer := libraryOffer{Host: placed.Provider, Model: row.Model, Engine: row.Engine}
	// The runtime lists the offer once it registers the package's provider.
	root, ok := setup.ReadInstalledEnginePackage(placed.Folder)
	if !ok {
		return fmt.Errorf("the engine installer placed no package at %s", placed.Folder)
	}
	if err := p.awaitChatProvider(ctx, chatPackage{InstalledEnginePackage: root, Provider: placed.Provider}); err != nil {
		return err
	}
	reply := reserveOfferDownload(door, offer, func() map[string]bool { return inFlightDigests(ctx, p.downloadWork()) })
	if reply.Outcome != "started" {
		return fmt.Errorf("the %s offer of %s was not started: %s %s", row.Engine, row.Model, reply.Outcome, reply.Reason)
	}
	return nil
}
