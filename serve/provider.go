package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go-core/resolverhost"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Declarations: providers/<name>.json in the runtime state directory, served
// through abstraction.facade/registry@1 and registry@2 (research/provider-registry DECISION.md).
// The registry is the one directory of the programs the runtime knows, in
// three roles: a provider it launches on demand or attaches to and binds by
// program path, a host it reaches over HTTP through the router, and another
// runtime reached over mutual TLS. Every declared contract but an inventory
// source is a resolver candidate after the runtime's own services, and a
// remote runtime is a router host.
const (
	providersDir          = "providers"
	providerFileVersion   = 2
	providerBindingPrefix = "provider-binding-v1:"
	transportNative       = "oa-native@1"
	transportRemote       = "oa-remote@1"
	transportHTTP         = "http@1"
	providerEndpointToken = "{endpoint}"
	maxProviders          = 64
)

var (
	providerName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	providerEndpoint = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	contractName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}/[a-z0-9][a-z0-9_.-]{0,63}@[1-9][0-9]{0,8}$`)
	resourceName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

// runtimeServices are the endpoint names this runtime serves itself. A
// provider declares none of them: the runtime routes its own calls to a
// provider's declared endpoint once the provider answers on its runtime
// leaf (listen.Route), and a runtime service's name would send the
// runtime's calls for that service to the provider.
var runtimeServices = []string{"runtime-v1", "logging-v1", "config-v1", "job-acceptance-v1", "model-v1", "router-v1",
	"resource-table-v1", "storage-content-v1", "credentials-v1", "rights-authorization-v1", "asks-application-v1",
	"applications-v1", "registry-v1", "inference-v1", "inference-remote-v1", "lend-v1"}

// runtimeServiceEndpoint reports whether a local declaration's endpoint is
// one of runtimeServices or a legacy service name this runtime serves.
func runtimeServiceEndpoint(d providerDeclaration) bool {
	return !d.remote() && (slices.Contains(runtimeServices, d.Endpoint) || slices.Contains(legacyRuntimeServices, d.Endpoint))
}

// legacyRuntimeServices are the runtime's services with their own codecs.
var legacyRuntimeServices = []string{"asks", "rights", "router"}

// providerFile is one declaration as kept on disk. Source and Disabled are
// the runtime's reading of where the declaration came from and whether an
// operator withdrew it; ShippedProgram is the bare name a bundled program was
// shipped under before an installation reading resolved Declaration.Program
// to its absolute path beside the tools directory; none of the three is
// serialized, so a file's binding identity does not change with them.
// ProductPresence is ephemeral observation provenance, also excluded from disk
// and binding identity; it grants no registry or capability authority.
type providerFile struct {
	Version     int                 `json:"version"`
	Generation  string              `json:"generation,omitempty"`
	Declaration providerDeclaration `json:"declaration"`
	DeclaredBy  string              `json:"declared_by"`
	DeclaredAt  int64               `json:"declared_unix_ms"`
	Source      string              `json:"-"`
	// heldAside marks a declaration a set-aside record holds back.
	heldAside      bool
	Disabled       bool   `json:"-"`
	ShippedProgram string `json:"-"`
	// PackageRoot is the engine package root an installation reading took
	// the declaration from, empty for every other declaration.
	PackageRoot        string                      `json:"-"`
	ProductPresence    string                      `json:"-"` // ephemeral observer provenance; never registration authority
	ProductProgram     string                      `json:"-"` // native program already verified by modelobserver; no capability authority
	ProviderFacet      *registration.ProviderFacet `json:"-"` // immutable projection from the canonical registration spec
	RegistrationKey    string                      `json:"-"`
	registrationSource registration.Source         // canonical provider facet owner
	applicationHost    *applicationLocalHost
	// unbound names why an account package root's declaration.json or
	// models.json is not the file its pinned oa-engine.json lists; such a
	// root waits for the person's Keep.
	unbound string
	// disabledWhy is a registration's runtime refusal, empty for a person's
	// or a recorded disabled name. noSavedImage describes a native Windows
	// PROGRAM locator whose canonical record holds no image evidence.
	disabledWhy  string
	noSavedImage bool
	// listProgramChanged exposes the changed image in the Registry read only.
	listProgramChanged bool
	// waiting are the modality:model pairs a changed registration of this
	// served declaration adds, which wait for the person's Keep.
	waiting []string
	// serving is the declaration that serves while this one, a changed
	// registration, waits for the person's Keep; nil serves this one as
	// listed (servingView).
	serving             *providerFile
	pendingInstallation bool
	explicitOperator    bool
	offListHeld         bool
	observed            []byte `json:"-"`
}

func slicesIndexProvider(files []providerFile, name string) int {
	return slices.IndexFunc(files, func(file providerFile) bool {
		return file.Declaration.Name == name
	})
}

// servingView is files as the runtime serves them: a changed registration
// waiting for Keep serves the declaration that served before it, unchanged.
// Listings and edits read files as declared.
func servingView(files []providerFile) []providerFile {
	out := make([]providerFile, len(files))
	for i, f := range files {
		out[i] = f.servingFile()
	}
	return out
}

func (f providerFile) servingFile() providerFile {
	if f.serving != nil {
		return *f.serving
	}
	return f
}

// bindingID includes registration generation and its trusted configuration.
// Existing version-2 records without a generation retain a deterministic legacy
// identity. Every declaration made through add gets a fresh random generation.
func (f providerFile) bindingID() string {
	//unchecked: providerFile is plain int64/string/bool fields, which json.Marshal cannot fail on
	raw, _ := json.Marshal(f)
	if f.Declaration.Name == setupPictureProviderName && slices.Contains(f.Declaration.resources("store"), setupPictureStore) {
		// The reserved store's acceptance cannot survive an ownership change
		// even when the legacy-readable declaration and generation match.
		raw = append(raw, f.registrationSource.String()...)
	}
	sum := sha256.Sum256(raw)
	return providerBindingPrefix + hex.EncodeToString(sum[:])
}

// launchFieldsDiffer names the fields that bindingID leaves out and that
// a launch check compares, where f and g differ: the registration key and
// the provider facet with its recipes. It names fields, never values.
func (f providerFile) launchFieldsDiffer(g providerFile) []string {
	var differ []string
	if f.RegistrationKey != g.RegistrationKey {
		differ = append(differ, "registration key")
	}
	if !reflect.DeepEqual(f.ProviderFacet, g.ProviderFacet) {
		differ = append(differ, "provider facet")
	}
	return differ
}

// sameLaunch reports whether a launch check reads f and g as the same
// registration: one binding and the same launch fields.
func (f providerFile) sameLaunch(g providerFile) bool {
	return f.bindingID() == g.bindingID() && len(f.launchFieldsDiffer(g)) == 0
}

type providerDeclaration struct {
	Name                string                `json:"name"`
	Program             string                `json:"program"`
	Arguments           []string              `json:"arguments"`
	Endpoint            string                `json:"endpoint"`
	Transport           string                `json:"transport"`
	Contracts           []string              `json:"contracts"`
	Guarantees          []string              `json:"guarantees,omitempty"`
	Resources           []string              `json:"resources,omitempty"`
	Models              []string              `json:"models,omitempty"`
	SupportedExtensions []providerExtension   `json:"supported_extensions,omitempty"`
	Activation          string                `json:"activation"`
	Remote              *inferenceRemoteTrust `json:"remote,omitempty"`
	Role                string                `json:"role,omitempty"`
	Host                *providerHost         `json:"host,omitempty"`
}

type providerExtension struct {
	Profile string `json:"profile"`
	Key     string `json:"key"`
}

func extensionsOf(in []wire.DeclarationExtension) []providerExtension {
	out := make([]providerExtension, len(in))
	for i, entry := range in {
		out[i] = providerExtension{Profile: entry.Profile, Key: entry.Key}
	}
	return out
}

func (d providerDeclaration) wireExtensions() []wire.DeclarationExtension {
	out := make([]wire.DeclarationExtension, len(d.SupportedExtensions))
	for i, entry := range d.SupportedExtensions {
		out[i] = wire.DeclarationExtension{Profile: entry.Profile, Key: entry.Key}
	}
	return out
}

func declarationOf(d wire.Declaration) providerDeclaration {
	out := providerDeclaration{Name: d.Name, Program: d.Program, Arguments: slices.Clone(d.Arguments), Endpoint: d.Endpoint, Transport: d.Transport.String(),
		Contracts: slices.Clone(d.Contracts), Guarantees: slices.Clone(d.Guarantees), Resources: slices.Clone(d.Resources), Models: slices.Clone(d.Models),
		Activation: d.Activation.String(), Host: hostOf(d.Host)}
	if d.Role != 0 {
		out.Role = d.Role.String()
	}
	if r := d.Remote; r != nil {
		out.Remote = &inferenceRemoteTrust{ServerName: r.ServerName, Roots: r.Roots, Certificate: r.Certificate, Key: r.Key, Credential: r.Credential}
	}
	return out
}

// role is what the declaration is. A file that names no role reads its shape:
// oa-remote@1 is a remote runtime, http@1 a host, and anything else a
// provider (facade CONTRACT.md FAC-R6).
func (d providerDeclaration) role() wire.DeclarationRole {
	if d.Role != "" {
		if role, ok := wire.ParseDeclarationRole(d.Role); ok {
			return role
		}
		return 0
	}
	switch d.Transport {
	case transportRemote:
		return wire.DeclarationRoleRemote
	case transportHTTP:
		return wire.DeclarationRoleHost
	}
	return wire.DeclarationRoleProvider
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return slices.Clone(s)
}

func (d providerDeclaration) wire() wire.Declaration {
	activation, _ := wire.ParseActivation(d.Activation)
	transport, _ := wire.ParseDeclarationTransport(d.Transport)
	out := wire.Declaration{Name: d.Name, Program: d.Program, Arguments: nonNil(d.Arguments), Endpoint: d.Endpoint, Transport: transport,
		Contracts: nonNil(d.Contracts), Guarantees: slices.Clone(d.Guarantees), Resources: slices.Clone(d.Resources), Models: slices.Clone(d.Models),
		Activation: activation, Role: d.role(), Host: d.Host.wire()}
	if r := d.Remote; r != nil {
		out.Remote = &wire.RemoteTrust{ServerName: r.ServerName, Roots: r.Roots, Certificate: r.Certificate, Key: r.Key, Credential: r.Credential}
	}
	return out
}

// resources returns the names of one resource kind, in declaration order.
func (d providerDeclaration) resources(kind string) []string {
	var out []string
	for _, r := range d.Resources {
		if k, name, ok := strings.Cut(r, ":"); ok && k == kind {
			out = append(out, name)
		}
	}
	return out
}

// mediatedInferenceProfiles are the declared profiles this runtime can route
// through the corresponding public native inference contract. A profile name
// alone must not silently advertise an undeclared service. Profile chat is
// served by chat@1 or by chat@3 alone: an oa-ipc engine package serves the
// contracts its manifest lists (provider kit KIT-PK4), and the runtime
// relays chat@3 to a native provider on chat@3.
func (d providerDeclaration) mediatedInferenceProfiles() []string {
	var profiles []string
	declared := d.resources("profile")
	if len(declared) == 0 && slices.Contains(d.Contracts, inference.Contract) {
		// Legacy chat-only native declarations predate explicit profile resources.
		return []string{router.ProfileChat}
	}
	for _, profile := range declared {
		if contract := profileContracts[profile]; contract != "" && slices.Contains(d.Contracts, contract) ||
			profile == router.ProfileChat && slices.Contains(d.Contracts, inference.ChatV3Contract) {
			profiles = append(profiles, profile)
		}
	}
	return profiles
}

// profileContracts is the public native inference contract of each profile
// the runtime mediates.
var profileContracts = map[string]string{
	router.ProfileChat:          inference.Contract,
	router.ProfileEmbed:         inference.EmbedContract,
	router.ProfileTranscription: inference.TranscriptionContract,
	router.ProfileSpeech:        inference.SpeechContract,
	router.ProfileImage:         inference.ImageContract,
	router.ProfileLive:          inference.LiveContract,
	// A video provider is reached by the runtime's job executor alone;
	// applications submit video as a job (inference CONTRACT.md INF-G5).
	router.ProfileVideo: inference.VideoContract,
}

// jobOnlyProfiles are mediated profiles the runtime offers applications no
// endpoint for: the job executor is their one caller.
var jobOnlyProfiles = map[string]bool{router.ProfileVideo: true}

// validScopedModels reports whether no model entry is scoped to a profile
// the declaration lists without serving it. Entries are read against the
// mediated profiles, the implicit chat profile of a legacy chat-only
// declaration included (router.DeclaredEntry, ROUTE-D9); an entry scoped to a
// listed profile whose contract is missing would read as a model named
// "<profile>:<model>" for every served profile, and is refused.
func (d providerDeclaration) validScopedModels() bool {
	listed := d.resources("profile")
	for _, entry := range d.Models {
		if _, profile := router.DeclaredEntry(entry, listed); profile != "" && !slices.Contains(d.mediatedInferenceProfiles(), profile) {
			return false
		}
	}
	return true
}

func (d providerDeclaration) remote() bool { return d.Transport == transportRemote }

func (d providerDeclaration) host() bool { return d.Transport == transportHTTP }

// validHostDeclaration returns the invalid field of a role host declaration,
// or "". A host carries no OA program, endpoint, contract or guarantee: what
// it is, is its engine (facade CONTRACT.md FAC-R6).
func validHostDeclaration(d providerDeclaration) string {
	switch {
	case d.Program != "" || len(d.Arguments) > 0:
		return "program"
	case d.Endpoint != "":
		return "endpoint"
	case len(d.Contracts) > 0:
		return "contracts"
	case len(d.Guarantees) > 0:
		return "guarantees"
	case len(d.Models) > 0:
		return "models"
	case len(d.SupportedExtensions) > 0:
		return "supported_extensions"
	case d.Remote != nil:
		return "remote"
	case d.Activation != wire.ActivationAttach.String():
		return "activation"
	case d.Host == nil:
		return "host"
	}
	h := d.Host
	entry := iwire.HostEntry{Name: d.Name, Hosted: h.Hosted, Kind: h.Kind, Base: h.Base, Credential: h.Credential, Profiles: d.resources("profile")}
	if c := h.Ceiling; c != nil {
		entry.Ceiling = ceilingLimit(*c)
	}
	switch field := validEntry(entry); field {
	case "":
		return ""
	case "name", "profiles":
		return field
	}
	return "host"
}

func validProviderModel(name string) bool {
	if name == "" || len(name) > 256 || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validProviderDeclaration returns the invalid field of a declaration, or "".
func validProviderDeclaration(d providerDeclaration) string {
	distinct := func(values []string, max int, valid func(string) bool) bool {
		if len(values) > max {
			return false
		}
		seen := map[string]bool{}
		for _, v := range values {
			if seen[v] || !valid(v) {
				return false
			}
			seen[v] = true
		}
		return true
	}
	text := func(v string, max int) bool { return v != "" && len(v) <= max && !strings.ContainsAny(v, "\x00\r\n") }
	role := d.role()
	switch {
	case role == 0,
		role == wire.DeclarationRoleRemote != d.remote(),
		role == wire.DeclarationRoleHost != d.host():
		return "role"
	}
	if !distinct(d.Resources, 64, validResource) {
		return "resources"
	}
	if role == wire.DeclarationRoleHost {
		if !providerName.MatchString(d.Name) {
			return "name"
		}
		return validHostDeclaration(d)
	}
	if d.Host != nil {
		return "host"
	}
	switch {
	case !providerName.MatchString(d.Name):
		return "name"
	case d.remote() && d.Program != "",
		!d.remote() && (!text(d.Program, 4096) || !filepath.IsAbs(d.Program) || filepath.Clean(d.Program) != d.Program):
		return "program"
	case len(d.Arguments) > 64 || slices.ContainsFunc(d.Arguments, func(a string) bool { return !text(a, 4096) }) || d.remote() && len(d.Arguments) > 0:
		return "arguments"
	case d.Transport != transportNative && d.Transport != transportRemote:
		return "transport"
	case !d.remote() && !providerEndpoint.MatchString(d.Endpoint), runtimeServiceEndpoint(d):
		return "endpoint"
	case d.remote():
		if _, err := remoteAddress(d.Endpoint); err != nil {
			return "endpoint"
		}
	}
	switch {
	case len(d.Contracts) == 0 || !distinct(d.Contracts, 16, contractName.MatchString):
		return "contracts"
	case !distinct(d.Guarantees, 16, func(g string) bool { return text(g, 256) }):
		return "guarantees"
	case !distinct(d.Resources, 64, validResource):
		return "resources"
	case !distinct(d.Models, 64, validProviderModel) || d.remote() && len(d.Models) > 0 || !d.validScopedModels():
		return "models"
	case !validProviderExtensions(d):
		return "supported_extensions"
	case d.remote() != (d.Activation == wire.ActivationRemote.String()),
		d.Activation != wire.ActivationOnDemand.String() && d.Activation != wire.ActivationAttach.String() && d.Activation != wire.ActivationRemote.String():
		return "activation"
	case d.remote() != (d.Remote != nil):
		return "remote"
	case d.Remote != nil && (d.Remote.ServerName == "" || len(d.Remote.ServerName) > 253 || strings.ContainsAny(d.Remote.ServerName, "/:@ ") ||
		d.Remote.Credential != "" && !validCredentialName(d.Remote.Credential)):
		return "remote"
	}
	return validProviderStores(d)
}

func validProviderExtensions(d providerDeclaration) bool {
	if len(d.SupportedExtensions) > 64 {
		return false
	}
	profiles := d.mediatedInferenceProfiles()
	seen := make(map[providerExtension]bool, len(d.SupportedExtensions))
	for _, entry := range d.SupportedExtensions {
		owner, name, ok := strings.Cut(entry.Key, "/")
		if !slices.Contains(profiles, entry.Profile) || !ok || owner == "" || name == "" || len(entry.Key) > 128 ||
			!utf8.ValidString(entry.Key) || strings.ContainsFunc(entry.Key, unicode.IsControl) ||
			strings.HasPrefix(entry.Key, inference.ReservedExtensionPrefix) || seen[entry] {
			return false
		}
		seen[entry] = true
	}
	return true
}

// validResource reports whether r is <kind>:<name> of a declared resource kind.
func validResource(r string) bool {
	kind, name, ok := strings.Cut(r, ":")
	if !ok || !slices.Contains(wire.DeclarationResourceKinds, kind) {
		return false
	}
	if kind == "profile" {
		return validProfiles([]string{name})
	}
	return resourceName.MatchString(name)
}

// runtimeProviders reads the declarations, supervises each provider and
// offers its contracts as resolver candidates. It implements the facade
// runtime's DeclaredProviders.
type runtimeProviders struct {
	// leftOut is the last no-host log line per model and caller, under
	// leftOutMu; a line is written again only when its reasons change or
	// the model was served in between.
	leftOutMu sync.Mutex
	leftOut   map[string]string
	// generationSource draws each declaration's generation; nil draws from
	// crypto/rand.
	generationSource io.Reader
	// heldPlacing names a downloaded file of a held offer in the runtime's
	// held folder; nil names none.
	heldPlacing heldOfferPlacing
	// applicationForProgram is the kept registration whose program is
	// program, or "", read on ctx; an error is a registration that could not
	// be read. Nil knows none.
	applicationForProgram func(ctx context.Context, program string) (string, error)
	// agentEnrollment reads an agent enrollment for the integration update
	// wait; nil reads none.
	agentEnrollment releases.EnrolledFunc
	// heldOffMu guards heldOffLogged, the sorted names the operator off
	// list held off at the last logged read.
	heldOffMu                   sync.Mutex
	heldOffLogged               *string
	registrationsDisabledLogged *string
	hostBindings                *runtimeHostBindings
	startupEngineSurvey         atomic.Pointer[startupHostSurveyScope]
	// managedBindings holds, by binding ID, the managed standing of each
	// native router host the last complete nativeInferenceHosts pass built.
	// Each complete pass replaces the whole map, so a removed or changed
	// declaration stops answering. managedHost reads it without p.mu: the
	// first-use tier is read while the applications directory validates a
	// manifest, and a router survey can hold p.mu while it waits for that
	// directory.
	managedBindings atomic.Pointer[map[string]bool]
	// awaitingMaker holds, by name, the program of each installed package
	// the last takeover pass left waiting for the person's Keep: another
	// maker's package whose name a removed program's registration holds.
	awaitingMaker atomic.Pointer[map[string]string]
	// takeoverRules moves every rule of one program to another and carries
	// other subjects' rules on the first program's path to the second, in
	// one rights edit; nil when rights do not run, which moves nothing.
	takeoverRules func(ctx context.Context, from, to string, sourceStays bool) error
	// takeoverBlocks moves only the Blocks of one program to another and
	// carries other subjects' Blocks on its path, for a package program
	// that already holds a registration.
	takeoverBlocks func(ctx context.Context, from, to string, sourceStays bool) error
	// packageWordRules carries the rules on one provider name to another
	// when words of its line move there; nil when rights do not run.
	packageWordRules func(ctx context.Context, from, to string) error

	// packagesByPath is set on the isolated runtime engine check starts
	// (--engine-check), the one runtime that serves an engine package by
	// path (architect ruling 48.4); every other runtime refuses one with
	// enginePackageByPathReason.
	packagesByPath bool
	// pictureStoreRead is set once the inventory has read OA's picture
	// store; offer recipes apply to package hosts from then on
	// (offer_recipes.go).
	pictureStoreRead atomic.Bool
	// pathFolders is the folders the last inventory composition says other
	// programs read, for the model catalogue's path-reader check
	// (runtime_pathreaders.go).
	pathFolders       atomic.Pointer[pathReaderView]
	pathReaderChanges chan struct{} // guarded by mu
	endpointFor       func(string) (string, error)
	// nativeLimit is why this runtime cannot start native providers
	// (nativeProviderLimit), "" when its transport proves programs.
	nativeLimit string
	// handoffRuntime is this runtime's runtime-v1 Mach service endpoint when
	// each launch draws a handoff endpoint (ID-M7), else "".
	handoffRuntime string
	// admittedOperator reports whether a program path is the image of
	// component, oa:panel or oa:presenter, the runtime admits
	// (runtimeRights.matchesPanel, matchesPresenter); nil admits none.
	admittedOperator func(component, program string) bool
	// operatorCaller reports whether a program path is one of the runtime's
	// operator programs, the person's own commands
	// (runtimeRights.isOperator); nil admits none.
	operatorCaller                func(program string) bool
	registrationDirectory         func() *applicationDirectory
	readyRegistrationDirectory    atomic.Pointer[applicationDirectory]
	shippedImageUpdated           func()
	shippedImagesUnresolved       func(context.Context, []shippedImageReviewCandidate)
	programReviewQuestion         func(key, revision string) string
	programReviewUnavailable      func(key, revision string) bool
	programReviewProviderQuestion func(name string) string
	// programReviewNeed raises the program review of registration key again
	// at a need for its model, when the question asked expired or none was.
	programReviewNeed     func(key string)
	programReviewChanged  func()
	stopProgramReview     func() error
	returnedImageReview   atomic.Pointer[watch.Recheck]
	installationDiscovery atomic.Pointer[watch.Recheck]
	// installationWatch stops the watch on the installation's declarations
	// folder and waits for it (followInstallationDeclarations).
	installationWatch    atomic.Pointer[func()]
	imageReadingsChanged atomic.Bool
	observeShippedImage  func(context.Context, string, *applicationV3Source) (registration.Verification, *applicationV3Source, func() error, func() error)
	// adoptMu serializes the startup adoption; adopted records that it
	// completed, so the runtime adopts before reporting ready and Serve
	// does not adopt a second time.
	adoptMu adoptLock
	adopted bool
	mu      sync.Mutex
	dir     string
	// storeLists writes each provider's store list.
	storeLists *providerStoreLists
	// storeRootsSetting reads the storage.local_store_roots setting; nil
	// reads none.
	storeRootsSetting func(context.Context) (map[string]string, error)
	// installation is the directory the installation's declaration files live
	// in, beside the runtime executable; empty when it cannot be named.
	installation string
	// modelStore is this runtime's model store, which the standing model
	// residency is told to keep its span records in.
	modelStore string
	// disabledPath records the names an operator withdrew.
	disabledPath string
	// liveReadings keeps each live-models provider's last reading.
	liveReadings *liveReadings
	// removedPath records the models a person removed from the model host
	// (models_discovered.go), which the reconciler leaves out.
	removedPath string
	// routerHostStates reads the router's latest survey of its hosts; nil
	// before the router exists.
	routerHostStates func() []router.HostState
	// routerHostSnapshot includes the survey time for product promotion reuse.
	routerHostSnapshot func() ([]router.HostState, time.Time)
	// conversationContext answers the context one conversation gets for a
	// curated family the model host serves; nil reports none.
	conversationContext conversationContext
	// ownWindows reports whether a local base is a window this runtime
	// answers at itself; nil reports none. The product survey leaves those
	// out: they are this runtime, and its own handlers read the survey.
	ownWindows atomic.Pointer[func(base string) bool]
	// products reads the host declarations the products on this machine make
	// from their own records; nil reads none. A product record is read at
	// most once every half productDeclarationAge, because a probe runs a
	// product's own status command and the registry is read on every call.
	products          func(context.Context) []providerFile
	productsMu        sync.Mutex
	productRefresh    surveyTurn
	productSurveyAge  time.Duration // a test's shorter survey bound; zero is productDeclarationAge
	productGeneration uint64
	productReadAt     time.Time // populated by the default reader during productRefresh
	productAt         time.Time
	productHas        bool
	product           []providerFile
	report            func(error)
	// unbuilt holds the host declarations whose kind the router builds no
	// host for, each logged once per runtime start.
	unbuilt sync.Map
	// outdatedOurs holds, per too-old declaration and its declaring
	// program image, whether that program is proven OpenAbstractions' own;
	// its trust is read once per declaration and image, and a build of the
	// hosts only reads the image's size and modification time.
	outdatedOurs sync.Map
	// programContents holds a package program's sha256 by its file
	// identity, size and modification time (packageProgramContent).
	programContents sync.Map
	// packageNames is the package program each declaration name last
	// resolved to alone (packageNameHolders); guarded by packageNamesMu.
	packageNamesMu sync.Mutex
	packageNames   map[string]string
	// outdatedTrust is the trust check of a declaring program's image;
	// programImageTrust when nil.
	outdatedTrust func(context.Context, string) error
	// crashRecord writes a provider's crash under its program (LOG-S18);
	// nil writes none. Guarded by mu.
	crashRecord func(program string, crash logservice.ObservedCrash)
	// outputRecord admits a launched provider's output lines as records of
	// its program (providerOutputRecorder); nil keeps only the last line.
	// Guarded by mu.
	outputRecord providerOutputLine
	principal    identity.User
	supervisors  map[string]*providerSupervisor
	retiring     map[string]*providerSupervisor
	// draining are retired supervisors whose child still serves calls
	// opened before its successor; each stops when its last call ends
	// (drainRetiring). drainStop ends their waits at Close. Guarded by mu.
	draining  map[*providerSupervisor]bool
	drainStop chan struct{}
	// awaitBindingRuns waits until no call selected from a binding is
	// running, or its context ends; nil stops a retired child at once.
	awaitBindingRuns func(context.Context, string) error
	// settlePackageImages keeps the permits of the unsigned package programs
	// an adoption or installation pass admitted (runtimeRights
	// settlePackageImages); nil settles none.
	settlePackageImages func(context.Context)
	// projected is closed and replaced when a projection of the
	// registrations has replaced the supervisors and told the watchers,
	// who rebuild the router hosts (projectionSettled). Guarded by mu.
	projected chan struct{}
	// packagePassDue counts the requests for an installation pass made when
	// a running unsigned package program's file was found replaced;
	// packagePassDone is the count the last finished pass had seen. A call
	// waits for the projection while due exceeds done. Guarded by mu.
	packagePassDue, packagePassDone uint64
	watchers                        []providerWatcher
	// acts gathers the watcher runs of the edits under way (beginNotifyAct).
	acts notifyActs
	// hostRefreshes counts the router host refreshes.
	hostRefreshes atomic.Int64
	// residencyChecking keeps one residency borrower-set check running at
	// a time (relaunchResidencyForBorrowers).
	residencyChecking atomic.Bool
	residencyPending  atomic.Bool
	serving           bool
	closed            bool
	closeDone         chan struct{}
	closeErr          error
	// changes is closed and replaced whenever a declaration or reading changes.
	changes chan struct{}
	// inventoryChanges publishes declaration and readiness changes, excluding
	// mediation-only and checked-host-only notices. It is guarded by mu.
	inventoryChanges chan struct{}
	// gate wakes registry observers on every notify (WATCH-W3).
	gate *watch.Gate
	// timing bounds supervision; tests shorten it.
	timing providerTiming
	// decide reports whether program holds a permit for action on resource;
	// nil permits nothing (provider_inventory.go).
	decide func(ctx context.Context, program, action, resource string) bool
	// remotesChanged is called after a remote declaration is added or removed,
	// outside p.mu, so the router reads the remote hosts again.
	remotesChanged      func() error
	pairedHostSource    func() ([]*router.Host, error)
	pairedReach         func(context.Context, *router.Host, bool) inference.PairedConsent
	checkedPairedHosts  func(context.Context) ([]*router.Host, error)
	pairedCandidates    func() []resolverhost.Candidate
	pairedRefresh       func() error
	pairedNameAdmission func(context.Context, string, bool) error
	mediationMu         sync.Mutex
	// mediated maps a supported declaration generation to its OA-owned endpoint.
	mediated map[string]mediatedProvider
	// childEnv names this runtime's services to the providers it starts
	// (providerEnvironment); guarded by mu.
	childEnv []string
	// programLogged is the last program presence logged per declaration
	// name (provider_program_missing.go).
	programLogged sync.Map
}

// setPairedHosts supplies the private paired view to the existing host
// aggregation. It never publishes a second router host list.
func (p *runtimeProviders) setPairedHosts(source func() ([]*router.Host, error)) {
	p.setPairedHostsWithContext(source, nil)
}

func (p *runtimeProviders) setPairedHostsWithContext(source func() ([]*router.Host, error), checked func(context.Context) ([]*router.Host, error)) {
	p.mu.Lock()
	p.pairedHostSource = source
	p.checkedPairedHosts = checked
	p.mu.Unlock()
}

// setPairedReach supplies the pairing owner's answer for running this
// computer's requests on a paired runtime.
func (p *runtimeProviders) setPairedReach(reach func(context.Context, *router.Host, bool) inference.PairedConsent) {
	p.mu.Lock()
	p.pairedReach = reach
	p.mu.Unlock()
}

// pairedReachFor is inference.Config.PairedReach. Without a pairing owner no
// paired runtime serves a request that lacks hosted-allowed@1.
func (p *runtimeProviders) pairedReachFor(ctx context.Context, host *router.Host, ask bool) inference.PairedConsent {
	if p == nil {
		return inference.PairedRefused
	}
	p.mu.Lock()
	reach := p.pairedReach
	p.mu.Unlock()
	if reach == nil {
		return inference.PairedRefused
	}
	return reach(ctx, host, ask)
}

type pairedReadOutcome uint8

const (
	pairedReadCurrent pairedReadOutcome = iota
	pairedReadRefused
	pairedReadUnreachable
	pairedReadStale
	pairedReadClash
	pairedReadUnavailable
)

const pairedNameClashReason = "paired_name_conflict"

type pairedNameClash struct{ name string }

func (e *pairedNameClash) Error() string {
	return "pairing: local configuration conflicts with " + e.name
}
func (e *pairedNameClash) Unwrap() error { return errPairingConflict }

// pairedReadError keeps the original cause recoverable. The native pairing
// facts classify state/trust; Router alone projects listing/network causes.
type pairedReadError struct {
	Outcome pairedReadOutcome
	Cause   router.AvailabilityCause
	Name    string
	err     error
}

func (e *pairedReadError) Error() string { return e.err.Error() }
func (e *pairedReadError) Unwrap() error { return e.err }

// readPairedHosts reads within the pairing read share of the first open
// provider edit (notifyActs.runningContext).
func (p *runtimeProviders) readPairedHosts() ([]*router.Host, *pairedReadError) {
	return p.readPairedHostsContext(p.acts.runningContext())
}

func (p *runtimeProviders) readPairedHostsContext(ctx context.Context) ([]*router.Host, *pairedReadError) {
	if p == nil {
		return nil, nil
	}
	p.mu.Lock()
	source, checked := p.pairedHostSource, p.checkedPairedHosts
	p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, &pairedReadError{Outcome: pairedReadUnavailable, err: err}
	}
	if source == nil {
		return nil, nil
	}
	var hosts []*router.Host
	var err error
	if checked != nil {
		hosts, err = checked(ctx)
	} else {
		hosts, err = source()
	}
	if err == nil {
		return hosts, nil
	}
	failure := &pairedReadError{Outcome: pairedReadUnavailable, Cause: router.ListingCause(err), err: err}
	var clash *pairedNameClash
	switch {
	case errors.Is(err, errPairingConflict):
		failure.Outcome = pairedReadClash
		if errors.As(err, &clash) {
			failure.Name = clash.name
		}
	case errors.Is(err, errPairingState), errors.Is(err, errPairingRevision):
		failure.Outcome = pairedReadStale
	case failure.Cause == router.AvailabilityTransportUnavailable:
		failure.Outcome = pairedReadUnreachable
	case errors.Is(err, remote.ErrTrust):
		failure.Outcome = pairedReadRefused
	case failure.Cause == router.AvailabilityRights || failure.Cause == router.AvailabilityCredential:
		failure.Outcome = pairedReadRefused
	}
	return nil, failure
}

func (p *runtimeProviders) pairedChanged() error {
	p.mu.Lock()
	refresh := p.remotesChanged
	pairedRefresh := p.pairedRefresh
	p.mu.Unlock()
	if pairedRefresh != nil {
		if err := pairedRefresh(); err != nil {
			return err
		}
	}
	if refresh != nil {
		if err := refresh(); err != nil {
			return err
		}
	}
	if pairedRefresh != nil {
		p.notify("pairing changed")
	}
	return nil
}

type mediatedProvider struct {
	Endpoint string
	Ready    bool
}

// openProviders reads the declarations of state. declared selects whether the
// products on this machine declare hosts of their own (INF-H1).
func openProviders(state string, declared bool, report func(error)) (*runtimeProviders, error) {
	return openProvidersWithEndpoint(state, declared, report, providerEndpointPath)
}

func openProvidersWithEndpoint(state string, declared bool, report func(error), endpointFor func(string) (string, error)) (*runtimeProviders, error) {
	return openProvidersWith(state, declared, report, endpointFor, false)
}

// openProvidersWith is openProvidersWithEndpoint for a runtime that serves
// engine packages by path when packagesByPath is set (--engine-check).
func openProvidersWith(state string, declared bool, report func(error), endpointFor func(string) (string, error), packagesByPath bool) (*runtimeProviders, error) {
	return openProvidersLimited(state, declared, report, endpointFor, packagesByPath, "")
}

// openProvidersLimited opens the providers of a runtime. A runtime on Mach
// services names its runtime-v1 endpoint as handoffRuntime: its children
// hand it their XPC endpoints, and it starts native providers on macOS.
func openProvidersLimited(state string, declared bool, report func(error), endpointFor func(string) (string, error), packagesByPath bool, handoffRuntime string) (*runtimeProviders, error) {
	nativeLimit := nativeProviderLimit
	if handoffRuntime != "" {
		nativeLimit = ""
	}
	principal, err := currentPrincipal()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Join(state, providersDir))
	if err != nil {
		return nil, err
	}
	p := &runtimeProviders{dir: dir, modelStore: packFolders(filepath.Dir(dir)).store, disabledPath: filepath.Join(state, oasetup.DisabledDeclarationsFile), removedPath: filepath.Join(state, modelHostRemovalsFile),
		report: report, principal: principal, endpointFor: endpointFor, packagesByPath: packagesByPath, nativeLimit: nativeLimit, handoffRuntime: handoffRuntime,
		supervisors: map[string]*providerSupervisor{}, timing: defaultProviderTiming, changes: make(chan struct{}), mediated: map[string]mediatedProvider{}}
	p.liveReadings = &liveReadings{path: filepath.Join(state, liveReadingsFile), report: report}
	p.storeLists = p.newProviderStoreLists(filepath.Dir(dir))
	if declared {
		p.products = func(ctx context.Context) []providerFile {
			files, observed := productHostFiles(ctx, report, p.routerHostSnapshot, p.ownWindow)
			p.productReadAt = observed
			return files
		}
	}
	// Engine check's own runtime serves the check's declaration alone: the
	// installation's providers would reach the person's model stores
	// (architect ruling 48a.1).
	if !packagesByPath {
		installation, err := installationDeclarationPath()
		if err != nil {
			report(fmt.Errorf("providers: the installation's declarations cannot be named: %w", err))
		}
		p.installation = installation
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return nil, err
	}
	files, _, err := p.read()
	if err != nil {
		return nil, err
	}
	for _, f := range servingView(files) {
		// A host declaration is no process: the router reads it and no
		// supervisor probes it.
		if f.Declaration.role() == wire.DeclarationRoleHost || f.Disabled {
			continue
		}
		p.supervisors[f.Declaration.Name] = newProviderSupervisor(p, f)
	}
	return p, nil
}

// productDeclarationAge is how long a product reading stays current. A
// reader surveys again once the reading is half that age.
const productDeclarationAge = 30 * time.Second

// setOwnWindows names the local addresses this runtime answers at itself,
// the router's self (Router.SetSelf). Nil names none.
func (p *runtimeProviders) setOwnWindows(self func(base string) bool) {
	if p == nil {
		return
	}
	if self == nil {
		p.ownWindows.Store(nil)
		return
	}
	p.ownWindows.Store(&self)
}

// ownWindow reports whether base is one of this runtime's own windows.
func (p *runtimeProviders) ownWindow(base string) bool {
	self := p.ownWindows.Load()
	return self != nil && (*self)(base)
}

// surveyTurn admits one product survey at a time. A reader waiting for its
// turn leaves when its own context ends. The zero value is ready.
type surveyTurn struct {
	once sync.Once
	held chan struct{}
}

func (s *surveyTurn) ready() chan struct{} {
	s.once.Do(func() { s.held = make(chan struct{}, 1) })
	return s.held
}

func (s *surveyTurn) take(ctx context.Context) bool {
	select {
	case s.ready() <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// tryTake takes the turn when no survey holds it.
func (s *surveyTurn) tryTake() bool {
	select {
	case s.ready() <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *surveyTurn) give() { <-s.ready() }

// productReadingAge reports whether the product reading is current, younger
// than productDeclarationAge, and whether it is fresh, younger than half that.
func (p *runtimeProviders) productReadingAge() (current, fresh bool) {
	p.productsMu.Lock()
	defer p.productsMu.Unlock()
	age := time.Since(p.productAt)
	current = p.productHas && age >= 0 && age < productDeclarationAge
	return current, current && age < productDeclarationAge/2
}

// productDeclarations is the host declarations the products on this machine
// make, re-probed when the last reading is older than productDeclarationAge.
func (p *runtimeProviders) productDeclarations() []providerFile {
	return p.productDeclarationsContext(context.Background())
}

func (p *runtimeProviders) productDeclarationsContext(ctx context.Context) []providerFile {
	if p.products == nil {
		return nil
	}
	if ctx.Err() != nil {
		return p.cachedProducts()
	}
	// A reading past half its age is surveyed again by the first reader
	// that finds no survey running; the others keep the current reading
	// meanwhile, so evidence a product keeps renewing never lapses. A
	// reader without a current reading waits for the running survey until
	// its own context ends, and then reads the cached reading.
	current, fresh := p.productReadingAge()
	switch {
	case fresh:
		return p.cachedProducts()
	case current:
		if !p.productRefresh.tryTake() {
			return p.cachedProducts()
		}
	case !p.productRefresh.take(ctx):
		return p.cachedProducts()
	}
	defer p.productRefresh.give()
	if ctx.Err() != nil {
		return p.cachedProducts()
	}
	p.productsMu.Lock()
	age := time.Since(p.productAt)
	if p.productHas && age >= 0 && age < productDeclarationAge && (!current || age < productDeclarationAge/2) {
		// A survey that ran while this reader waited left a reading it needs.
		out := slices.Clone(p.product)
		p.productsMu.Unlock()
		return out
	}
	generation := p.productGeneration
	p.productsMu.Unlock()
	finish := p.reserveStartupHostMutation()
	if finish == nil {
		return p.cachedProducts()
	}
	defer finish()
	p.productReadAt = time.Time{}
	// The survey ends at the caller's deadline or after the reading's age,
	// whichever comes first. A survey the caller's own end cut short is not
	// kept, and the products it had not heard from keep their last reading.
	// One that outlasted the reading's age is kept, as a complete one is, so a
	// product that never answers reads absent and holds up one survey in
	// that time.
	bound := p.productSurveyAge
	if bound <= 0 {
		bound = productDeclarationAge
	}
	survey, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	product := p.products(survey)
	p.productsMu.Lock()
	defer p.productsMu.Unlock()
	if ctx.Err() != nil {
		return slices.Clone(p.product)
	}
	if survey.Err() != nil {
		complain("providers: the product survey outlasted its reading's age; a product that had not answered reads absent until the next survey:", survey.Err())
	}
	if generation != p.productGeneration {
		return nil
	}
	if !slices.EqualFunc(p.product, product, func(a, b providerFile) bool {
		return a.bindingID() == b.bindingID() && a.Source == b.Source && a.Disabled == b.Disabled
	}) {
		p.recordDirectHostWrite(ctx)
	}
	p.product, p.productAt, p.productHas = product, time.Now(), true
	if !p.productReadAt.IsZero() && p.productReadAt.Before(p.productAt) {
		p.productAt = p.productReadAt
	}
	return slices.Clone(p.product)
}

// cachedProducts never waits for network discovery. Registry mutation callers
// refresh before taking p.mu and read only this snapshot while holding it.
func (p *runtimeProviders) cachedProducts() []providerFile {
	files, _ := p.cachedProductInputs()
	return files
}

func (p *runtimeProviders) cachedProductInputs() ([]providerFile, bool) {
	p.productsMu.Lock()
	defer p.productsMu.Unlock()
	if !p.productHas {
		return nil, p.products == nil
	}
	age := time.Since(p.productAt)
	return slices.Clone(p.product), p.products == nil || age >= 0 && age < productDeclarationAge
}

// forgetProducts drops the cached product reading, so the next read probes.
func (p *runtimeProviders) forgetProducts() {
	finish := p.reserveStartupHostMutation()
	if finish == nil {
		return
	}
	defer finish()
	p.productsMu.Lock()
	if p.productHas && len(p.product) != 0 {
		p.recordDirectHostWrite(context.Background())
	}
	p.productHas = false
	p.productGeneration++
	p.productsMu.Unlock()
}

func currentPrincipal() (identity.User, error) {
	if runtime.GOOS == "windows" {
		u, err := user.Current()
		if err != nil || u.Uid == "" {
			return identity.User{}, fmt.Errorf("providers: runtime account unavailable: %w", err)
		}
		return identity.User{Kind: "windows", SID: u.Uid}, nil
	}
	return identity.User{Kind: "posix", UID: os.Getuid()}, nil
}

// readDeclarationDir returns the valid version 2 declarations of one
// directory in file-name order, writing each file's name and bytes into
// digest when it is given. An invalid file is reported and left out. installed
// selects the installation's rule for the program field: a bare file name
// resolves against the tools directory beside dir (provider_installation.go
// resolveBundledProgram) before the usual shape validation runs; an
// operator's own directory (installed false) keeps the absolute-path rule.
func (p *runtimeProviders) readDeclarationDir(dir string, digest io.Writer, installed bool) ([]providerFile, error) {
	return p.readDeclarationDirObserved(dir, digest, installed, nil)
}

// providerReadEvidence marks a partial view without changing what the
// Registry can still list from independently readable declarations.
type providerReadEvidence struct {
	stamp             *hostSourceStamp
	incomplete        bool
	lowerIncomplete   bool
	lowerDeclarations []providerFile
	inventoryRegistry <-chan struct{}
	damagedHosts      map[string]bool
	damaged           bool
	// setAside is true while a Registry item is set aside: the reads serve,
	// and no Allow is adopted, deleted or moved.
	setAside bool
}

func (e *providerReadEvidence) markIncomplete() {
	if e != nil {
		e.incomplete = true
	}
}

// A broken declaration still owns its place in the source order.
// Apply this to migration inputs and to the final registry projection.
func (e *providerReadEvidence) visible(files []providerFile) []providerFile {
	return slices.DeleteFunc(files, func(f providerFile) bool {
		return e.damagedHosts[f.Declaration.Name] && (f.Source == declarationSourceProduct || f.Source == declarationSourceInstallation)
	})
}

// Both declaration directories report damage. A broken operator file
// also masks the product and installation layers beneath it.
func (p *runtimeProviders) damagedDeclaration(evidence *providerReadEvidence, file, reason string, installed bool) {
	if evidence != nil {
		evidence.damaged = true
		if name, ok := strings.CutSuffix(file, ".json"); ok && inferenceHostName.MatchString(name) {
			if evidence.damagedHosts == nil {
				evidence.damagedHosts = map[string]bool{}
			}
			evidence.damagedHosts[name] = evidence.damagedHosts[name] || !installed
		}
	}
	err := fmt.Errorf("providers: damaged declaration %s left out: %s", file, reason)
	if p.report != nil {
		p.report(err)
		return
	}
	runtimeWarning(err.Error())
}

func (p *runtimeProviders) readDeclarationDirObserved(dir string, digest io.Writer, installed bool, evidence *providerReadEvidence) ([]providerFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Only an absent declaration directory is an empty registry. A
		// vanished child file or a path replaced by a file is a read failure.
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Lstat(dir); errors.Is(statErr, os.ErrNotExist) {
				return nil, nil
			}
		}
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var files []providerFile
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		// A reset whose first target was a provider leaves its restore journal
		// beside the backup. This reserved name cannot name a valid provider.
		// Installation declarations never contain account reset journals.
		name, reset, journal := strings.Cut(e.Name(), ".json.oa-reset-")
		if !installed && journal && providerName.MatchString(name) &&
			strings.HasSuffix(reset, ".manifest.json") && len(reset) > len(".manifest.json") {
			continue
		}
		if e.IsDir() {
			p.damagedDeclaration(evidence, e.Name(), "is a directory", installed)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if digest != nil {
			//unchecked: hash.Hash.Write never returns an error
			fmt.Fprintf(digest, "%s\x00%d\x00", e.Name(), len(raw))
			//unchecked: hash.Hash.Write never returns an error
			digest.Write(raw)
		}
		var f providerFile
		parseErr := json.Unmarshal(raw, &f)
		if parseErr != nil || f.Version != providerFileVersion {
			if len(raw) <= maxRegistrationSpecBytes {
				if spec, err := registration.DecodeRegistrationSpec(raw); err == nil && len(spec.Providers) > 0 && len(spec.Servers)+len(spec.Remotes)+len(spec.Applications) == 0 && spec.Providers[0].Name+".json" == e.Name() {
					if installed {
						resolved, _, resolveErr := resolveBundledProgram(dir, providerDeclaration{Program: spec.Program, Transport: transportNative})
						if resolveErr != nil {
							if evidence != nil {
								evidence.lowerIncomplete = true
							}
							if !errors.Is(resolveErr, os.ErrNotExist) {
								evidence.markIncomplete()
							}
							p.report(resolveErr)
							continue
						}
						spec.Program = resolved
					}
					if reason := registrationSpecValid(*spec); reason != "" {
						p.damagedDeclaration(evidence, e.Name(), "invalid "+reason, installed)
						continue
					}
					// registrationSpecValid has checked every facet.
					for _, facet := range spec.Providers {
						projection := providerFacetCompatibility(spec.Program, facet)
						projection.Generation = applicationV3Hash(raw)
						projection.observed = slices.Clone(raw)
						files = append(files, projection)
					}
					continue
				}
			}
			reason := fmt.Sprintf("version %d is not %d", f.Version, providerFileVersion)
			if parseErr != nil {
				reason = parseErr.Error()
			}
			p.damagedDeclaration(evidence, e.Name(), reason, installed)
			continue
		}
		if installed {
			if resolved, bundled, err := resolveBundledProgram(dir, f.Declaration); err != nil {
				if evidence != nil {
					evidence.lowerIncomplete = true
				}
				if !errors.Is(err, os.ErrNotExist) {
					evidence.markIncomplete()
				}
				p.report(fmt.Errorf("providers: %s: invalid program: %w", e.Name(), err))
				continue
			} else if bundled {
				f.ShippedProgram, f.Declaration.Program = f.Declaration.Program, resolved
			}
		}
		if field := validProviderDeclaration(f.Declaration); field != "" || f.Declaration.Name+".json" != e.Name() {
			reason := "invalid " + field
			if field == "" {
				reason = "declared name " + f.Declaration.Name + " does not match file name"
			}
			p.damagedDeclaration(evidence, e.Name(), reason, installed)
			continue
		}
		f.observed = raw
		files = append(files, f)
	}
	return files, nil
}

// read returns the effective declarations in name order and their revision,
// the digest of every operator and installation declaration file's name and
// bytes and of the disabled names. An operator's declaration shadows a
// product's, which shadows the installation's; a disabled name leaves the
// declaration listed and inert.
func (p *runtimeProviders) read() ([]providerFile, string, error) {
	return p.readContext(context.Background())
}

func (p *runtimeProviders) readContext(ctx context.Context) ([]providerFile, string, error) {
	p.productDeclarationsContext(ctx)
	return p.readCachedContext(ctx)
}

func (p *runtimeProviders) readCached() ([]providerFile, string, error) {
	return p.readCachedContext(context.Background())
}

func (p *runtimeProviders) readCachedContext(ctx context.Context) ([]providerFile, string, error) {
	return p.readCachedObservedContext(ctx, nil)
}

func (p *runtimeProviders) readCachedObservedContext(ctx context.Context, evidence *providerReadEvidence) ([]providerFile, string, error) {
	files, revision, _, err := p.readWithDisabledObservedContext(ctx, true, evidence, false)
	if err != nil {
		evidence.markIncomplete()
	}
	if err != nil || evidence != nil && evidence.incomplete {
		p.failedHostRead(err)
	}
	return files, revision, err
}

func (p *runtimeProviders) readWithDisabled(products bool) ([]providerFile, string, []byte, error) {
	return p.readWithDisabledObserved(products, nil)
}

func (p *runtimeProviders) readWithDisabledObserved(products bool, evidence *providerReadEvidence) ([]providerFile, string, []byte, error) {
	return p.readWithDisabledObservedContext(context.Background(), products, evidence, evidence != nil)
}

// providerRegistrationReadBudget bounds a Provider observation of its local Registry.
const providerRegistrationReadBudget = 5 * time.Second

// readWithDisabledObservedContext reads the canonical Registry projection.
// Fresh holds are selected separately from the evidence collected for the caller.
func (p *runtimeProviders) readWithDisabledObservedContext(ctx context.Context, products bool, evidence *providerReadEvidence, freshHolds bool) ([]providerFile, string, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", nil, err
	}
	directory := p.hostDirectory()
	if evidence != nil && evidence.stamp != nil {
		return p.readStampedDeclarations(ctx, directory, products, evidence, freshHolds)
	}
	return p.readDirectoryDeclarations(ctx, directory, products, evidence, freshHolds)
}

func (p *runtimeProviders) hostDirectory() *applicationDirectory {
	if p.registrationDirectory == nil {
		return nil
	}
	return p.registrationDirectory()
}

func (p *runtimeProviders) readDirectoryDeclarations(ctx context.Context, directory *applicationDirectory, products bool, evidence *providerReadEvidence, freshHolds bool) ([]providerFile, string, []byte, error) {
	var projection providerRegistryProjection
	if directory != nil {
		var err error
		projection.canonical, projection.removals, projection.revision, projection.holds, err = directory.programProviderSnapshotWithHolds(ctx, freshHolds)
		if err == nil {
			projection.applicationHosts = directory.localEngineHosts.files()
		}
		if err != nil {
			return nil, "", nil, err
		}
	}
	return p.readProjectedDeclarations(ctx, products, evidence, projection)
}

type providerRegistryProjection struct {
	canonical, applicationHosts []providerFile
	removals                    []registration.RemovalReceipt
	revision                    string
	holds                       registryHolds
}

func (p *runtimeProviders) readProjectedDeclarations(ctx context.Context, products bool, evidence *providerReadEvidence, projection providerRegistryProjection) ([]providerFile, string, []byte, error) {
	if evidence == nil {
		evidence = &providerReadEvidence{}
	}
	if projection.holds.setAside {
		evidence.setAside = true
	}
	if projection.holds.incomplete {
		complain("providers: registry read incomplete: a set-aside Registry item could not be read, so what it holds is unknown")
		evidence.markIncomplete()
	}
	files, revision, raw, err := p.readInputsWithDisabledObserved(products, evidence, projection.removals...)
	if err != nil {
		return nil, "", nil, err
	}
	files = evidence.visible(shadow(p.withCurrentProductObservations(projection.canonical), files))
	holdSetAsideDeclarations(files, projection.canonical, projection.holds)
	var applicationBindings []string
	for _, host := range projection.applicationHosts {
		i := slices.IndexFunc(files, func(f providerFile) bool { return f.Declaration.Name == host.Declaration.Name })
		if i < 0 {
			files = append(files, host)
		} else if files[i].Declaration.host() {
			host.Disabled = files[i].Disabled
			files[i] = host
		} else {
			continue
		}
		applicationBindings = append(applicationBindings, host.bindingID())
	}
	// The same observed disabled-name bytes govern lower sources after canonical
	// projection too. Canonical compatibility records supply no second name mask.
	var disabled []string
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &disabled); err != nil {
			return nil, "", nil, err
		}
	}
	var heldOff, heldByRecord []string
	for i := range files {
		if files[i].RegistrationKey == "" && p.awaitsApproval(files[i]) {
			// A Catalog row can describe intent while discovery owns
			// registration. No raw provider settings enter the serving view.
			files[i] = pendingInstallationProvider(files[i])
		}
		masked := evidence.offListHoldsProvider(ctx, files[i], slices.Contains(disabled, files[i].Declaration.Name))
		if masked {
			files[i].Disabled = true
			files[i].offListHeld = true
			files[i].serving = nil
			files[i].listProgramChanged = false
			files[i].disabledWhy = ""
			heldOff = append(heldOff, files[i].Declaration.Name)
		} else if files[i].disabledWhy == registrationDisabledReason {
			heldByRecord = append(heldByRecord, files[i].Declaration.Name)
		}
	}
	p.noteHeldOff(heldOff)
	p.noteRegistrationsDisabled(heldByRecord)
	if projection.revision != "" || len(applicationBindings) > 0 {
		slices.Sort(applicationBindings)
		digest := sha256.Sum256([]byte(strings.Join(append([]string{revision, projection.revision}, applicationBindings...), "\x00")))
		revision = "providers-v2:" + hex.EncodeToString(digest[:12])
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Declaration.Name < files[j].Declaration.Name })
	return files, revision, raw, nil
}

// hostDeclarationReads counts reads of the declaration folders.
var hostDeclarationReads atomic.Int64

func (p *runtimeProviders) readInputsWithDisabled(products bool, removals ...registration.RemovalReceipt) ([]providerFile, string, []byte, error) {
	return p.readInputsWithDisabledObserved(products, nil, removals...)
}

func (p *runtimeProviders) readInputsWithDisabledObserved(products bool, evidence *providerReadEvidence, removals ...registration.RemovalReceipt) ([]providerFile, string, []byte, error) {
	if evidence == nil {
		evidence = &providerReadEvidence{}
	}
	hostDeclarationReads.Add(1)
	digest := sha256.New()
	operator, err := p.readDeclarationDirObserved(p.dir, digest, false, evidence)
	if err != nil {
		return nil, "", nil, err
	}
	for i := range operator {
		operator[i].Source = declarationSourceOperator
	}
	// Remove old operator bytes before precedence so independently owned lower
	// declarations remain visible. Adoption consumes this same filtered input.
	for _, removal := range removals {
		if removal.Facet.Kind == registration.FacetKindHost || removal.Facet.Kind == registration.FacetKindProvider {
			operator = slices.DeleteFunc(operator, func(f providerFile) bool {
				return f.Source == declarationSourceOperator && f.Declaration.Name == removal.Facet.Name
			})
		}
	}
	var product []providerFile
	productComplete := p.products == nil
	if products {
		product, productComplete = p.cachedProductInputs()
	}
	// Separate the declaration sources and hash installation bytes before
	// shadowing, so an upgrade invalidates edits based on an older reading.
	//unchecked: hash.Hash.Write never returns an error
	digest.Write([]byte("\x00" + declarationSourceInstallation + "\x00"))
	installed, err := p.readInstalledDeclarationsObserved(digest, evidence)
	if err != nil {
		return nil, "", nil, err
	}
	if evidence != nil {
		evidence.lowerDeclarations = append(slices.Clone(installed), product...)
		evidence.lowerIncomplete = evidence.lowerIncomplete || !productComplete
	}
	disabled, raw, err := p.disabledDeclarations()
	if err != nil {
		return nil, "", nil, err
	}
	//unchecked: hash.Hash.Write never returns an error
	digest.Write(raw)
	files := evidence.visible(shadow(shadow(operator, product), installed))
	for i := range files {
		if files[i].Source != declarationSourceOperator && disabled[files[i].Declaration.Name] {
			files[i].Disabled = true
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Declaration.Name < files[j].Declaration.Name })
	return files, "providers-v2:" + hex.EncodeToString(digest.Sum(nil)[:12]), raw, nil
}

// Candidates offers only capability profiles the runtime can mediate. Each
// profile a native declaration serves resolves its contract (chat@1, embed@1,
// transcription@1, speech@1, image@1, live@1) to this runtime's mediated
// inference endpoint, which serves every one of them. Arbitrary declared
// contracts remain visible through registry@1 and expose no raw provider
// endpoint to applications. The Facade reads prepared image and readiness
// observations here while its Watch callback owns catalogue publication.
func (p *runtimeProviders) Candidates() []resolverhost.Candidate {
	var out []resolverhost.Candidate
	p.mu.Lock()
	pairedCandidates := p.pairedCandidates
	p.mu.Unlock()
	hosts, pairedErr := p.readPairedHosts()
	if pairedErr != nil && p.report != nil {
		p.report(pairedErr)
	}
	if pairedErr == nil && pairedCandidates != nil {
		out = append(out, pairedCandidates()...)
	}
	if pairedErr == nil {
		for _, host := range hosts {
			endpoint, ok := p.mediatedEndpoint(host.BindingID)
			if !ok {
				continue
			}
			for _, contract := range []string{inference.Contract, inference.EmbedContract} {
				out = append(out, resolverhost.Candidate{Machine: host.Name, Ready: endpoint.Ready, Reference: wire.ServiceReference{
					Provider: host.Name, Capability: "abstraction.inference", Contract: contract, Scope: wire.ScopeRemote,
					Transport: resolution.LocalTransport, Endpoint: endpoint.Endpoint, Guarantees: []string{string(iwire.RequestGuaranteeHostedAllowed)}}})
			}
		}
	}
	for _, s := range p.servingSupervisors() {
		d := s.file.Declaration
		if d.remote() || len(d.Models) == 0 && !d.liveModels() || len(d.mediatedInferenceProfiles()) == 0 || s.programUnavailable() {
			continue
		}
		mediation, ok := p.mediatedEndpoint(s.file.bindingID())
		if !ok {
			continue
		}
		ready := mediation.Ready && s.state().Readiness == wire.DeclarationReadinessReady
		activate := s.activate
		if d.Activation == wire.ActivationOnDemand.String() {
			// The OA mediator can answer before its downstream provider starts.
			// Inference admission activates that provider after request preflight.
			ready, activate = mediation.Ready, nil
		}
		guarantees := nonNil(d.Guarantees)
		if !slices.Contains(guarantees, inference.GuaranteeLocalOnly) {
			guarantees = append(guarantees, inference.GuaranteeLocalOnly)
		}
		for _, profile := range d.mediatedInferenceProfiles() {
			if jobOnlyProfiles[profile] {
				continue
			}
			contract := profileContracts[profile]
			out = append(out, resolverhost.Candidate{Ready: ready, Activate: activate, Reference: wire.ServiceReference{
				Provider: d.Name, Capability: "abstraction.inference", Contract: contract, Scope: wire.ScopeLocal, Transport: resolution.LocalTransport,
				Endpoint: mediation.Endpoint, Guarantees: guarantees}})
		}
	}
	return out
}

func (p *runtimeProviders) mediatedEndpoint(bindingID string) (mediatedProvider, bool) {
	p.mediationMu.Lock()
	defer p.mediationMu.Unlock()
	endpoint, ok := p.mediated[bindingID]
	return endpoint, ok
}

func (p *runtimeProviders) setMediated(endpoints map[string]mediatedProvider) {
	p.mediationMu.Lock()
	p.mediated = endpoints
	p.mediationMu.Unlock()
}

func (p *runtimeProviders) setMediatedReady(bindingID, endpoint string, ready bool, attempt context.Context) error {
	p.mediationMu.Lock()
	defer p.mediationMu.Unlock()
	if attempt != nil {
		if err := attempt.Err(); err != nil {
			return err
		}
		// The timer callback may still be queued. Check the deadline at the
		// publication boundary after acquiring the catalogue's lock.
		if deadline, ok := attempt.Deadline(); ok && !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
	}
	if current, exists := p.mediated[bindingID]; exists && current.Endpoint == endpoint {
		current.Ready = ready
		p.mediated[bindingID] = current
	}
	return nil
}

// nativeInferenceHosts builds the supported local chat mediation profile from
// ready declarations, plus an on-demand declaration still starting its first
// launch: the router then has a host to pick, and the provider's Admit hook
// (FAC-R8) waits for its readiness rather than never routing there at all.
// Models is its explicit trusted allowlist; the provider name remains the
// router host and provenance identity.
func (p *runtimeProviders) nativeInferenceHosts() []*router.Host {
	return p.nativeInferenceHostsObserved(context.Background(), nil)
}

func (p *runtimeProviders) nativeInferenceHostsObserved(ctx context.Context, evidence *providerReadEvidence) []*router.Host {
	var out []*router.Host
	rank := map[*router.Host]int{}
	another := map[*router.Host]bool{}
	survey := startupHostSurveyFrom(ctx)
	managed := map[string]bool{}
	defer func() { p.publishManagedBindings(managed, ctx.Err() == nil) }()
	for _, s := range p.sortedSupervisors(ctx, false) {
		if ctx.Err() != nil {
			break
		}
		d := s.file.Declaration
		models := d.Models
		onDemand := d.Activation == wire.ActivationOnDemand.String()
		profiles := d.mediatedInferenceProfiles()
		if !s.mediatesInference() {
			continue
		}
		// A declaration this pass does not build a host for keeps its
		// standing, so a router host an earlier pass built still answers
		// without the providers lock.
		managed[s.file.bindingID()] = p.managedFile(s.file)
		if s.endpointErr != nil {
			evidence.markIncomplete()
		}
		switch s.routedHost() {
		case routedMissing:
			if h := p.programMissingHost(s); h != nil {
				rank[h] = p.pictureBuildRank(s.file)
				out = append(out, h)
			}
			continue
		case routedNone:
			continue
		}
		var surveyOptions []router.NativeOption
		if onDemand {
			surveyOptions = append(surveyOptions, router.WithSurveyReady(s.ready))
		}
		if d.liveModels() {
			surveyOptions = append(surveyOptions, router.WithLiveModels(readLiveModels))
			if onDemand {
				surveyOptions = append(surveyOptions, p.lastReadingOption(s), router.WithSurveyReady(s.surveyReadyReading))
			}
		}
		h, err := router.NewNative(d.Name, s.endpoint, listen.ServerExpectation{Principal: p.principal, Program: d.Program}, models, profiles, surveyOptions...)
		if err != nil {
			evidence.markIncomplete()
			p.report(fmt.Errorf("providers: %s mediation: %w", d.Name, err))
			continue
		}
		h.BindingID, h.DeclaredBy = s.file.bindingID(), s.file.DeclaredBy
		// A provider stopped after failed starts lists its models as not
		// servable and takes no route (providerStartFailure).
		h.Unavailable = s.startFailure
		h.ListPending = s.listPending
		if s.file.RegistrationKey != "" && windowsLocalProviderProgram(d) {
			h.CurrentUnavailable = s.checkRouteImage
			if survey != nil {
				h.CurrentUnavailable = func(call context.Context) string {
					call, release := survey.bind(call)
					defer release()
					return s.checkRouteImage(call)
				}
			}
		}
		h.SupportedExtensions = selectedProviderExtensions(d.SupportedExtensions)
		setProviderEngineGuide(h, s.file)
		if d.Name == modelHostName {
			_, hosted := readServeArguments(d.Arguments)
			projectHostedObjects(h, hosted, models, profiles, engineSource(s.file.bindingID()))
			h.OutputLimits = modelHostOutputLimits(d.Program, models, profiles)
		}
		if id, ok := p.offerPackage(ctx, s.file); ok && p.pictureStoreRead.Load() {
			projectOfferRecipes(h, id, models, profiles)
		}
		// Each engine shows the binding its provider's last description
		// states; supervision refreshes that description and notifies.
		setDescribedEngineBindings(h, s.state().Described)
		if d.Name == modelHostName && p.conversationContext != nil {
			_, hosted := readServeArguments(d.Arguments)
			h.ReportContexts(hostedContexts(hosted, codeCatalogue(ctx, p), chatCatalogue(ctx, p), p.conversationContext))
		}
		// A provider that declares preload@1 beside chat@1 evaluates a chat
		// prefix ahead of the request (inference INF-PL2).
		h.Preloads = slices.Contains(d.Contracts, inference.PreloadContract) && slices.Contains(profiles, router.ProfileChat)
		// The provider's own description says whether it reads stored chat
		// text; the runtime still admits each read on its own.
		h.StoredText = s.storedText
		rank[h] = p.pictureBuildRank(s.file)
		if !p.pictureHostChosen(s.file) {
			another[h] = true
		}
		out = append(out, h)
	}
	// The router asks hosts that would load a model in this order (router
	// candidates); a host already holding it still comes first. At one build
	// rank, a host OpenAbstractions installed comes before another maker's
	// package.
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i]] != rank[out[j]] {
			return rank[out[i]] < rank[out[j]]
		}
		if another[out[i]] != another[out[j]] {
			return another[out[j]]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// routedHostKind is the router host the native host build makes for a
// supervisor.
type routedHostKind int

const (
	// routedNone builds no host: the declaration mediates no inference, or
	// its program waits for a check, or it is neither ready nor on demand.
	routedNone routedHostKind = iota
	// routedMissing builds the host of a missing program (programMissingHost).
	routedMissing
	// routedServing builds the serving host.
	routedServing
)

// mediatesInference reports whether s's declaration is a local one that
// serves models for an inference profile.
func (s *providerSupervisor) mediatesInference() bool {
	d := s.file.Declaration
	return !d.remote() && len(d.mediatedInferenceProfiles()) != 0 && (len(d.Models) != 0 || d.liveModels())
}

// routedHost is the router host the native host build makes for s now.
// The build and the wait for a host on its way (routerHostBehind) read
// this one answer.
func (s *providerSupervisor) routedHost() routedHostKind {
	if !s.mediatesInference() {
		return routedNone
	}
	switch s.imageBlockReason() {
	case "":
	case programMissingReason:
		return routedMissing
	default:
		return routedNone
	}
	if s.state().Readiness != wire.DeclarationReadinessReady && s.file.Declaration.Activation != wire.ActivationOnDemand.String() {
		return routedNone
	}
	return routedServing
}

// shippedProvider reports a declaration's product standing, the one reading
// serve's picture rank, the Panel's titles and the ASK-R6 tier take from
// DeclarationState.standing (A-SEC6, architect ruling 2026-11-22 (1) and its
// declarer amendment, FAC-R9). Its program has product standing
// (shippedProgram: product.Shipped, and a name the component table lists for
// that program), and one of these holds:
//   - the installation placed it, or a product record supplied it;
//   - it repeats an installation declaration exactly (program, arguments,
//     endpoint, transport, resources), since arguments choose what a shipped
//     program loads and runs;
//   - its recorded declarer resolves by identity to an OA component the table
//     lists as a declarer of that name (declarerComponent);
//   - it is one of Setup's inventoryd stores (product.SetupInventoryProvider).
func (p *runtimeProviders) shippedProvider(f providerFile) bool {
	d := f.Declaration
	if f.unbound != "" || !p.shippedProgram(f) {
		return false
	}
	switch {
	case f.Source == declarationSourceInstallation || f.Source == declarationSourceProduct:
		return true
	case product.SetupInventoryProvider(d.Program, d.Name):
		return true
	case standingListsDeclarer(d.Program, d.Name, p.declarerComponent(f)), p.packageDeclarer(f):
		return true
	}
	return slices.ContainsFunc(p.installedDeclarations(nil), func(shipped providerFile) bool {
		s := shipped.Declaration
		return s.Name == d.Name && identity.SameSubjectProgram(s.Program, d.Program) && slices.Equal(s.Arguments, d.Arguments) &&
			s.Endpoint == d.Endpoint && s.Transport == d.Transport && slices.Equal(s.Resources, d.Resources)
	})
}

// installedWithStanding reports that an installation declaration with
// product standing names program under a name the component table lists for
// it. A changed image of such a program rebinds by folder and signer
// (RULING-2026-12-06-engine-image-continuity, condition 2).
func (p *runtimeProviders) installedWithStanding(program string) bool {
	return program != "" && slices.ContainsFunc(p.installedDeclarations(nil), func(f providerFile) bool {
		return identity.SameSubjectProgram(f.Declaration.Program, program) && p.shippedProvider(f)
	})
}

// declarerComponent is the component id of the program the runtime recorded
// as an operator declaration's declarer: declared_by, the bound caller's
// proven program, written when the runtime accepted the declaration and
// replaced by each new declaration of the name (FAC-R1). It is resolved by
// identity (product.DeclarerComponent) and never read from the caller. A
// declaration with no program path as its declarer, and an installation's or
// a product record's (whose declared_by is a word), resolves to none. A
// supervisor started by an add holds the file before a read assigns its
// source, so an empty source reads as an operator's.
func (p *runtimeProviders) declarerComponent(f providerFile) string {
	if f.Source == declarationSourceInstallation || f.Source == declarationSourceProduct || !filepath.IsAbs(f.DeclaredBy) {
		return ""
	}
	protected, signed := p.standingFolders()
	component := product.DeclarerComponent(f.DeclaredBy, protected, signed, standingSameSigner, standingOriginalName)
	if (component == "oa:panel" || component == "oa:presenter") && (p.admittedOperator == nil || !p.admittedOperator(component, f.DeclaredBy)) {
		// Only the image this runtime admits as the Panel or the Presenter
		// declares as that component: another OA-signed copy of it in a
		// user-writable folder, or a renamed original, does not
		// (RULING-2026-12-06-presenter-declarer item 2).
		return ""
	}
	return component
}

// standingFolders are product standing's folders: the per-machine install
// folder by path; the installation's tools folder, the per-user install
// folder and the runtime's own folder by signer.
func (p *runtimeProviders) standingFolders() (protected, signed []string) {
	tools := ""
	if p.installation != "" {
		tools = filepath.Dir(p.installation)
	}
	signed = []string{tools, standingUserInstallFolder()}
	if exe, err := os.Executable(); err == nil {
		signed = append(signed, filepath.Dir(exe))
	}
	return standingInstallFolders(), signed
}

// shippedProgram reports that a declaration names a program OpenAbstractions
// shipped under a name that program ships (product.ShippedProgram),
// whatever its arguments. It vouches for the program file alone;
// shippedProvider is the declaration's standing.
func (p *runtimeProviders) shippedProgram(f providerFile) bool {
	protected, signed := p.standingFolders()
	d := f.Declaration
	return standingShipsProvider(d.Program, d.Name) && product.Shipped(d.Program, protected, signed, standingSameSigner) || p.packageStanding(d.Program, d.Name)
}

// standing is shippedProvider as ProviderStanding carries it.
func (p *runtimeProviders) standing(f providerFile) wire.ProductStanding {
	if p.shippedProvider(f) {
		return wire.ProductStandingProduct
	}
	return wire.ProductStandingThirdParty
}

// managedHost reports whether h is a provider OpenAbstractions runs: its
// declaration, found by binding, is no observed product server and has
// product standing (shippedProvider). ASK-R6 reads it for the routine tier.
// A native host answers from managedBindings alone and takes no lock; any
// other host is looked up among the supervisors.
func (p *runtimeProviders) managedHost(h *router.Host) bool {
	if p == nil || h == nil || h.BindingID == "" {
		return false
	}
	if bindings := p.managedBindings.Load(); bindings != nil {
		if managed, ok := (*bindings)[h.BindingID]; ok {
			return managed
		}
	}
	if h.Wire == router.WireNative {
		// A native host's standing is published; reading the supervisors
		// would take the providers lock, which a manifest check made while
		// the providers read registrations already holds.
		return false
	}
	for _, s := range p.sorted() {
		if s.file.bindingID() == h.BindingID {
			return p.managedFile(s.file)
		}
	}
	return false
}

// publishManagedBindings makes managed the bindings managedHost answers
// from. A complete pass replaces the earlier map; a pass its context cut
// short adds its entries to the earlier map.
func (p *runtimeProviders) publishManagedBindings(managed map[string]bool, complete bool) {
	for {
		old := p.managedBindings.Load()
		next := managed
		if !complete && old != nil {
			next = make(map[string]bool, len(*old)+len(managed))
			maps.Copy(next, *old)
			maps.Copy(next, managed)
		}
		if p.managedBindings.CompareAndSwap(old, &next) {
			return
		}
	}
}

// managedFile is managedHost's standing of one declaration.
func (p *runtimeProviders) managedFile(f providerFile) bool {
	return f.Source != declarationSourceProduct && p.shippedProvider(f)
}

// standingInstallFolders, standingUserInstallFolder and standingSameSigner
// are product standing's inputs; a test replaces them.
var (
	standingInstallFolders    = product.InstallFolders
	standingUserInstallFolder = product.UserInstallFolder
	standingSameSigner        = product.SameSigner
	standingSameSignerHeld    = product.SameSignerHeld
	standingOriginalName      = product.VerifiedOriginalName
	// standingShipsProvider and standingListsDeclarer read the component
	// table; a test replaces them with a table without some rows.
	standingShipsProvider = product.ShipsProvider
	standingListsDeclarer = product.ListsDeclarer
)

// remoteHosts is a router host for each remote declaration whose trust files
// load; one that does not is reported and left out.
func (p *runtimeProviders) remoteHosts() []*router.Host {
	return p.remoteHostsObserved(context.Background(), nil)
}

func (p *runtimeProviders) remoteHostsObserved(ctx context.Context, evidence *providerReadEvidence) []*router.Host {
	var out []*router.Host
	for _, s := range p.sortedSupervisors(ctx, false) {
		if ctx.Err() != nil {
			break
		}
		d := s.file.Declaration
		if !d.remote() {
			continue
		}
		h, err := remoteRouterHost(d, p.remoteAdmit(s.file))
		if err != nil {
			p.report(err)
			continue
		}
		h.DeclaredBy, h.Profiles = s.file.DeclaredBy, d.resources("profile")
		h.BindingID = s.file.bindingID()
		h.SupportedExtensions = selectedProviderExtensions(d.SupportedExtensions)
		out = append(out, h)
	}
	return out
}

func (p *runtimeProviders) sorted() []*providerSupervisor {
	return p.sortedSupervisors(context.Background(), true)
}

// Registration and review can observe staged successors. Serving waits for
// the previous owner's confirmed retirement.
func (p *runtimeProviders) servingSupervisors() []*providerSupervisor {
	return p.sortedSupervisors(context.Background(), false)
}

func (p *runtimeProviders) sortedSupervisors(ctx context.Context, includeStaged bool) []*providerSupervisor {
	return p.sortedSupervisorsObserved(ctx, includeStaged, nil)
}

func (p *runtimeProviders) sortedSupervisorsObserved(ctx context.Context, includeStaged bool, evidence *providerReadEvidence) []*providerSupervisor {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	out := make([]*providerSupervisor, 0, len(p.supervisors))
	bindings, scoped := p.registrationBindingsObservedLocked(ctx, evidence)
	for name, s := range p.supervisors {
		if !includeStaged && p.retiring[name] != nil || scoped && bindings[name] != s.file.bindingID() {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].file.Declaration.Name < out[j].file.Declaration.Name })
	return out
}

type providerWatcher struct {
	changed          func(context.Context)
	checkedChanged   func(context.Context, string)
	declarationsOnly bool
	checkedHosts     bool
	// refreshHosts is the router host refresh; it answers with its error.
	refreshHosts func(context.Context, string) error
}

func (p *runtimeProviders) Watch(changed func()) {
	p.watch(providerWatcher{changed: func(context.Context) { changed() }})
}

func (p *runtimeProviders) watchDeclarations(changed func()) {
	p.watch(providerWatcher{changed: func(context.Context) { changed() }, declarationsOnly: true})
}

// declarationRules reports whether w is a declaration watcher
// (watchDeclarations): it writes the rules the declarations name.
func (w providerWatcher) declarationRules() bool {
	return w.changed != nil && w.declarationsOnly && !w.checkedHosts
}

func (p *runtimeProviders) inventoryGeneration() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inventoryChanges == nil {
		p.inventoryChanges = make(chan struct{})
	}
	return p.inventoryChanges
}

func (p *runtimeProviders) watchCheckedHosts(changed func(context.Context, string)) {
	p.watch(providerWatcher{checkedChanged: changed, declarationsOnly: true, checkedHosts: true})
}

// watchHostRefresh is watchCheckedHosts for the router host refresh, whose
// error an edit's answer reports.
func (p *runtimeProviders) watchHostRefresh(refresh func(context.Context, string) error) {
	p.watch(providerWatcher{refreshHosts: refresh, declarationsOnly: true, checkedHosts: true})
}

func (p *runtimeProviders) watch(watcher providerWatcher) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.watchers = append(p.watchers, watcher)
}

// observers is the registry's shared waiter, made on first use.
func (p *runtimeProviders) observers() *watch.Gate {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate == nil {
		p.gate = watch.NewGate(watch.DefaultWaiters)
	}
	return p.gate
}

// notify tells every watcher and observer the declarations or their readings
// changed. It never runs under p.mu.
func (p *runtimeProviders) notify(reason string) {
	p.notifyWatchers(reason, false)
}

func (p *runtimeProviders) notifyWatchers(reason string, mediationOnly bool) {
	p.notifyWatchersContext(watcherContext(), reason, mediationOnly, false)
}

// watcherContext is the context watchers run in when a notification names
// no caller: they finish what they started for every reader.
func watcherContext() context.Context { return context.Background() }

// The deferred startup refresh follows an ephemeral host loss. Declaration
// sweeps keep their normal notification when Registry declarations change.
func (p *runtimeProviders) notifyStartupHosts(ctx context.Context) {
	p.notifyWatchersContext(ctx, "startup host recovery", false, true)
}

func (p *runtimeProviders) notifyWatchersContext(ctx context.Context, reason string, mediationOnly, checkedHostsOnly bool) {
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	if ctx.Err() != nil {
		p.mu.Unlock()
		return
	}
	watchers := slices.Clone(p.watchers)
	close(p.changes)
	p.changes = make(chan struct{})
	if p.inventoryChanges != nil && !checkedHostsOnly && !mediationOnly {
		close(p.inventoryChanges)
		p.inventoryChanges = make(chan struct{})
	}
	p.mu.Unlock()
	// A view withdrawn after a failed read is read again on this change;
	// a published view ignores the request.
	p.hostBindings.requestRecovery()
	if !mediationOnly && !checkedHostsOnly {
		go p.relaunchResidencyForBorrowers()
	}
	p.observers().Advance()
	if p.registrationDirectory != nil {
		if directory := p.registrationDirectory(); directory != nil && directory.gate != nil {
			directory.gate.Advance()
		}
	}
	due := make([]int, 0, len(watchers))
	for i, w := range watchers {
		if (!checkedHostsOnly || w.checkedHosts) && (!mediationOnly || !w.declarationsOnly) {
			due = append(due, i)
		}
	}
	// An edit under way holds its watchers until it ends, except the
	// declaration watchers: a supervisor the edit starts reads the rules
	// they write.
	held := slices.DeleteFunc(slices.Clone(due), func(i int) bool { return watchers[i].declarationRules() })
	if p.acts.hold(reason, held) {
		due = slices.DeleteFunc(due, func(i int) bool { return !watchers[i].declarationRules() })
	}
	if len(due) > 0 {
		p.runWatchers(ctx, watchers, due, reason)
	}
}

// runWatchers runs the watchers at the indices due, in registration order.
// It reports whether the router host refresh ran, and its error.
func (p *runtimeProviders) runWatchers(ctx context.Context, watchers []providerWatcher, due []int, reason string) (bool, error) {
	refreshed, refreshErr := false, error(nil)
	for _, i := range due {
		if ctx.Err() != nil {
			return refreshed, refreshErr
		}
		w := watchers[i]
		switch {
		case w.refreshHosts != nil:
			refreshed, refreshErr = true, w.refreshHosts(ctx, reason)
		case w.checkedHosts:
			if w.checkedChanged != nil {
				w.checkedChanged(ctx, reason)
			}
		case w.changed != nil:
			w.changed(ctx)
		}
	}
	return refreshed, refreshErr
}

// Serve supervises every declaration until ctx ends.
func (p *runtimeProviders) Serve(ctx context.Context) error {
	if err := p.adoptAtStartup(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	if p.serving || p.closingLocked() {
		p.mu.Unlock()
		return errors.New("providers: already served")
	}
	p.serving = true
	for name, s := range p.supervisors {
		if p.retiring[name] == nil {
			s.start()
		}
	}
	p.mu.Unlock()
	<-ctx.Done()
	return p.Close()
}

// adoptAtStartup moves the declaration files into canonical registrations
// once. Adoption gives a newly adopted registration its generation, and with
// it a new binding ID, so the runtime runs it before reporting ready: a
// request admitted earlier would carry the replaced binding.
func (p *runtimeProviders) adoptAtStartup(ctx context.Context) error {
	if !p.adoptMu.lock(ctx) {
		return ctx.Err()
	}
	defer p.adoptMu.Unlock()
	if p.adopted {
		return nil
	}
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		return err
	}
	p.adopted = true
	if p.settlePackageImages != nil {
		p.settlePackageImages(ctx)
	}
	return nil
}

// Close stops every supervisor and the children it launched.
func (p *runtimeProviders) Close() error {
	// The image pass can hold p.mu while it checks the Registry. Stop it
	// before joining the provider owner, even when the runtime caller lives.
	if review := p.returnedImageReview.Load(); review != nil {
		review.Stop()
	}
	p.mu.Lock()
	if p.closeDone != nil {
		done := p.closeDone
		p.mu.Unlock()
		<-done
		return p.closeErr
	}
	p.closeDone = make(chan struct{})
	done := p.closeDone
	p.mu.Unlock()
	p.hostBindings.stopStartup()
	if stop := p.installationWatch.Load(); stop != nil {
		(*stop)()
	}
	if discovery := p.installationDiscovery.Load(); discovery != nil {
		discovery.Stop()
	}
	// The host keeps our dependencies live until the owned decisions join.
	var closeErr error
	if p.stopProgramReview != nil {
		closeErr = p.stopProgramReview()
	}
	p.mu.Lock()
	p.closed = true
	supervisors := make([]*providerSupervisor, 0, len(p.supervisors))
	for _, s := range p.supervisors {
		supervisors = append(supervisors, s)
	}
	for _, s := range p.retiring {
		supervisors = append(supervisors, s)
	}
	for s := range p.draining {
		supervisors = append(supervisors, s)
	}
	if p.drainStop != nil {
		close(p.drainStop)
	}
	p.mu.Unlock()
	for _, s := range supervisors {
		if err := s.halt(); err != nil {
			closeErr = errors.Join(closeErr, err)
		}
	}
	p.closeErr = closeErr
	close(done)
	return closeErr
}

// Closing seals new work before the provider's committed projections drain.
// The checked wake still tests closed, when that drain has completed.
func (p *runtimeProviders) closingLocked() bool {
	return p.closeDone != nil || p.closed
}

// lookup returns the supervisor of name.
func (p *runtimeProviders) lookup(name string) *providerSupervisor {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closingLocked() || p.retiring[name] != nil {
		return nil
	}
	s := p.supervisors[name]
	if s != nil && !p.registrationBindingCurrentLocked(name, s.file.bindingID()) {
		return nil
	}
	return s
}

// awaitReady waits for the selected provider's readiness (FAC-R8). The
// supervisor owns launching and restarting. A caller that leaves withdraws
// its own wait, and a launch outcome wakes every waiter for that launch.
func (p *runtimeProviders) awaitReady(ctx context.Context, lookup func() (*providerSupervisor, string)) (*providerSupervisor, string) {
	return p.awaitProviderActivation(ctx, lookup, nil, nil)
}

func (p *runtimeProviders) awaitProviderActivation(ctx context.Context, lookup func() (*providerSupervisor, string), generation *uint64, pending func()) (*providerSupervisor, string) {
	deadline, _ := ctx.Deadline()
	var selected *providerSupervisor
	var activation *providerActivation
	for {
		// Subscribe before reading the supervisor and declaration so a change
		// during either read cannot disappear between the read and the wait.
		p.mu.Lock()
		changes := p.changes
		p.mu.Unlock()
		s, why := lookup()
		if why != "" {
			return nil, why
		}
		if selected != nil && selected != s {
			return nil, "provider:closed"
		}
		select {
		case <-s.stop:
			return nil, "provider:closed"
		default:
		}
		if why := s.unavailableReason(); why != "" {
			return nil, why
		}
		var ready bool
		activation, ready, why = s.activationStateFor(activation, deadline, ctx.Err(), generation)
		if why != "" {
			return nil, why
		}
		if ready {
			if ctx.Err() != nil {
				return nil, "caller"
			}
			if s.file.Declaration.Activation == wire.ActivationOnDemand.String() && !s.takeReady() {
				continue
			}
			s.wakeFollow()
			return s, ""
		}
		if selected == nil {
			selected = s
			if activation != nil {
				if pending != nil {
					pending()
				}
				if generation == nil {
					s.activate()
				} else if why := s.activatePrepared(ctx, *generation, activation); why != "" {
					return nil, why
				}
			}
			generation = nil // subsequent reads follow the captured launch, including its terminal event
		}
		select {
		case <-changes:
		case <-ctx.Done():
		case <-s.stop:
			return nil, "provider:closed"
		case <-s.done:
			if _, _, why := s.activationState(activation, deadline, ctx.Err()); why != "" {
				return nil, why
			}
			return nil, "provider:closed"
		}
	}
}

// list is every declaration with its reading, in name order: a supervised
// provider or remote runtime from its supervisor, a host from the router's
// survey, and a declaration an operator withdrew as disabled.
func (p *runtimeProviders) list() ([]wire.DeclarationState, string, error) {
	return p.listContext(context.Background())
}

func (p *runtimeProviders) listContext(ctx context.Context) ([]wire.DeclarationState, string, error) {
	v2, revision, err := p.listV2(ctx)
	if err != nil {
		return nil, "", err
	}
	out := make([]wire.DeclarationState, len(v2))
	for i, entry := range v2 {
		out[i] = entry.State
	}
	return out, revision, nil
}

// listV2 joins each reading to its declaration and extension inventory from
// the same registration snapshot. A concurrent supervisor update cannot make a
// reading claim metadata from another generation.
func (p *runtimeProviders) listV2(ctx context.Context) ([]wire.DeclarationStateV2, string, error) {
	list, revision, err := p.listPinnedContext(ctx)
	return declarationStatesV2(list), revision, err
}

func declarationStatesV2(list []wire.PinnedDeclarationState) []wire.DeclarationStateV2 {
	out := make([]wire.DeclarationStateV2, len(list))
	for i, entry := range list {
		out[i] = wire.DeclarationStateV2{State: entry.State, SupportedExtensions: entry.SupportedExtensions}
	}
	return out
}

func (p *runtimeProviders) listPinned() ([]wire.PinnedDeclarationState, string, error) {
	return p.listPinnedContext(context.Background())
}

func (p *runtimeProviders) listPinnedContext(ctx context.Context) ([]wire.PinnedDeclarationState, string, error) {
	p.productDeclarationsContext(ctx)
	p.recheckPrograms()
	p.mu.Lock()
	files, revision, err := p.readCached()
	// Capture the supervisors under the same lock as the registration files.
	// A name may be withdrawn and declared again while host readings run.
	supervisors := make(map[string]*providerSupervisor, len(p.supervisors))
	for name, supervisor := range p.supervisors {
		supervisors[name] = supervisor
	}
	p.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	hosts := map[string]wire.DeclarationState{}
	for _, state := range p.hostStates(files) {
		hosts[state.Declaration.Name] = state
	}
	out := []wire.PinnedDeclarationState{}
	preparing := false
	for _, f := range files {
		name := f.Declaration.Name
		state, known := hosts[name]
		if !known {
			if supervisor := supervisors[name]; supervisor != nil && supervisor.file.bindingID() == f.bindingID() && !f.Disabled {
				state, known = supervisor.state(), true
				// State is a copy of the last probe. Registry readers verifying
				// picture inventory need the same current scope as composition.
				state.Accepted = supervisor.filterSetupInventory(ctx, state.Accepted)
			}
			if !known {
				state = wire.DeclarationState{Declaration: f.Declaration.wire(), DeclaredBy: f.DeclaredBy, DeclaredUnixMs: f.DeclaredAt,
					Role: f.Declaration.role(), Readiness: wire.DeclarationReadinessDisabled, Why: f.disabledReason(), Described: []wire.ServiceState{}}
				if f.disabledWhy == registrationPreparingReason {
					state.Readiness = wire.DeclarationReadinessNotReady
					preparing = true
				}
				if !f.Disabled {
					state.Readiness, state.Why = wire.DeclarationReadinessUnreachable, "generation:unavailable"
				}
			}
		}
		state.Declaration = f.Declaration.wire()
		if f.disabledWhy == programUnverifiedReason {
			state.Readiness = wire.DeclarationReadinessNotReady
			if programImageMissing(f.Declaration.Program) {
				state.Why = programMissingReason
			}
		}
		if (checksSavedProviderImage(f) || f.noSavedImage) && f.disabledWhy == programMissingReason && !programImageMissing(f.Declaration.Program) &&
			p.retainedProviderStateCurrent(context.Background(), f, programMissingReason, registration.VerificationMissing) {
			state.Readiness, state.Why = wire.DeclarationReadinessNotReady, programUnverifiedReason
		}
		entry := wire.PinnedDeclarationState{State: state, SupportedExtensions: f.Declaration.wireExtensions()}
		if f.Declaration.Remote != nil {
			entry.RemoteServerKeySHA256 = f.Declaration.Remote.ServerKeySHA256
		}
		out = append(out, entry)
	}
	if preparing {
		p.requestInstallationDiscovery()
	}
	return out, revision, nil
}

// standings is the runtime's product standing of every declaration, at the
// revision listPinned reads (registry@2 Standings). A published registry@1
// or registry@2 reading carries no standing, so its readers keep decoding it.
func (p *runtimeProviders) standings() ([]wire.ProviderStanding, string, error) {
	p.productDeclarations()
	p.mu.Lock()
	files, revision, err := p.readCached()
	p.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	out := make([]wire.ProviderStanding, 0, len(files))
	for _, f := range files {
		// A program the record cannot carry leaves its declaration out, and
		// that declaration reads as third_party; every other standing still
		// reaches its readers.
		if !standingCarries(f.Declaration.Name, 64) || !standingCarries(f.Declaration.Program, 4096) {
			p.report(fmt.Errorf("registry: the standing of %q is not sent: its name or program exceeds ProviderStanding's bounds", f.Declaration.Name))
			continue
		}
		out = append(out, wire.ProviderStanding{Name: f.Declaration.Name, Program: f.Declaration.Program, Standing: p.standing(f)})
	}
	return out, revision, nil
}

// standingCarries reports a value ProviderStanding's no_control pattern and
// byte bound admit.
func standingCarries(value string, limit int) bool {
	if len(value) > limit || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r >= 0x7f && r <= 0x9f {
			return false
		}
	}
	return true
}

// add writes a declaration and supervises it through the existing owner.
func (p *runtimeProviders) drawGeneration(b []byte) error {
	source := p.generationSource
	if source == nil {
		source = rand.Reader
	}
	_, err := io.ReadFull(source, b)
	return err
}

func (p *runtimeProviders) add(expected string, f providerFile) wire.DeclarationChange {
	return p.addAdmitted(context.Background(), expected, f, nil)
}

func (p *runtimeProviders) addAdmitted(ctx context.Context, expected string, f providerFile, admit func() error) wire.DeclarationChange {
	return p.addStore(ctx, expected, f, admit, nil, nil)
}

func (p *runtimeProviders) addWith(expected string, f providerFile, mutate providerMutation) wire.DeclarationChange {
	return p.addStore(context.Background(), expected, f, nil, mutate, nil)
}

// declareAdmitted returns the binding from the edit that wrote the declaration.
// The public revision can include other edits observed during publication.
func (p *runtimeProviders) declareAdmitted(ctx context.Context, expected string, f providerFile, admit func() error, replace bool) (wire.DeclarationChange, string) {
	var binding string
	if replace {
		change := p.replaceStore(ctx, expected, f, admit, nil, &binding)
		return change, binding
	}
	change := p.addStore(ctx, expected, f, admit, nil, &binding)
	return change, binding
}

func (p *runtimeProviders) addStore(ctx context.Context, expected string, f providerFile, admit func() error, mutate providerMutation, binding *string) (change wire.DeclarationChange) {
	ctx, finish := p.beginHostAuthorityEdit(ctx, f.Declaration.Name)
	if finish == nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "registration_owner"}
	}
	ctx, act := p.beginEditAct(ctx)
	defer func() { act.endEdit(finish, &change) }()
	if change, handled := p.editCanonicalLegacy(ctx, "add", expected, f.Declaration.Name, f, admit, mutate, binding, nil, act); handled {
		return change
	}
	p.productDeclarationsContext(ctx)
	pairedErr := p.admitPairedName(ctx, f.Declaration.Name)
	p.mu.Lock()
	change = p.addLockedAdmitted(ctx, expected, f, admit, mutate, binding, pairedErr)
	next := p.supervisors[f.Declaration.Name]
	p.mu.Unlock()
	if change.Outcome == wire.DeclarationEditOutcomeApplied {
		p.requestProgramReview()
		p.notify("provider declaration added")
		p.startCurrentSupervisor(f.Declaration.Name, next)
		act.renewHosts = change.Reason != "disabled"
	}
	return change
}

// addLockedAdmitted runs under p.mu; pairedErr is admitPairedName's answer,
// read before p.mu.
func (p *runtimeProviders) addLockedAdmitted(ctx context.Context, expected string, f providerFile, admit func() error, mutate providerMutation, binding *string, pairedErr error) wire.DeclarationChange {
	if err := providerAdmit(ctx, admit); err != nil {
		return p.editFailureLocked(err)
	}
	if p.closingLocked() {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "stopping"}
	}
	files, revision, disabled, err := p.readWithDisabledObservedContext(ctx, true, nil, false)
	if err != nil {
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "state"}
	}
	if expected != revision {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "revision"}
	}
	heldByLower := false
	_, declaring := ctx.Value(declarationMaskKey{}).(declarationMaskEdit)
	if p.retiring[f.Declaration.Name] != nil || p.hostRemovalPendingLocked(f.Declaration.Name) {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "retiring"}
	}
	if err := pairedErr; err != nil {
		return p.editFailureLocked(err)
	}
	if _, exists := p.supervisors[f.Declaration.Name]; exists {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "name"}
	}
	path := filepath.Join(p.dir, f.Declaration.Name+".json")
	if _, err := os.Lstat(path); err == nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "name"}
	} else if !errors.Is(err, os.ErrNotExist) {
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "state"}
	}
	if i := slices.IndexFunc(files, func(old providerFile) bool { return old.Declaration.Name == f.Declaration.Name }); i >= 0 && !files[i].Disabled {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "name"}
	}
	for _, old := range files {
		if !old.Disabled && f.Declaration.Endpoint != "" && old.Declaration.Endpoint == f.Declaration.Endpoint {
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "endpoint"}
		}
	}
	if len(files) >= maxProviders {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeInvalid, Reason: "declarations"}
	}
	var generation [16]byte
	if err := p.drawGeneration(generation[:]); err != nil {
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "generation"}
	}
	f.Generation = hex.EncodeToString(generation[:])
	if mutate == nil {
		check := p.commitAdmission(ctx, expected, f.Declaration.Name, true, admit)
		if declaring {
			check = p.commitAdmissionWithRevision(ctx, expected, f.Declaration.Name, true, admit, func() (string, error) {
				var currentEvidence providerReadEvidence
				currentFiles, current, mask, err := p.readWithDisabledObservedContext(ctx, true, &currentEvidence, true)
				if err != nil {
					return "", err
				}
				if i := slicesIndexProvider(currentFiles, f.Declaration.Name); i >= 0 && !currentFiles[i].Disabled {
					return "", providerConflictError("name")
				}
				disabled = mask
				if declarationIsMasked(mask, f.Declaration.Name) {
					heldByLower, _ = currentEvidence.readDeclarationMask(ctx, f.Declaration, providerFile{})
				}
				return current, nil
			})
		}
		mutate = providerMutator(ctx, check)
	}
	if err := mutate(path, nil, f); err != nil {
		p.report(err)
		return p.editFailureLocked(err)
	}
	held, err := p.finishDeclarationMask(ctx, f.Declaration.Name, disabled, heldByLower, admit)
	if err != nil {
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "mask"}
	}
	if !held && f.Declaration.role() != wire.DeclarationRoleHost {
		p.supervisors[f.Declaration.Name] = newProviderSupervisor(p, f)
	}
	_, revision, err = p.readCached()
	if err != nil {
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "state"}
	}
	if held {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: revision, Reason: "disabled"}
	}
	if binding != nil && hostRightsDeclaration(f) {
		*binding = f.bindingID()
	}
	return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: revision}
}

// replace changes one enabled operator record without publishing absence.
func (p *runtimeProviders) replace(expected string, f providerFile) wire.DeclarationChange {
	return p.replaceAdmitted(context.Background(), expected, f, nil)
}
func (p *runtimeProviders) replaceAdmitted(ctx context.Context, expected string, f providerFile, admit func() error) wire.DeclarationChange {
	return p.replaceStore(ctx, expected, f, admit, nil, nil)
}
func (p *runtimeProviders) replaceWith(expected string, f providerFile, mutate providerMutation) wire.DeclarationChange {
	return p.replaceStore(context.Background(), expected, f, nil, mutate, nil)
}
func (p *runtimeProviders) replaceStore(ctx context.Context, expected string, f providerFile, admit func() error, mutate providerMutation, binding *string) (change wire.DeclarationChange) {
	ctx, finish := p.beginHostAuthorityEdit(ctx, f.Declaration.Name)
	if finish == nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "registration_owner"}
	}
	ctx, act := p.beginEditAct(ctx)
	defer func() { act.endEdit(finish, &change) }()
	if change, handled := p.editCanonicalLegacy(ctx, "replace", expected, f.Declaration.Name, f, admit, mutate, binding, nil, act); handled {
		return change
	}
	p.productDeclarationsContext(ctx)
	pairedErr := p.admitPairedName(ctx, f.Declaration.Name)
	p.mu.Lock()
	if err := providerAdmit(ctx, admit); err != nil {
		change := p.editFailureLocked(err)
		p.mu.Unlock()
		return change
	}
	if p.closingLocked() {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "stopping"}
	}
	files, revision, err := p.readCached()
	if err != nil {
		p.mu.Unlock()
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "state"}
	}
	refuse := func(outcome wire.DeclarationEditOutcome, reason string) wire.DeclarationChange {
		p.mu.Unlock()
		change := wire.DeclarationChange{Outcome: outcome, Reason: reason}
		if outcome == wire.DeclarationEditOutcomeConflict {
			change.Revision = revision
		}
		return change
	}
	if revision != expected {
		return refuse(wire.DeclarationEditOutcomeConflict, "revision")
	}
	if p.retiring[f.Declaration.Name] != nil || p.hostRemovalPendingLocked(f.Declaration.Name) {
		return refuse(wire.DeclarationEditOutcomeConflict, "retiring")
	}
	i := slices.IndexFunc(files, func(old providerFile) bool { return old.Declaration.Name == f.Declaration.Name })
	if i < 0 {
		return refuse(wire.DeclarationEditOutcomeUnknown, "name")
	}
	if files[i].Disabled || files[i].Source != declarationSourceOperator {
		return refuse(wire.DeclarationEditOutcomeForbidden, "source")
	}
	if err := pairedErr; err != nil {
		change := p.editFailureLocked(err)
		p.mu.Unlock()
		return change
	}
	for _, other := range files {
		if other.Declaration.Name != f.Declaration.Name && !other.Disabled && f.Declaration.Endpoint != "" && other.Declaration.Endpoint == f.Declaration.Endpoint {
			return refuse(wire.DeclarationEditOutcomeConflict, "endpoint")
		}
	}
	var generation [16]byte
	if err := p.drawGeneration(generation[:]); err != nil {
		p.mu.Unlock()
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "generation"}
	}
	f.Generation = hex.EncodeToString(generation[:])
	if mutate == nil {
		mutate = providerMutator(ctx, p.commitAdmission(ctx, expected, f.Declaration.Name, true, admit))
	}
	writeErr := mutate(filepath.Join(p.dir, f.Declaration.Name+".json"), files[i].observed, f)
	if writeErr != nil {
		p.report(writeErr)
		if providerKnownPrecommit(writeErr) {
			change := p.editFailureLocked(writeErr)
			p.mu.Unlock()
			return change
		}
		actual, _, readErr := p.readCached()
		if readErr == nil && slices.ContainsFunc(actual, func(current providerFile) bool {
			return current.Source == declarationSourceOperator && !current.Disabled && current.bindingID() == files[i].bindingID()
		}) {
			p.mu.Unlock()
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "write"}
		}
		if readErr != nil || !slices.ContainsFunc(actual, func(current providerFile) bool {
			return current.Source == declarationSourceOperator && !current.Disabled && current.bindingID() == f.bindingID()
		}) {
			old := p.beginRetirementLocked(f.Declaration.Name)
			p.mu.Unlock()
			p.requestProgramReview()
			p.notify("provider declaration retired")
			p.finishRetirement(f.Declaration.Name, old, nil)
			if readErr != nil {
				p.report(readErr)
			}
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "write"}
		}
	}
	p.recordHostReplacement(ctx, files[i].servingFile(), f)
	old := p.beginRetirementLocked(f.Declaration.Name)
	var next *providerSupervisor
	if f.Declaration.role() != wire.DeclarationRoleHost {
		next = newProviderSupervisor(p, f)
		p.supervisors[f.Declaration.Name] = next
	}
	_, revision, err = p.readCached()
	p.mu.Unlock()
	p.requestProgramReview()
	p.notify("provider declaration updated")
	p.finishRetirement(f.Declaration.Name, old, next)
	act.renewHosts = true
	if err != nil || writeErr != nil {
		if err != nil {
			p.report(err)
		}
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "write"}
	}
	if binding != nil && hostRightsDeclaration(f) {
		*binding = f.bindingID()
	}
	return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: revision}
}

func (p *runtimeProviders) remove(expected, name string) wire.DeclarationChange {
	return p.removeAdmitted(context.Background(), expected, name, nil)
}
func (p *runtimeProviders) removeAdmitted(ctx context.Context, expected, name string, admit func() error) wire.DeclarationChange {
	return p.removeStore(ctx, expected, name, admit, nil)
}
func (p *runtimeProviders) removeWith(expected, name string, mutate providerMutation) wire.DeclarationChange {
	return p.removeStore(context.Background(), expected, name, nil, mutate)
}
func (p *runtimeProviders) removeStore(ctx context.Context, expected, name string, admit func() error, mutate providerMutation) (change wire.DeclarationChange) {
	// An installation pass registers from what it read before it writes. A
	// removal between its read and its write would be undone, so a removal
	// waits for a running pass, and the next pass reads the person's off list.
	if !p.adoptMu.lock(ctx) {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "installation_pass"}
	}
	defer p.adoptMu.Unlock()
	retirement := p.newHostRemoval()
	defer retirement.finish()
	ctx, finish := p.beginHostRemovalEdit(ctx, name)
	if finish == nil {
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: "registration_owner"}
	}
	ctx, act := p.beginEditAct(ctx)
	defer func() { act.endEdit(finish, &change) }()
	if change, handled := p.editCanonicalLegacy(ctx, "remove", expected, name, providerFile{}, admit, mutate, nil, retirement, act); handled {
		return change
	}
	p.forgetProducts()
	p.productDeclarationsContext(ctx)
	p.mu.Lock()
	if err := providerAdmit(ctx, admit); err != nil {
		change := p.editFailureLocked(err)
		p.mu.Unlock()
		return change
	}
	if p.closingLocked() {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
	}
	var evidence providerReadEvidence
	files, revision, disabled, err := p.readWithDisabledObserved(true, &evidence)
	if err != nil {
		p.mu.Unlock()
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
	}
	if expected != revision {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "revision"}
	}
	if p.retiring[name] != nil || p.hostRemovalPendingLocked(name) {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "retiring"}
	}
	i := slices.IndexFunc(files, func(f providerFile) bool { return f.Declaration.Name == name })
	if i < 0 || files[i].Disabled {
		p.mu.Unlock()
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnknown, Revision: revision}
	}
	elsewhere, err := p.declaredElsewhere(name)
	if err != nil {
		p.mu.Unlock()
		p.report(err)
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
	}
	selected := files[i]
	if retirement != nil && hostRightsDeclaration(selected.servingFile()) && (selected.Source == declarationSourceOperator || elsewhere) {
		if evidence.incomplete {
			p.mu.Unlock()
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
		}
		if !retirement.reserveLocked(selected.servingFile()) {
			p.mu.Unlock()
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: revision, Reason: "retiring"}
		}
		p.mu.Unlock()
		if err := retirement.retire(ctx); err != nil {
			p.report(err)
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
		}
		p.mu.Lock()
		if err := providerAdmit(ctx, admit); err != nil {
			change := p.editFailureLocked(err)
			p.mu.Unlock()
			return change
		}
		var currentEvidence providerReadEvidence
		current, currentRevision, _, readErr := p.readWithDisabledObserved(true, &currentEvidence)
		if p.closingLocked() || readErr != nil || currentEvidence.incomplete {
			p.mu.Unlock()
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
		}
		if currentRevision != expected || !slices.ContainsFunc(current, retirement.matches) {
			p.mu.Unlock()
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeConflict, Revision: currentRevision, Reason: "revision"}
		}
	}
	declaration, reason := selected.Declaration, ""
	committed := false
	if mutate == nil {
		mutate = providerMutator(ctx, p.commitAdmission(ctx, expected, name, false, admit))
	}
	var editErr error
	if files[i].Source == declarationSourceOperator {
		editErr = mutate(filepath.Join(p.dir, name+".json"), files[i].observed, nil)
		if editErr == nil {
			committed = true
		}
	}
	if editErr == nil && elsewhere && files[i].Source != declarationSourceOperator {
		check := admit
		if !committed {
			check = p.commitAdmission(ctx, expected, name, false, admit)
		}
		editErr = p.setDisabledObserved(ctx, name, true, disabled, check)
		if editErr == nil {
			committed = true
			reason = "disabled"
		}
	}
	if editErr != nil && !committed {
		if providerKnownPrecommit(editErr) {
			change := p.editFailureLocked(editErr)
			p.mu.Unlock()
			return change
		}
		current, _, readErr := p.readCached()
		if readErr == nil && slices.ContainsFunc(current, func(f providerFile) bool { return !f.Disabled && f.bindingID() == files[i].bindingID() }) {
			p.mu.Unlock()
			p.report(editErr)
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
		}
	}
	old := p.beginRetirementLocked(name)
	_, revision, readErr := p.readCached()
	p.mu.Unlock()
	if retirement != nil {
		retirement.committed = committed
		retirement.confirm()
	}
	p.requestProgramReview()
	p.notify("provider declaration removed")
	p.finishRetirement(name, old, nil)
	act.renewHosts = declaration.remote() || declaration.host()
	if editErr != nil || readErr != nil {
		if editErr != nil {
			p.report(editErr)
		}
		if readErr != nil {
			p.report(readErr)
		}
		return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable}
	}
	return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: revision, Reason: reason}
}

// declaredElsewhere reports whether a product or the installation declares
// name, so the operator's removal must be recorded rather than performed.
func (p *runtimeProviders) declaredElsewhere(name string) (bool, error) {
	installed, err := p.readInstalledDeclarations(nil)
	if err != nil {
		return false, err
	}
	for _, f := range append(p.cachedProducts(), installed...) {
		if f.Declaration.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// providerEndpointPath is the platform endpoint of a declared endpoint name.
func providerEndpointPath(name string) (string, error) {
	return providerEndpointPathFor(name, bootstrap.Endpoint)
}

func providerEndpointPathFor(name string, endpointFor func(string) (string, error)) (string, error) {
	if !providerEndpoint.MatchString(name) {
		return "", errors.New("invalid provider endpoint name")
	}
	const service = "provider-v1"
	anchor, err := endpointFor(service)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		if !strings.HasPrefix(anchor, `\\.\pipe\`) || !strings.HasSuffix(anchor, "-"+service) {
			return "", errors.New("unexpected provider bootstrap address")
		}
		return strings.TrimSuffix(anchor, service) + name, nil
	}
	if !filepath.IsAbs(anchor) || filepath.Base(anchor) != service+".sock" {
		return "", errors.New("unexpected provider bootstrap address")
	}
	return filepath.Join(filepath.Dir(anchor), name+".sock"), nil
}

// noteHeldOff writes one log line naming the declarations the operator off
// list holds off, each time that set changes. It refuses nothing.
func (p *runtimeProviders) noteHeldOff(names []string) {
	p.noteProviderHold(names, &p.heldOffLogged, "providers: the operator off list holds off: [%s]")
}

func (p *runtimeProviders) noteRegistrationsDisabled(names []string) {
	p.noteProviderHold(names, &p.registrationsDisabledLogged, "providers: registration state disabled holds off: [%s]")
}

func (p *runtimeProviders) noteProviderHold(names []string, previous **string, message string) {
	slices.Sort(names)
	set := strings.Join(names, ", ")
	p.heldOffMu.Lock()
	defer p.heldOffMu.Unlock()
	if *previous != nil && **previous == set {
		return
	}
	if *previous == nil && set == "" {
		*previous = &set
		return
	}
	*previous = &set
	runtimeWarning(fmt.Sprintf(message, set))
}
