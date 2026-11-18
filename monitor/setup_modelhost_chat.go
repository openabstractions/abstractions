package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

const modelHostInventoryContract = "abstraction.storage/inventory-source@1"

// codingModelController reuses the public download journal. Its result folder
// is also the model folder: publishing a local job result adds a hard link.
func (p *servicePanel) codingModelController() (setup.ModelController, error) {
	if p.codingController != nil {
		return *p.codingController, nil
	}
	home, err := setup.CurrentHome()
	if err != nil {
		return setup.ModelController{}, err
	}
	if home.Isolated {
		return setup.ModelController{}, errors.New("coding-model Setup requires the installed runtime's user state")
	}
	plan := setup.CodingModelPlan()
	root := filepath.Join(home.Data, "models", "coding")
	return setup.ModelController{Plan: &plan, JournalPath: filepath.Join(home.Config, "coding-model.json"),
		StageDir: root, ProviderRoot: root, LocalResults: true, Transfer: setup.PublicTransfer{LocalOnly: true}}, nil
}

func (p *servicePanel) setupCodingModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost {
		if !p.setupTryStart(w) {
			return
		}
		defer p.setupActionMu.Unlock()
	}
	c, err := p.codingModelController()
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	status := setup.ModelStatus{}
	accepted := false
	if r.Method == http.MethodPost {
		var request struct {
			Action      string              `json:"action"`
			SetupPlanID string              `json:"setup_plan_id,omitempty"`
			Confirm     bool                `json:"confirm"`
			Approval    setup.ModelApproval `json:"approval"`
		}
		if !decodeModelHostJSON(w, r, &request, 4096) {
			return
		}
		// Every mutation binds the displayed source, bytes and license identity.
		plan := setup.CodingModelPlan()
		if !request.Confirm || request.Approval.PlanID != plan.ID || request.Approval.DownloadBytes != plan.DownloadBytes || request.Approval.PeakBytes != plan.PeakBytes || !slices.Equal(request.Approval.Licenses, plan.Licenses) {
			http.Error(w, "approve the exact coding-model download first", http.StatusBadRequest)
			return
		}
		if request.SetupPlanID != "" {
			_, record, admissionErr := p.approvedInstall(ctx, request.SetupPlanID)
			if admissionErr != nil || record.CodingModelPlanID != plan.ID {
				http.Error(w, "the installation has no matching coding-model approval", http.StatusConflict)
				return
			}
		}
		switch request.Action {
		case "start":
			status, err = c.StartAccepted(ctx, request.Approval)
			accepted = err == nil
		case "check":
			status, err = c.Advance(ctx, "coding")
		case "retry":
			status, err = c.Retry(ctx, "coding")
		default:
			http.Error(w, "unknown coding-model action", http.StatusBadRequest)
			return
		}
	} else {
		status, err = c.Status(ctx)
	}
	if err != nil {
		http.Error(w, "Download not confirmed: "+err.Error()+". Reopen or check again to reconcile the same saved work.", http.StatusConflict)
		return
	}
	panelJSON(w, struct {
		Status   setup.ModelStatus `json:"status"`
		Accepted bool              `json:"accepted"`
		Folder   string            `json:"folder"`
	}{status, accepted, c.StageDir})
}

type modelHostInventoryReader interface {
	ListStorePages(store string, limit int64) func(func(content.InventoryPage, error) bool)
}

type modelHostChatModel struct {
	ID     string `json:"id"`
	Store  string `json:"store"`
	Name   string `json:"name"`
	Family string `json:"family,omitempty"`
	Quant  string `json:"quant,omitempty"`
	Size   int64  `json:"size"`
	// Digest is the weights entry digest when the inventory names one.
	Digest string `json:"digest,omitempty"`
	Hosted bool   `json:"hosted"`
}

type modelHostRootState struct {
	setup.ModelHostChatRoot
	Registered     bool                 `json:"registered"`
	Reason         string               `json:"reason,omitempty"`
	Models         []modelHostChatModel `json:"models,omitempty"`
	Approval       string               `json:"approval,omitempty"`
	ApprovalDigest string               `json:"approval_digest,omitempty"`
}

type modelHostChatView struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Unavailable names why local models are off: "platform" for a computer
	// that has no local model host, "isolated" for an isolated home. Empty
	// with Available false is a read failure.
	Unavailable string               `json:"unavailable,omitempty"`
	PlanID      string               `json:"plan_id,omitempty"`
	Feature     setup.FeatureStatus  `json:"feature"`
	Engine      modelHostEngineState `json:"engine"`
	Root        *modelHostRootState  `json:"root,omitempty"`
}

type modelHostPlanRequest struct {
	PlanID  string `json:"plan_id"`
	Confirm bool   `json:"confirm"`
}

type modelHostBundledEngineRequest struct {
	PlanID         string `json:"plan_id"`
	ApprovalDigest string `json:"approval_digest"`
	Confirm        bool   `json:"confirm"`
}

type modelHostRootRequest struct {
	PlanID         string `json:"plan_id"`
	Path           string `json:"path"`
	ApprovalDigest string `json:"approval_digest"`
	Confirm        bool   `json:"confirm"`
}

type modelHostInventoryReceipt struct {
	Format       int                     `json:"format"`
	Root         setup.ModelHostChatRoot `json:"root"`
	ConfigSHA256 string                  `json:"config_sha256"`
	Program      string                  `json:"program"`
	Arguments    []string                `json:"arguments"`
	Contract     string                  `json:"contract"`
	Permission   string                  `json:"permission"`
}

// modelHostOpenAbstractions runs one openabstractions command against the
// runtime this Panel serves. Every ModelHost and provider command the Panel
// runs goes through here.
func (p *servicePanel) modelHostOpenAbstractions(ctx context.Context, args ...string) ([]byte, error) {
	args = servedRuntimeArgs(args)
	if p.modelHostOA != nil {
		return p.modelHostOA(ctx, args...)
	}
	return openAbstractionsCommand(ctx, args...)
}

// servedRuntimeArgs names the Panel's explicit runtime on a command line:
// the command otherwise dials ABSTRACTION_RUNTIME_ENDPOINT or the installed
// runtime. --runtime-program verifies that runtime's program and account as
// the Panel's own binding does. The installed runtime needs nothing added.
func servedRuntimeArgs(args []string) []string {
	if panelExplicit == nil {
		return args
	}
	return append(slices.Clone(args), "--endpoint", panelExplicit.Endpoint, "--runtime-program", panelExplicit.Program)
}

// openAbstractionsCommand runs the openabstractions command installed beside
// this Panel.
func openAbstractionsCommand(ctx context.Context, args ...string) ([]byte, error) {
	panel, err := os.Executable()
	if err != nil {
		return nil, err
	}
	name := "openabstractions"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	command := childproc.Hidden(exec.CommandContext(ctx, filepath.Join(filepath.Dir(panel), name), args...))
	var output, failure bytes.Buffer
	command.Stdout, command.Stderr = &output, &failure
	if err := command.Run(); err != nil {
		reason := strings.TrimSpace(failure.String())
		if reason == "" {
			reason = strings.TrimSpace(output.String())
		}
		if reason == "" {
			reason = err.Error()
		}
		return nil, errors.New(reason)
	}
	return output.Bytes(), nil
}

// modelHostArchiveRefused is the refusal of the publisher-archive upload for a pin
// that carries the app-local runtime, in one sentence that names the route
// that works.
const modelHostArchiveRefused = "The publisher's engine ZIP lacks the Visual C++ runtime this engine needs; stage the engine included with OpenAbstractions, or repair OpenAbstractions in Windows Settings if it is missing."

func readModelHostRecord(path string, target any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("Setup record has trailing data")
	}
	return nil
}

// modelHostReceiptMax bounds a replaced engine receipt.
const modelHostReceiptMax = 64 << 10

func writeModelHostRecord(path string, data []byte) error {
	if err := identity.LocalPath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func modelHostBase(home setup.Home) string { return filepath.Join(home.Config, "modelhost-chat") }

func (p *servicePanel) modelHostPlan(ctx context.Context, planID string) (setup.Journal, setup.State, error) {
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		return setup.Journal{}, setup.State{}, err
	}
	status, err := setupStatus(ctx, runner, journal)
	if err != nil {
		return setup.Journal{}, setup.State{}, err
	}
	if !status.Approved || !status.CurrentCatalog || (planID != "" && status.Plan.ID != planID) {
		return setup.Journal{}, setup.State{}, errors.New("review and approve the current setup plan first")
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return setup.Journal{}, setup.State{}, err
	}
	return journal, state, nil
}

func (p *servicePanel) modelHostMutationPlan(ctx context.Context, planID string) (setup.Journal, setup.State, error) {
	if planID == "" {
		return setup.Journal{}, setup.State{}, errors.New("refresh Setup and include its current plan ID before continuing")
	}
	return p.modelHostPlan(ctx, planID)
}

func (p *servicePanel) modelHostFeatureStatus(ctx context.Context) (setup.FeatureStatus, error) {
	if p.modelHostFeatureCheck != nil {
		return p.modelHostFeatureCheck()
	}
	if _, err := p.enginePackagesFolder(); err != nil {
		return setup.FeatureStatus{Reason: "Open the installed OpenAbstractions Panel to add the " + chatEngineName() + " feature"}, nil
	}
	_, ok, err := p.installedChatPackage(ctx)
	if err != nil {
		return setup.FeatureStatus{}, err
	}
	if ok {
		return setup.FeatureStatus{Available: true, Installed: true}, nil
	}
	return setup.FeatureStatus{Available: true, Reason: "Add the optional ModelHost feature to this OpenAbstractions installation"}, nil
}

// modelHostExecutable is the OA program whose installation ModelHost Setup
// uses: this process's own.
func (p *servicePanel) modelHostExecutable() (string, error) {
	if p.modelHostProgram != "" {
		return p.modelHostProgram, nil
	}
	return os.Executable()
}

func (p *servicePanel) setupModelHostChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	reply := modelHostChatView{}
	// The facts are read without a plan: an earlier release's plan or none
	// still shows what is installed. Changes need the approved current plan
	// (modelHostMutationPlan), and the reply names it only when there is one.
	if _, state, planErr := p.modelHostPlan(ctx, ""); planErr == nil {
		reply.PlanID = state.Plan.ID
	}
	var err error
	reply.Feature, err = p.modelHostFeatureStatus(ctx)
	if err != nil {
		reply.Reason = err.Error()
		panelJSON(w, reply)
		return
	}
	if !reply.Feature.Available {
		// Only a platform refusal reads "Not supported on this PC": a
		// Panel that is not the installed one, or an installation without
		// the core package, reads as waiting for the installed
		// OpenAbstractions (agent-ux 2026-11-22: Models said "Not supported"
		// while the Catalog recommended a local model).
		reply.Unavailable = "installation"
		if reply.Feature.Unsupported {
			reply.Unavailable = "platform"
		}
		reply.Reason = reply.Feature.Reason
		panelJSON(w, reply)
		return
	}
	if !reply.Feature.Installed {
		reply.Available = true
		reply.Reason = reply.Feature.Reason
		panelJSON(w, reply)
		return
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		if err == nil {
			reply.Unavailable = "isolated"
			err = errors.New("ModelHost Setup requires the installed runtime's user state")
		}
		reply.Reason = err.Error()
		panelJSON(w, reply)
		return
	}
	reply.Engine = p.chatEngineState(ctx)
	reply.Available = true
	if reply.Engine.Staged {
		programs, err := p.modelHostCorePrograms()
		if err != nil {
			reply.Reason = err.Error()
		} else if root, rootErr := p.modelHostSavedRoot(ctx, home, programs); rootErr != nil {
			reply.Reason = rootErr.Error()
		} else if root != nil {
			reply.Root = root
		}
	}
	panelJSON(w, reply)
}

func decodeModelHostJSON(w http.ResponseWriter, r *http.Request, target any, max int64) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, max))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		http.Error(w, "invalid ModelHost Setup request", http.StatusBadRequest)
		return false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "one ModelHost Setup request required", http.StatusBadRequest)
		return false
	}
	return true
}

func (p *servicePanel) setupModelHostFeatureAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request modelHostPlanRequest
	if !decodeModelHostJSON(w, r, &request, 2048) {
		return
	}
	if !request.Confirm {
		http.Error(w, "explicit permission to add ModelHost is required", http.StatusBadRequest)
		return
	}
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if _, _, err := p.modelHostMutationPlan(ctx, request.PlanID); err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	if _, err := p.ensureChatPackage(ctx); err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	feature, err := p.modelHostFeatureStatus(ctx)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	if !feature.Installed {
		http.Error(w, feature.Reason, http.StatusConflict)
		return
	}
	panelJSON(w, struct {
		Feature setup.FeatureStatus `json:"feature"`
	}{Feature: feature})
}

func (p *servicePanel) setupModelHostBundledEngine(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request modelHostBundledEngineRequest
	if !decodeModelHostJSON(w, r, &request, 2048) {
		return
	}
	if !request.Confirm || request.ApprovalDigest == "" {
		http.Error(w, "explicit approval of the exact bundled engine operation is required", http.StatusBadRequest)
		return
	}
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Minute)
	defer cancel()
	if _, _, err := p.modelHostMutationPlan(ctx, request.PlanID); err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	if !modelHostApprovedBy(request.ApprovalDigest)(p.chatPackageApproval(ctx)) {
		writeModelHostError(w, modelHostFail(http.StatusConflict, errors.New("the chat engine package changed; review the operation again")))
		return
	}
	pkg, err := p.ensureChatPackage(ctx)
	if err != nil {
		writeModelHostError(w, modelHostFail(http.StatusConflict, err))
		return
	}
	panelJSON(w, struct {
		Staged  bool   `json:"staged"`
		Path    string `json:"path"`
		Release string `json:"release"`
	}{Staged: true, Path: pkg.Root, Release: pkg.Name})
}

// modelHostStatusError carries the HTTP status a ModelHost Setup operation's
// refusal has on the Panel's routes.
type modelHostStatusError struct {
	status int
	err    error
}

func (e *modelHostStatusError) Error() string { return e.err.Error() }
func (e *modelHostStatusError) Unwrap() error { return e.err }

func modelHostFail(status int, err error) error {
	return &modelHostStatusError{status: status, err: err}
}

func writeModelHostError(w http.ResponseWriter, err error) {
	var status *modelHostStatusError
	if errors.As(err, &status) {
		http.Error(w, status.err.Error(), status.status)
		return
	}
	panelFail(w, err, http.StatusConflict)
}

// modelHostApprovedBy admits the operation whose approval digest the person
// reviewed on the Setup page.
func modelHostApprovedBy(reviewed string) func(string) bool {
	return func(digest string) bool { return subtle.ConstantTimeCompare([]byte(reviewed), []byte(digest)) == 1 }
}

// modelHostInstalled is the installed runtime's user state, the ModelHost
// feature and its programs, which every ModelHost Setup operation needs.
func (p *servicePanel) modelHostInstalled(ctx context.Context, needFeature bool) (setup.Home, modelHostPrograms, error) {
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		if err == nil {
			err = errors.New("ModelHost Setup requires the installed runtime's user state")
		}
		return setup.Home{}, modelHostPrograms{}, modelHostFail(http.StatusConflict, err)
	}
	if needFeature {
		feature, err := p.modelHostFeatureStatus(ctx)
		if err != nil || !feature.Installed {
			if err == nil {
				err = errors.New("add the OpenAbstractions ModelHost feature first")
			}
			return setup.Home{}, modelHostPrograms{}, modelHostFail(http.StatusConflict, err)
		}
	}
	programs, err := p.modelHostCorePrograms()
	if err != nil {
		return setup.Home{}, modelHostPrograms{}, modelHostFail(http.StatusConflict, err)
	}
	return home, programs, nil
}

// modelHostCorePrograms are the core programs ModelHost Setup runs, beside
// this Panel in the installation's tools folder.
func (p *servicePanel) modelHostCorePrograms() (modelHostPrograms, error) {
	if p.modelHostProgramPaths != nil {
		return p.modelHostProgramPaths()
	}
	program, err := p.modelHostExecutable()
	if err != nil {
		return modelHostPrograms{}, err
	}
	tools, ok := setup.InstalledTools(program)
	if !ok {
		return modelHostPrograms{}, errors.New("open the installed OpenAbstractions Panel to use ModelHost Setup")
	}
	programs := modelHostPrograms{Inventory: filepath.Join(tools, "inventoryd.exe")}
	info, err := os.Lstat(programs.Inventory)
	if err != nil || !info.Mode().IsRegular() {
		return modelHostPrograms{}, fmt.Errorf("the installed ModelHost support file is missing: %s", filepath.Base(programs.Inventory))
	}
	if err := identity.LocalPath(programs.Inventory); err != nil {
		return modelHostPrograms{}, err
	}
	return programs, nil
}

func (p *servicePanel) modelHostRoot(path string, home setup.Home) (setup.ModelHostChatRoot, string, string, error) {
	root, err := setup.NewModelHostChatRoot(path, home.Config)
	if err != nil {
		return setup.ModelHostChatRoot{}, "", "", err
	}
	approval := setup.ModelHostChatApproval(root)
	root.ConfigSHA256 = ""
	return root, approval, setup.ModelHostChatApprovalDigest(approval), nil
}

func (p *servicePanel) setupModelHostRootPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request struct {
		Path string `json:"path"`
	}
	if !decodeModelHostJSON(w, r, &request, 4096) {
		return
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		if err == nil {
			err = errors.New("ModelHost Setup requires the installed runtime's user state")
		}
		panelFail(w, err, http.StatusConflict)
		return
	}
	root, approval, digest, err := p.modelHostRoot(request.Path, home)
	if err != nil {
		panelFail(w, err, http.StatusBadRequest)
		return
	}
	panelJSON(w, struct {
		Root           setup.ModelHostChatRoot `json:"root"`
		Approval       string                  `json:"approval"`
		ApprovalDigest string                  `json:"approval_digest"`
	}{root, approval, digest})
}

func modelHostProviderArguments(root setup.ModelHostChatRoot, program string) []string {
	return []string{"serve", "--endpoint", "{endpoint}", "--config", root.ConfigPath, "--config-roots-only"}
}

func modelHostProviderDeclaration(list fwire.DeclarationList, root setup.ModelHostChatRoot, program string) (bool, error) {
	if list.Outcome != fwire.DeclarationListOutcomePage {
		return false, fmt.Errorf("provider registry is %s", list.Outcome.String())
	}
	for _, state := range list.Declarations {
		d := state.Declaration
		if d.Name != root.Provider {
			continue
		}
		sameProgram := identity.SameSubjectProgram(d.Program, program)
		resources := []string{"store:" + root.Store}
		contracts := []string{modelHostInventoryContract}
		return sameProgram && d.Role == fwire.DeclarationRoleProvider && d.Transport == fwire.DeclarationTransportNative &&
			d.Endpoint == root.Endpoint && slices.Equal(d.Arguments, modelHostProviderArguments(root, program)) &&
			slices.Equal(d.Contracts, contracts) && len(d.Guarantees) == 0 && slices.Equal(d.Resources, resources) &&
			len(d.Models) == 0 && d.Remote == nil && d.Host == nil && d.Activation == fwire.ActivationOnDemand, nil
	}
	return false, nil
}

// errProviderListInvalid marks a provider list answer that does not decode.
var errProviderListInvalid = errors.New("invalid provider registry response")

// providerList is the runtime's provider list. Every reader of the list calls
// it; an answer that does not decode wraps errProviderListInvalid.
func (p *servicePanel) providerList(ctx context.Context) (fwire.DeclarationList, error) {
	var list fwire.DeclarationList
	raw, err := p.modelHostOpenAbstractions(ctx, "provider", "list", "--json", "--timeout", "30s")
	if err != nil {
		return list, err
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return list, fmt.Errorf("%w: %v", errProviderListInvalid, err)
	}
	return list, nil
}

func (p *servicePanel) listModelHostProvider(ctx context.Context, root setup.ModelHostChatRoot, program string) (bool, error) {
	list, err := p.providerList(ctx)
	if err != nil {
		return false, err
	}
	return modelHostProviderDeclaration(list, root, program)
}

func (p *servicePanel) addModelHostInventoryProvider(ctx context.Context, root setup.ModelHostChatRoot, program string) error {
	args := []string{"provider", "add", root.Provider, "--program", program, "--provider-endpoint", root.Endpoint,
		"--contract", modelHostInventoryContract, "--arg=serve", "--arg=--endpoint", "--arg={endpoint}",
		"--arg=--config", "--arg=" + root.ConfigPath, "--arg=--config-roots-only", "--store", root.Store, "--json", "--timeout", "30s"}
	_, addErr := p.modelHostOpenAbstractions(ctx, args...)
	exact, listErr := p.listModelHostProvider(ctx, root, program)
	if exact {
		setup.KeepStoreConfigKeys(ctx, program, root.Provider)
		return nil
	}
	if listErr != nil {
		return errors.Join(addErr, listErr)
	}
	if addErr != nil {
		return addErr
	}
	return errors.New("the runtime did not retain the Setup-owned inventory provider declaration")
}

func (p *servicePanel) modelHostReadInventory(ctx context.Context) (modelHostInventoryReader, error) {
	if p.modelHostInventory != nil {
		return p.modelHostInventory, nil
	}
	requirements := client.Requirements{Scope: client.ScopeLocal}
	if p.modelHostInventoryResolve != nil {
		return p.modelHostInventoryResolve(ctx, requirements)
	}
	operator, err := panelStorageOperator(ctx, requirements)
	if err != nil {
		return nil, err
	}
	return operator.WithContext(ctx), nil
}

// chatEngineName is the name of the catalogue's default chat engine, or
// "chat" when the catalogue names none.
func chatEngineName() string {
	if pkg, ok := setup.DefaultEnginePackage(setup.ModalityChat); ok {
		return pkg.EngineName()
	}
	return "chat"
}

// modelHostModelApproval is the approval text an earlier release recorded;
// its digest names the person's answer, so its words stay as recorded.
func modelHostModelApproval(root setup.ModelHostChatRoot, model modelHostChatModel) string {
	return fmt.Sprintf("Allow OpenAbstractions ModelHost to load %s (%d bytes; inventory ID %s) from the selected store %s. Setup declares this exact inventory object with the pinned llama.cpp engine; the original model stays where it is. The engine starts only when an approved application asks the runtime to use it.",
		model.Name, model.Size, model.ID, model.Store)
}

// modelHostPackageFormats are the model formats installed engine packages
// read.
var modelHostPackageFormats = setup.InstalledPackageFormats

func (p *servicePanel) modelHostModels(ctx context.Context, root setup.ModelHostChatRoot) ([]modelHostChatModel, error) {
	inventory, err := p.modelHostReadInventory(ctx)
	if err != nil {
		return nil, err
	}
	// The list holds the formats installed packages read, and GGUF while no
	// installed package is known.
	formats := modelHostPackageFormats()
	if len(formats) == 0 {
		formats = []string{"gguf"}
	}
	var manifests []content.ManifestHolders
	pages, continuation := 0, ""
	for page, err := range inventory.ListStorePages(root.Store, 256) {
		var restart *content.ListRestart
		if errors.As(err, &restart) {
			manifests, pages, continuation = nil, 0, ""
			continue
		}
		if outcome, refused := inventoryRefusal(err); refused {
			return nil, fmt.Errorf("storage inventory is %s", outcome.String())
		}
		if err != nil {
			return nil, err
		}
		for _, item := range page.Manifests {
			m := item.Manifest
			if m.Store == root.Store && m.Kind == "abstraction.model/descriptor@1" && slices.Contains(formats, m.Descriptor["format"]) {
				manifests = append(manifests, item)
			}
		}
		if page.Complete {
			break
		}
		if page.Continuation == "" || page.Continuation == continuation {
			return nil, errors.New("storage inventory returned an invalid continuation")
		}
		continuation = page.Continuation
		if pages++; pages == 512 {
			return nil, errors.New("storage inventory exceeded the Setup model list limit")
		}
	}
	hosted, err := p.modelHostHosted(ctx)
	if err != nil {
		return nil, err
	}
	models := make([]modelHostChatModel, 0, len(manifests))
	for _, item := range manifests {
		m := item.Manifest
		var size int64
		var digests []string
		for _, entry := range m.Entries {
			if entry.Role == "weights" && entry.Size > 0 && entry.Locator != "" {
				size += entry.Size
				digests = append(digests, entry.Digest)
			}
		}
		if size == 0 {
			continue
		}
		name := m.ID
		for _, n := range m.Names {
			if n.Scheme == root.Store {
				name = n.Name
				break
			}
		}
		model := modelHostChatModel{ID: m.ID, Store: m.Store, Name: name, Family: m.Descriptor["family"], Quant: m.Descriptor["quant"], Size: size}
		if len(digests) == 1 {
			model.Digest = digests[0]
		}
		for _, saved := range hosted {
			if saved.Store == model.Store && saved.Object == model.ID {
				model.Hosted = true
			}
		}
		models = append(models, model)
	}
	slices.SortFunc(models, func(a, b modelHostChatModel) int { return strings.Compare(a.Name, b.Name) })
	return models, nil
}

type modelHostHostedEntry struct {
	Name    string `json:"Name"`
	Store   string `json:"Store"`
	Object  string `json:"Object"`
	Content string `json:"Content"`
}

func (p *servicePanel) modelHostHosted(ctx context.Context) ([]modelHostHostedEntry, error) {
	raw, err := p.modelHostOpenAbstractions(ctx, "models", "hosts", "--json", "--timeout", "30s")
	if err != nil {
		return nil, err
	}
	var models []modelHostHostedEntry
	if err := json.Unmarshal(raw, &models); err != nil {
		return nil, fmt.Errorf("models hosts response: %w", err)
	}
	return models, nil
}

func modelHostConfigDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func modelHostInventoryReceiptBytes(receipt modelHostInventoryReceipt) ([]byte, error) {
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (p *servicePanel) modelHostSavedRoot(ctx context.Context, home setup.Home, programs modelHostPrograms) (*modelHostRootState, error) {
	entries, err := os.ReadDir(modelHostBase(home))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var saved *modelHostRootState
	for _, entry := range entries {
		if !entry.IsDir() || !modelHostRootID(entry.Name()) {
			continue
		}
		path := filepath.Join(modelHostBase(home), entry.Name(), "receipt.json")
		var receipt modelHostInventoryReceipt
		if err := readModelHostRecord(path, &receipt); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if saved != nil {
			return nil, errors.New("Setup has more than one saved model root; choose one from the Models page")
		}
		if !modelHostSavedRootMatches(receipt.Root, home.Config) {
			return nil, errors.New("the saved model folder identity or Setup receipt changed; select the folder again")
		}
		data, err := setup.ModelHostChatInventoryConfig(receipt.Root)
		if err != nil || receipt.Format != 1 || receipt.ConfigSHA256 != modelHostConfigDigest(data) || receipt.Program != programs.Inventory ||
			receipt.Contract != modelHostInventoryContract || receipt.Permission != "inventory.provide store:"+receipt.Root.Store {
			return nil, errors.New("the saved inventory receipt does not match its explicit-root config")
		}
		config, err := os.ReadFile(receipt.Root.ConfigPath)
		if err != nil || !bytes.Equal(config, data) {
			return nil, errors.New("the saved inventory config changed; review the selected model folder again")
		}
		exact, err := p.listModelHostProvider(ctx, receipt.Root, programs.Inventory)
		if err != nil {
			return nil, err
		}
		state := &modelHostRootState{ModelHostChatRoot: receipt.Root, Registered: exact, Approval: setup.ModelHostChatApproval(receipt.Root)}
		state.ApprovalDigest = setup.ModelHostChatApprovalDigest(state.Approval)
		if !exact {
			state.Reason = "The runtime no longer has the exact Setup inventory declaration. Re-register this folder after reviewing its permission."
		} else {
			state.Models, err = p.modelHostModels(ctx, receipt.Root)
			if err != nil {
				state.Reason = "The provider is registered, but its inventory is not available yet: " + err.Error()
			}
		}
		saved = state
	}
	return saved, nil
}

func modelHostRootID(value string) bool {
	if len(value) != 24 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// Setup currently presents one selected model folder. Keep a second approved
// root from making both roots unusable when the page has no root picker.
func modelHostRootRegistrationSlot(home setup.Home, selected setup.ModelHostChatRoot) error {
	base := modelHostBase(home)
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !modelHostRootID(entry.Name()) {
			continue
		}
		rootDir := filepath.Join(base, entry.Name())
		var receipt modelHostInventoryReceipt
		err := readModelHostRecord(filepath.Join(rootDir, "receipt.json"), &receipt)
		if errors.Is(err, os.ErrNotExist) {
			config, configErr := os.ReadFile(filepath.Join(rootDir, "inventoryd.json"))
			if errors.Is(configErr, os.ErrNotExist) {
				continue
			}
			if configErr != nil {
				return configErr
			}
			if entry.Name() != selected.ID {
				return errors.New("Setup has an unfinished model-folder registration; refresh or reconcile that folder before choosing another")
			}
			approvedConfig, approvedErr := setup.ModelHostChatInventoryConfig(selected)
			if approvedErr != nil || !bytes.Equal(config, approvedConfig) {
				return errors.New("the unfinished Setup inventory config does not match this selected folder; review the folder again")
			}
			// The exact selected folder and config match. Let registration retry
			// complete the provider add and its receipt after an interrupted run.
			continue
		}
		if err != nil {
			return fmt.Errorf("the saved model-folder receipt cannot be checked: %w", err)
		}
		if receipt.Format != 1 || receipt.Root.ID != entry.Name() || !modelHostSavedRootMatches(receipt.Root, home.Config) {
			return errors.New("the saved model-folder identity or Setup receipt changed; refresh it before choosing another folder")
		}
		if receipt.Root.ID != selected.ID || receipt.Root.Path != selected.Path {
			return fmt.Errorf("Setup already has a saved model folder at %s; refresh to continue with it before choosing another folder", receipt.Root.Path)
		}
	}
	return nil
}

func modelHostSavedRootMatches(root setup.ModelHostChatRoot, configRoot string) bool {
	expected, err := setup.NewModelHostChatRoot(root.Path, configRoot)
	if err != nil {
		return false
	}
	expected.ConfigSHA256 = root.ConfigSHA256
	return expected == root
}

func (p *servicePanel) setupModelHostRootRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request modelHostRootRequest
	if !decodeModelHostJSON(w, r, &request, 8192) {
		return
	}
	if !request.Confirm {
		http.Error(w, "explicit permission to register this model folder is required", http.StatusBadRequest)
		return
	}
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if _, _, err := p.modelHostMutationPlan(ctx, request.PlanID); err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	rootState, err := p.modelHostRegisterRoot(ctx, request.Path, modelHostApprovedBy(request.ApprovalDigest))
	if err != nil {
		writeModelHostError(w, err)
		return
	}
	panelJSON(w, rootState)
}

// modelHostRegisterRoot registers one model folder as a Setup-owned
// inventory store. approve admits the folder approval's digest.
// modelHostRootRegistry reads the provider list once and reports whether it
// holds root's exact inventory declaration. Another declaration under root's
// provider name is a conflict: provider add refuses that name instead of
// replacing it.
func (p *servicePanel) modelHostRootRegistry(ctx context.Context, root setup.ModelHostChatRoot, program string) (bool, error) {
	list, err := p.providerList(ctx)
	if errors.Is(err, errProviderListInvalid) {
		return false, modelHostFail(http.StatusServiceUnavailable, errors.New("invalid provider registry response"))
	} else if err != nil {
		return false, modelHostFail(http.StatusServiceUnavailable, errors.New("could not check the runtime provider registry: "+err.Error()))
	}
	exact, err := modelHostProviderDeclaration(list, root, program)
	if err != nil {
		return false, modelHostFail(http.StatusServiceUnavailable, err)
	}
	if !exact {
		for _, declaration := range list.Declarations {
			if declaration.Declaration.Name == root.Provider {
				return false, modelHostFail(http.StatusConflict, errors.New("the Setup provider name is already used by a different declaration"))
			}
		}
	}
	return exact, nil
}

func (p *servicePanel) modelHostRegisterRoot(ctx context.Context, path string, approve func(string) bool) (modelHostRootState, error) {
	home, programs, err := p.modelHostInstalled(ctx, true)
	if err != nil {
		return modelHostRootState{}, err
	}
	if !p.chatEngineState(ctx).Staged {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, errors.New("stage and verify the pinned local engine archive first"))
	}
	root, approval, digest, err := p.modelHostRoot(path, home)
	if err != nil {
		return modelHostRootState{}, modelHostFail(http.StatusBadRequest, err)
	}
	if !approve(digest) {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, errors.New("the folder or its approval text changed; review it again"))
	}
	if err := modelHostRootRegistrationSlot(home, root); err != nil {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, err)
	}
	config, err := setup.ModelHostChatInventoryConfig(root)
	if err != nil {
		return modelHostRootState{}, modelHostFail(http.StatusBadRequest, err)
	}
	root.ConfigSHA256 = modelHostConfigDigest(config)
	if err := os.MkdirAll(filepath.Dir(root.ConfigPath), 0o700); err != nil {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, err)
	}
	if existing, err := os.ReadFile(root.ConfigPath); err == nil {
		if !bytes.Equal(existing, config) {
			return modelHostRootState{}, modelHostFail(http.StatusConflict, errors.New("a different config already occupies this Setup-owned path"))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, err)
	}
	exact, err := p.modelHostRootRegistry(ctx, root, programs.Inventory)
	if err != nil {
		return modelHostRootState{}, err
	}
	if existing, err := os.ReadFile(root.ConfigPath); errors.Is(err, os.ErrNotExist) {
		if err := writeModelHostRecord(root.ConfigPath, config); err != nil {
			return modelHostRootState{}, modelHostFail(http.StatusConflict, errors.New("could not write the approved inventory config: "+err.Error()))
		}
	} else if err != nil {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, err)
	} else if !bytes.Equal(existing, config) {
		return modelHostRootState{}, modelHostFail(http.StatusConflict, errors.New("the approved inventory config changed before registration"))
	}
	if err := saveModelHostFolder(ctx, root.Store, root.Path); err != nil {
		return modelHostRootState{}, err
	}
	if !exact {
		if err := p.addModelHostInventoryProvider(ctx, root, programs.Inventory); err != nil {
			return modelHostRootState{}, modelHostFail(http.StatusServiceUnavailable, errors.New("the approved config is saved; provider registration is unresolved and can be retried: "+err.Error()))
		}
	}
	receipt := modelHostInventoryReceipt{Format: 1, Root: root, ConfigSHA256: root.ConfigSHA256, Program: programs.Inventory,
		Arguments: modelHostProviderArguments(root, programs.Inventory), Contract: modelHostInventoryContract,
		Permission: "inventory.provide store:" + root.Store}
	receiptData, err := modelHostInventoryReceiptBytes(receipt)
	if err != nil {
		return modelHostRootState{}, modelHostFail(http.StatusInternalServerError, err)
	}
	if err := writeModelHostRecord(root.ReceiptPath, receiptData); err != nil {
		var existing modelHostInventoryReceipt
		if readModelHostRecord(root.ReceiptPath, &existing) != nil || existing.Format != receipt.Format || existing.Root.ID != receipt.Root.ID || existing.Root.Path != receipt.Root.Path ||
			existing.ConfigSHA256 != receipt.ConfigSHA256 || existing.Program != receipt.Program || !slices.Equal(existing.Arguments, receipt.Arguments) {
			return modelHostRootState{}, modelHostFail(http.StatusConflict, errors.New("provider registration succeeded but Setup could not save its exact receipt: "+err.Error()))
		}
	}
	registered, err := p.listModelHostProvider(ctx, root, programs.Inventory)
	if err != nil || !registered {
		if err == nil {
			err = errors.New("runtime did not retain the exact Setup declaration")
		}
		return modelHostRootState{}, modelHostFail(http.StatusServiceUnavailable, errors.New("provider registration needs reconciliation: "+err.Error()))
	}
	models, modelErr := p.modelHostModels(ctx, root)
	rootState := modelHostRootState{ModelHostChatRoot: root, Registered: true, Models: models, Approval: approval, ApprovalDigest: digest}
	if modelErr != nil {
		rootState.Reason = "The inventory provider is registered; its first inventory read is still pending: " + modelErr.Error()
	}
	return rootState, nil
}

// modelHostUnhostRequest names one hosted inventory object.
type modelHostUnhostRequest struct {
	Store   string `json:"store"`
	ID      string `json:"id"`
	Confirm bool   `json:"confirm"`
	// Models are the names the removed model goes by; the account defaults
	// drop them in the same action.
	Models []string `json:"models,omitempty"`
}

// setupModelHostUnhost is the Models page's Remove from OA: the model host
// stops hosting one model (openabstractions models unhost). The file stays
// where it is; the last model withdraws the model host and stops its
// engine. The answer is verified against the hosted list.
func (p *servicePanel) setupModelHostUnhost(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request modelHostUnhostRequest
	if !decodeModelHostJSON(w, r, &request, 4096) {
		return
	}
	if !request.Confirm {
		http.Error(w, "explicit permission to stop hosting this exact model is required", http.StatusBadRequest)
		return
	}
	if !modelHostInventoryName(request.Store) || !modelHostInventoryName(request.ID) {
		http.Error(w, "invalid model", http.StatusBadRequest)
		return
	}
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	p.logAction(ctx, "modelhost.unhost", map[string]string{"model.store": request.Store, "model.object": request.ID})
	// Setup's step keeps the person's removal of its model before the model
	// host forgets it (recordStepRemoval).
	if err := p.recordStepRemoval(ctx, request.Store, request.ID); err != nil {
		writeModelHostError(w, modelHostFail(http.StatusServiceUnavailable, errors.New("OpenAbstractions could not record the removal for Setup, so the model is still hosted: "+err.Error())))
		return
	}
	if err := p.modelHostDeclare(ctx, "models", "unhost", request.Store+"/"+request.ID, "--json", "--timeout", "30s"); err != nil {
		writeModelHostError(w, modelHostFail(http.StatusConflict, errors.New("the model host kept the model: "+err.Error())))
		return
	}
	hosted, err := p.modelHostHosted(ctx)
	if err != nil {
		writeModelHostError(w, modelHostFail(http.StatusServiceUnavailable, errors.New("the unhost command returned, but the Panel could not verify it: "+err.Error())))
		return
	}
	for _, item := range hosted {
		if item.Store == request.Store && item.Object == request.ID {
			writeModelHostError(w, modelHostFail(http.StatusServiceUnavailable, errors.New("the runtime still hosts the model")))
			return
		}
	}
	if err := forgetRemovedModel(ctx, p.modelsNoLongerListed(ctx, request.Models, hosted)); err != nil {
		slog.Warn("removed model stays in a saved default: {cause}", "component", "models", "models", request.Models, "cause", err)
	}
	panelJSON(w, struct {
		Unhosted bool `json:"unhosted"`
	}{Unhosted: true})
}

// modelHostInventoryName admits a store name or inventory object id: no
// separator the command line's <store>/<id> form would split on.
func modelHostInventoryName(value string) bool {
	return value != "" && len(value) <= 256 && !strings.ContainsAny(value, "/\\\x00") && strings.TrimSpace(value) == value && !strings.HasPrefix(value, "-")
}

// modelHostHostModel declares one inventory object of the Setup-approved
// store as a hosted model. approve admits the model approval's digest.
func (p *servicePanel) modelHostHostModel(ctx context.Context, store, id string, approve func(string) bool, engineArgs []string, name string, content ...string) error {
	home, programs, err := p.modelHostInstalled(ctx, false)
	if err != nil {
		return err
	}
	if !p.chatEngineState(ctx).Staged {
		return modelHostFail(http.StatusConflict, errors.New("stage and verify the pinned local engine archive first"))
	}
	root, err := p.modelHostSavedRoot(ctx, home, programs)
	if err != nil || root == nil || !root.Registered {
		if err == nil {
			err = errors.New("register an approved model folder first")
		}
		return modelHostFail(http.StatusConflict, err)
	}
	if store != root.Store {
		return modelHostFail(http.StatusConflict, errors.New("the selected model is outside the Setup-approved store"))
	}
	model, err := p.findModelHostModel(ctx, *root, id)
	if err != nil {
		return modelHostFail(http.StatusConflict, err)
	}
	if !approve(setup.ModelHostChatApprovalDigest(modelHostModelApproval(root.ModelHostChatRoot, model))) {
		return modelHostFail(http.StatusConflict, errors.New("the selected model changed; review its approval again"))
	}
	// The Panel writes the declaration the command plans (FAC-R9).
	err = p.modelHostDeclare(ctx, modelHostHostArgs(store, id, engineArgs, name, content...)...)
	if err != nil {
		return modelHostFail(http.StatusConflict, errors.New("the model host declaration was not written: "+err.Error()))
	}
	hosted, err := p.modelHostHosted(ctx)
	if err != nil {
		return modelHostFail(http.StatusServiceUnavailable, errors.New("the host command returned, but Setup could not verify the declaration: "+err.Error()))
	}
	for _, item := range hosted {
		if item.Store == store && item.Object == id {
			return nil
		}
	}
	return modelHostFail(http.StatusServiceUnavailable, errors.New("the runtime did not retain the hosted model declaration"))
}

// modelHostHostArgs is the openabstractions models host command for one
// inventory object, with each engine argument as its own --engine-arg. It
// names no engine and no program: the command adds the object to the
// registration of the installed package that serves chat. A name is the one
// callers ask for (--as); empty keeps the store's own name for the object.
// This is the one place the engine-neutral models host form is called.
func modelHostHostArgs(store, id string, engineArgs []string, name string, content ...string) []string {
	args := []string{"models", "host", store + "/" + id}
	if name != "" {
		args = append(args, "--as", name)
	}
	if len(content) == 1 && content[0] != "" {
		args = append(args, "--content", content[0])
	}
	for _, arg := range engineArgs {
		args = append(args, "--engine-arg="+arg)
	}
	return append(args, "--json", "--timeout", "30s")
}

func (p *servicePanel) findModelHostModel(ctx context.Context, root modelHostRootState, id string) (modelHostChatModel, error) {
	models, err := p.modelHostModels(ctx, root.ModelHostChatRoot)
	if err != nil {
		return modelHostChatModel{}, err
	}
	for _, model := range models {
		if model.ID == id {
			return model, nil
		}
	}
	return modelHostChatModel{}, errors.New("that model is no longer in the selected store; refresh the inventory")
}

var _ = multipart.ErrMessageTooLarge

// errModelHostFolderNotSaved is what the person reads when the chosen folder
// could not be written to the model folders setting.
var errModelHostFolderNotSaved = errors.New("OpenAbstractions couldn't save this folder as a place for models. Try again.")

// saveModelHostFolder writes the chosen folder to the model folders setting.
// A failure writes its cause to the log and answers the person's sentence.
func saveModelHostFolder(ctx context.Context, store, folder string) error {
	editor, err := setup.SetupStoreRootsEditor(ctx)
	if err == nil {
		err = setup.WriteStoreRoot(editor, store, folder)
	}
	if err != nil {
		slog.Warn("the folder for {store} was not saved as a model folder: {cause}", "component", "model hosting", "store", store, "cause", err)
		return modelHostFail(http.StatusServiceUnavailable, errModelHostFolderNotSaved)
	}
	return nil
}
