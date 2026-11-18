package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type codingPanelTransfer struct {
	*panelTransfer
	failure  error
	submits  int
	reserves int
	cancels  int
}

func (f *codingPanelTransfer) Cancel(context.Context, setup.WorkIdentity) error {
	f.cancels++
	return nil
}

func (f *codingPanelTransfer) Reserve(ctx context.Context, pin setup.PinnedDownload, key string) (setup.WorkIdentity, error) {
	f.reserves++
	return f.panelTransfer.Reserve(ctx, pin, key)
}

func (f *codingPanelTransfer) Submit(context.Context, setup.PinnedDownload, setup.WorkIdentity) error {
	f.submits++
	return f.failure
}

func TestCodingModelHandlerRequiresExactConsentAndAcceptedWork(t *testing.T) {
	plan := setup.CodingModelPlan()
	root := t.TempDir()
	transfer := &codingPanelTransfer{panelTransfer: &panelTransfer{}}
	c := setup.ModelController{Plan: &plan, JournalPath: filepath.Join(root, "coding.json"), StageDir: root, ProviderRoot: root, Transfer: transfer, LocalResults: true, FreeBytes: func(string) (uint64, error) { return 1 << 50, nil }}
	p := &servicePanel{codingController: &c}
	h := p.handler("setup-test-key")
	call := installHandlerFor(h)
	a := setup.ModelApproval{PlanID: plan.ID, DownloadBytes: plan.DownloadBytes, PeakBytes: plan.PeakBytes, Licenses: plan.Licenses}
	body := func(action string, approval setup.ModelApproval) string {
		raw, _ := json.Marshal(map[string]any{"action": action, "confirm": true, "approval": approval})
		return string(raw)
	}
	if got := call("GET", "/setup/modelhost/coding", ""); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	bad := a
	bad.PlanID = "stale"
	if got := call("POST", "/setup/modelhost/coding", body("start", bad)); got.Code != 400 || transfer.submits != 0 {
		t.Fatalf("stale plan reached submit: %d", got.Code)
	}
	transfer.failure = errors.New("acceptance uncertain")
	if got := call("POST", "/setup/modelhost/coding", body("start", a)); got.Code != 409 || strings.Contains(got.Body.String(), `"accepted":true`) {
		t.Fatalf("uncertain accepted: %d %s", got.Code, got.Body.String())
	}
	first := transfer.work
	transfer.failure = nil
	// A new Panel/controller reads the same intent after the window closes.
	reopened := c
	h = (&servicePanel{codingController: &reopened}).handler("setup-test-key")
	call = installHandlerFor(h)
	got := call("POST", "/setup/modelhost/coding", body("start", a))
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"accepted":true`) || transfer.work.Key != first.Key {
		t.Fatalf("resume failed: %d %s", got.Code, got.Body.String())
	}
	before := transfer.submits
	if got := call("GET", "/setup/modelhost/coding", ""); got.Code != 200 || transfer.submits != before {
		t.Fatal("status dispatched new work")
	}
	if got := call("POST", "/setup/modelhost/coding", `{"confirm":true,"foreign":true}`); got.Code != 400 {
		t.Fatal("unknown request field accepted")
	}
}

func TestModelHostMutationPlanRequiresTheCurrentPlanID(t *testing.T) {
	p := &servicePanel{}
	if _, _, err := p.modelHostMutationPlan(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "plan ID") {
		t.Fatalf("missing plan ID was accepted: %v", err)
	}
}

// R16: the model host facts read without an approved current plan (an
// earlier release's plan, or none) and name no plan; a change sent with that
// reply's empty plan ID is refused.
func TestModelHostFactsReadWithoutAPlanAndChangesNeedOne(t *testing.T) {
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}
	feature := setup.FeatureStatus{Available: true, Reason: "Add the ModelHost feature."}
	p := &servicePanel{setupJournal: &journal, modelHostFeatureCheck: func() (setup.FeatureStatus, error) { return feature, nil }}
	h := p.handler("setup-test-key")
	send := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path+"?k=setup-test-key", strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("X-Panel-Key", "setup-test-key")
		got := httptest.NewRecorder()
		h.ServeHTTP(got, req)
		return got
	}
	got := send(http.MethodGet, "/setup/modelhost/chat", "")
	var view modelHostChatView
	if err := json.Unmarshal(got.Body.Bytes(), &view); got.Code != http.StatusOK || err != nil {
		t.Fatalf("facts read: %d %s", got.Code, got.Body.String())
	}
	if view.PlanID != "" || !view.Available || !view.Feature.Available || view.Feature.Installed || view.Reason != feature.Reason {
		t.Fatalf("the facts did not come from the feature check: %+v", view)
	}
	body, _ := json.Marshal(modelHostPlanRequest{PlanID: view.PlanID, Confirm: true})
	if got := send(http.MethodPost, "/setup/modelhost/feature/add", string(body)); got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), "plan ID") {
		t.Fatalf("a change without the current plan was not refused: %d %s", got.Code, got.Body.String())
	}
}

func TestModelHostInventoryResolutionIsLocalOnly(t *testing.T) {
	var resolved client.Requirements
	p := &servicePanel{modelHostInventoryResolve: func(_ context.Context, requirements client.Requirements) (modelHostInventoryReader, error) {
		resolved = requirements
		return nil, nil
	}}
	if _, err := p.modelHostReadInventory(context.Background()); err != nil {
		t.Fatal(err)
	}
	if resolved.Scope != client.ScopeLocal {
		t.Fatalf("inventory resolution scope = %v, want local", resolved.Scope)
	}
}

func TestModelHostRootRegistrationSlotPreservesExistingFolder(t *testing.T) {
	base := t.TempDir()
	configRoot := filepath.Join(base, "profile")
	firstPath := filepath.Join(base, "first models")
	secondPath := filepath.Join(base, "second models")
	for _, dir := range []string{firstPath, secondPath} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := setup.Home{Config: configRoot}
	first, err := setup.NewModelHostChatRoot(firstPath, configRoot)
	if err != nil {
		t.Fatal(err)
	}
	config, err := setup.ModelHostChatInventoryConfig(first)
	if err != nil {
		t.Fatal(err)
	}
	first.ConfigSHA256 = modelHostConfigDigest(config)
	if err := writeModelHostRecord(first.ConfigPath, config); err != nil {
		t.Fatal(err)
	}
	receipt := modelHostInventoryReceipt{Format: 1, Root: first, ConfigSHA256: first.ConfigSHA256,
		Program: "inventoryd.exe", Arguments: modelHostProviderArguments(first, "inventoryd.exe"),
		Contract: modelHostInventoryContract, Permission: "inventory.provide store:" + first.Store}
	receiptData, err := modelHostInventoryReceiptBytes(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeModelHostRecord(first.ReceiptPath, receiptData); err != nil {
		t.Fatal(err)
	}
	if err := modelHostRootRegistrationSlot(home, first); err != nil {
		t.Fatalf("the existing folder could not be reused: %v", err)
	}
	second, err := setup.NewModelHostChatRoot(secondPath, configRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := modelHostRootRegistrationSlot(home, second); err == nil || !strings.Contains(err.Error(), "already has a saved model folder") {
		t.Fatalf("a second folder was not refused before registration: %v", err)
	}
	currentReceipt, err := os.ReadFile(first.ReceiptPath)
	if err != nil || !bytes.Equal(currentReceipt, receiptData) {
		t.Fatalf("the working folder receipt changed: err=%v", err)
	}
	if _, err := os.Stat(second.ConfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the second folder config was created despite refusal: %v", err)
	}
}

func TestModelHostRootRegistrationSlotRetriesExactUnfinishedConfig(t *testing.T) {
	base := t.TempDir()
	configRoot := filepath.Join(base, "profile")
	firstPath := filepath.Join(base, "first models")
	secondPath := filepath.Join(base, "second models")
	for _, dir := range []string{firstPath, secondPath} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := setup.Home{Config: configRoot}
	first, err := setup.NewModelHostChatRoot(firstPath, configRoot)
	if err != nil {
		t.Fatal(err)
	}
	config, err := setup.ModelHostChatInventoryConfig(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeModelHostRecord(first.ConfigPath, config); err != nil {
		t.Fatal(err)
	}
	if err := modelHostRootRegistrationSlot(home, first); err != nil {
		t.Fatalf("an exact unfinished config could not be retried: %v", err)
	}
	second, err := setup.NewModelHostChatRoot(secondPath, configRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := modelHostRootRegistrationSlot(home, second); err == nil || !strings.Contains(err.Error(), "unfinished model-folder registration") {
		t.Fatalf("a different root bypassed unfinished-registration recovery: %v", err)
	}
	if _, err := os.Stat(second.ConfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second config was created during recovery: %v", err)
	}
}

func TestModelHostSavedRootIdentityMatchRetainsConfigDigest(t *testing.T) {
	base := t.TempDir()
	selected := filepath.Join(base, "chosen models")
	if err := os.Mkdir(selected, 0o700); err != nil {
		t.Fatal(err)
	}
	configRoot := filepath.Join(base, "profile")
	root, err := setup.NewModelHostChatRoot(selected, configRoot)
	if err != nil {
		t.Fatal(err)
	}
	root.ConfigSHA256 = strings.Repeat("a", 64)
	if !modelHostSavedRootMatches(root, configRoot) {
		t.Fatal("a valid receipt with its config digest was rejected during refresh or host revalidation")
	}
	root.Provider += "-changed"
	if modelHostSavedRootMatches(root, configRoot) {
		t.Fatal("a changed receipt was accepted")
	}
}

func TestModelHostProviderDeclarationUsesOnlyTheSetupConfigRoot(t *testing.T) {
	base := t.TempDir()
	rootPath := filepath.Join(base, "chosen local models")
	if err := os.Mkdir(rootPath, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := setup.NewModelHostChatRoot(rootPath, filepath.Join(base, "profile"))
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"serve", "--endpoint", "{endpoint}", "--config", root.ConfigPath, "--config-roots-only"}
	if got := modelHostProviderArguments(root, program); !slices.Equal(got, wantArgs) {
		t.Fatalf("provider args %q, want %q", got, wantArgs)
	}
	list := fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomePage, Declarations: []fwire.DeclarationState{{
		Declaration: fwire.Declaration{
			Name: root.Provider, Program: program, Arguments: wantArgs, Endpoint: root.Endpoint,
			Transport: fwire.DeclarationTransportNative, Contracts: []string{modelHostInventoryContract},
			Resources: []string{"store:" + root.Store}, Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider,
		},
		DeclaredBy: program, Readiness: fwire.DeclarationReadinessReady, Role: fwire.DeclarationRoleProvider,
		Described: []fwire.ServiceState{},
	}}}
	if exact, err := modelHostProviderDeclaration(list, root, program); err != nil || !exact {
		t.Fatalf("exact declaration: %v %v", exact, err)
	}
	list.Declarations[0].Declaration.Arguments = []string{"serve", "--endpoint", "{endpoint}", "--config", root.ConfigPath, "--ignore-environment-roots"}
	if exact, err := modelHostProviderDeclaration(list, root, program); err != nil || exact {
		t.Fatalf("provider with other inventory adapters enabled was accepted: %v %v", exact, err)
	}
}

func TestModelHostProviderListUsesPublicCommandSeam(t *testing.T) {
	root := setup.ModelHostChatRoot{ID: "0123456789abcdef01234567", Store: "oa-chat-0123456789abcdef01234567",
		Provider: "oa-setup-chat-0123456789abcdef01234567", Endpoint: "oa_setup_chat_0123456789abcdef01234567",
		ConfigPath: filepath.Join(t.TempDir(), "inventoryd.json")}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	list := fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomePage, Declarations: []fwire.DeclarationState{{
		Declaration: fwire.Declaration{Name: root.Provider, Program: program, Arguments: modelHostProviderArguments(root, program),
			Endpoint: root.Endpoint, Transport: fwire.DeclarationTransportNative, Contracts: []string{modelHostInventoryContract},
			Resources: []string{"store:" + root.Store}, Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider},
		DeclaredBy: program, Readiness: fwire.DeclarationReadinessReady, Role: fwire.DeclarationRoleProvider,
		Described: []fwire.ServiceState{},
	}}}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	p := &servicePanel{modelHostOA: func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		return raw, nil
	}}
	registered, err := p.listModelHostProvider(context.Background(), root, program)
	if err != nil || !registered || len(calls) != 1 || !slices.Equal(calls[0], []string{"provider", "list", "--json", "--timeout", "30s"}) {
		t.Fatalf("public provider verification: registered=%v calls=%q err=%v", registered, calls, err)
	}
}

func TestModelHostProviderAddAndListBindTheConfigRootsOnlyMode(t *testing.T) {
	base := t.TempDir()
	rootPath := filepath.Join(base, "chosen local models")
	if err := os.Mkdir(rootPath, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := setup.NewModelHostChatRoot(rootPath, filepath.Join(base, "profile"))
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	declaration := fwire.Declaration{Name: root.Provider, Program: program, Arguments: modelHostProviderArguments(root, program),
		Endpoint: root.Endpoint, Transport: fwire.DeclarationTransportNative, Contracts: []string{modelHostInventoryContract},
		Resources: []string{"store:" + root.Store}, Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}
	list := fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomePage, Declarations: []fwire.DeclarationState{{
		Declaration: declaration, DeclaredBy: program, Readiness: fwire.DeclarationReadinessReady, Role: fwire.DeclarationRoleProvider,
		Described: []fwire.ServiceState{},
	}}}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	p := &servicePanel{modelHostOA: func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		if slices.Equal(args[:2], []string{"provider", "list"}) {
			return raw, nil
		}
		return []byte(`{"outcome":"applied"}`), nil
	}}
	if err := p.addModelHostInventoryProvider(context.Background(), root, program); err != nil {
		t.Fatal(err)
	}
	wantAdd := []string{"provider", "add", root.Provider, "--program", program, "--provider-endpoint", root.Endpoint,
		"--contract", modelHostInventoryContract, "--arg=serve", "--arg=--endpoint", "--arg={endpoint}",
		"--arg=--config", "--arg=" + root.ConfigPath, "--arg=--config-roots-only", "--store", root.Store,
		"--json", "--timeout", "30s"}
	wantList := []string{"provider", "list", "--json", "--timeout", "30s"}
	if len(calls) != 2 || !slices.Equal(calls[0], wantAdd) || !slices.Equal(calls[1], wantList) {
		t.Fatalf("provider public verbs: %q, want [%q %q]", calls, wantAdd, wantList)
	}
}

func TestModelHostModelApprovalNamesTheExactInventoryObject(t *testing.T) {
	model := modelHostChatModel{ID: "inventory-object-id", Store: "oa-chat-0123456789abcdef01234567", Name: "Qwen GGUF", Size: 1024}
	approval := modelHostModelApproval(setup.ModelHostChatRoot{Path: `C:\chosen`}, model)
	for _, want := range []string{model.Name, model.ID, model.Store, "1024 bytes", "pinned llama.cpp engine"} {
		if !strings.Contains(approval, want) {
			t.Fatalf("model approval %q does not identify %q", approval, want)
		}
	}
}

// Agent-ux 2026-11-22: Models said local models were "Not supported on this
// computer" while the Catalog recommended a local model; the feature was
// only unavailable because that Panel was not the installed one. Only a
// platform refusal reads as unsupported.
func TestLocalModelsUnsupportedOnlyForAPlatformRefusal(t *testing.T) {
	for _, tc := range []struct {
		feature setup.FeatureStatus
		want    string
	}{
		{setup.FeatureStatus{Reason: "Open the installed OpenAbstractions Panel to add the llama.cpp feature"}, "installation"},
		{setup.FeatureStatus{Reason: "Install the current OpenAbstractions core package before adding ModelHost"}, "installation"},
		{setup.FeatureStatus{Reason: "The OpenAbstractions ModelHost feature requires Windows x64", Unsupported: true}, "platform"},
	} {
		journal := setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}
		feature := tc.feature
		p := &servicePanel{setupJournal: &journal, modelHostFeatureCheck: func() (setup.FeatureStatus, error) { return feature, nil }}
		req := httptest.NewRequest(http.MethodGet, "/setup/modelhost/chat?k=setup-test-key", nil)
		req.Host = "127.0.0.1"
		req.Header.Set("X-Panel-Key", "setup-test-key")
		got := httptest.NewRecorder()
		p.handler("setup-test-key").ServeHTTP(got, req)
		var view modelHostChatView
		if err := json.Unmarshal(got.Body.Bytes(), &view); got.Code != http.StatusOK || err != nil {
			t.Fatalf("facts read: %d %s", got.Code, got.Body.String())
		}
		if view.Available || view.Unavailable != tc.want || view.Reason != feature.Reason {
			t.Fatalf("%q: %+v", feature.Reason, view)
		}
	}
}

func TestModelHostRootRegistryReadsTheProviderListOnce(t *testing.T) {
	root := setup.ModelHostChatRoot{ID: "0123456789abcdef01234567", Store: "oa-chat-0123456789abcdef01234567",
		Provider: "oa-setup-chat-0123456789abcdef01234567", Endpoint: "oa_setup_chat_0123456789abcdef01234567",
		ConfigPath: filepath.Join(t.TempDir(), "inventoryd.json")}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	other := fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomePage, Declarations: []fwire.DeclarationState{{
		Declaration: fwire.Declaration{Name: root.Provider, Program: program, Transport: fwire.DeclarationTransportNative,
			Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider},
		DeclaredBy: program, Readiness: fwire.DeclarationReadinessReady, Role: fwire.DeclarationRoleProvider, Described: []fwire.ServiceState{},
	}}}
	otherRaw, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, want string
		answer     []byte
		status     int
	}{
		{"name taken", "the Setup provider name is already used by a different declaration", otherRaw, http.StatusConflict},
		{"undecodable", "invalid provider registry response", []byte("not json"), http.StatusServiceUnavailable},
	} {
		var calls [][]string
		p := &servicePanel{modelHostOA: func(_ context.Context, args ...string) ([]byte, error) {
			calls = append(calls, slices.Clone(args))
			return c.answer, nil
		}}
		exact, err := p.modelHostRootRegistry(context.Background(), root, program)
		var status *modelHostStatusError
		if exact || !errors.As(err, &status) || status.status != c.status || status.err.Error() != c.want {
			t.Fatalf("%s: exact=%v err=%v", c.name, exact, err)
		}
		if len(calls) != 1 || !slices.Equal(calls[0], []string{"provider", "list", "--json", "--timeout", "30s"}) {
			t.Fatalf("%s: provider list calls %q, want one", c.name, calls)
		}
	}
}
