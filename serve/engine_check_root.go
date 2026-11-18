package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	router "github.com/openabstractions/abstraction-router/go"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// The cases of a package root check, before the per-provider ones.
const (
	caseRootFiles       = "files (SHA256SUMS)"
	caseRootDeclaration = "declaration (declaration.json)"
	caseRootManifest    = "manifest (oa-engine.json)"
)

// packageRootSums is the file a package root lists its files' SHA-256 in.
const packageRootSums = "SHA256SUMS"

// isPackageRoot reports whether dir is a package root: a folder with its
// provider's declaration.json.
func isPackageRoot(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, packageDeclarationFile))
	return err == nil && info.Mode().IsRegular()
}

// rootCheck checks a package root with its own provider program: its files
// against SHA256SUMS, its declaration against its files, and each provider
// it declares started on the check's own runtime, with one real call for
// each service the provider declares.
type rootCheck struct {
	*engineCheck
	spec    *registration.RegistrationSpec
	program string
	// offers are the model offers of the root's models.json.
	offers []registration.ModelOffer
	// modelErr is a --model value the check could not host.
	modelErr error
}

// runRoot runs a package root check and returns its report.
func (c *engineCheck) runRoot(command string) (engineCheckOutput, error) {
	c.w = newWaiting(c.options.budget)
	defer c.w.stop()
	r := &rootCheck{engineCheck: c}
	c.add(caseRootFiles)
	c.add(caseRootDeclaration)
	c.add(caseRootManifest)
	r.files()
	if !r.declaration() {
		c.leaveIncomplete("declaration.json did not pass")
		return c.report(), nil
	}
	r.manifestCase()
	if c.rootProvider != "" && !slices.ContainsFunc(r.spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == c.rootProvider }) {
		var names []string
		for _, f := range r.spec.Providers {
			names = append(names, f.Name)
		}
		c.set(caseRootDeclaration, engineFail, "%s declares no provider named %s; it declares %s", packageDeclarationFile, c.rootProvider, strings.Join(names, ", "))
		c.leaveIncomplete("--provider names no declared provider")
		return c.report(), nil
	}
	for _, facet := range r.spec.Providers {
		if c.rootProvider != "" && facet.Name != c.rootProvider {
			continue
		}
		c.add(rootStartCase(facet.Name))
		for _, service := range facet.Services {
			if rootCalls(service) {
				c.add(rootCallCase(facet.Name, service))
			}
			if service == inference.ChatV3Contract {
				c.add(rootPiecesCase(facet.Name))
				c.add(rootCancelCase(facet.Name))
			}
			if service == inference.ChatV3Contract && !slices.Contains(facet.Services, inference.Contract) {
				c.add(rootCallCase(facet.Name, inference.Contract))
			}
		}
	}
	if !c.passed(caseRootFiles) || !c.passed(caseRootManifest) {
		c.leaveIncomplete("the package's files did not pass")
		return c.report(), nil
	}
	if self, err := os.Executable(); err == nil {
		c.self = identity.CanonicalProgramPath(filepath.Clean(self))
	}
	if account, err := user.Current(); err == nil {
		c.account = account.Uid
	}
	if c.self == "" || c.account == "" {
		c.leaveIncomplete("this command's own program or account could not be read")
		return c.report(), nil
	}
	defer r.cleanup()
	if err := c.startRuntime(); err != nil {
		c.leaveIncomplete("the check's own runtime did not start")
		return c.report(), &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	// The check reads its provider's records and its runtime's own, which
	// name a right a call was refused for.
	if err := errors.Join(c.permitLogRead(r.program), c.permitLogRead(c.self)); err != nil {
		c.leaveIncomplete(fmt.Sprintf("the rule to read %s's records on the check's runtime: %v", filepath.Base(r.program), err))
		return c.report(), nil
	}
	for _, facet := range r.spec.Providers {
		if c.rootProvider == "" || facet.Name == c.rootProvider {
			r.provider(facet)
		}
	}
	c.leaveIncomplete("an earlier case did not pass")
	var usage *oasetup.ExitError
	if errors.As(r.modelErr, &usage) {
		return c.report(), usage
	}
	return c.report(), nil
}

// files is the files case: every file SHA256SUMS lists is in the root with
// that SHA-256, and every file in the root is listed.
func (r *rootCheck) files() {
	raw, err := os.ReadFile(filepath.Join(r.dir, packageRootSums))
	if err != nil {
		r.set(caseRootFiles, engineFail, "the folder has no %s. The pack script writes it; run it again.", packageRootSums)
		return
	}
	listed := map[string]bool{}
	var faults []string
	lines := bufio.NewScanner(strings.NewReader(string(raw)))
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		sum, name, ok := strings.Cut(line, "  ")
		name = strings.TrimPrefix(name, "*")
		if !ok || len(sum) != 64 || !filepath.IsLocal(name) {
			faults = append(faults, fmt.Sprintf("%s has a line that is no SHA-256 and file name: %q.", packageRootSums, line))
			continue
		}
		listed[name] = true
		got, err := rootFileSHA256(filepath.Join(r.dir, filepath.FromSlash(name)))
		switch {
		case errors.Is(err, os.ErrNotExist):
			faults = append(faults, fmt.Sprintf("%s lists %s, and the folder has no such file.", packageRootSums, name))
		case err != nil:
			faults = append(faults, fmt.Sprintf("%s cannot be read: %v.", name, err))
		case !strings.EqualFold(got, sum):
			faults = append(faults, fmt.Sprintf("%s differs from %s: the file's SHA-256 is %s, the list says %s. Run the pack script again.", name, packageRootSums, got, strings.ToLower(sum)))
		}
	}
	err = filepath.WalkDir(r.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(r.dir, path)
		if name := filepath.ToSlash(rel); err == nil && name != packageRootSums && !listed[name] {
			faults = append(faults, fmt.Sprintf("%s is in the folder and not in %s.", name, packageRootSums))
		}
		return nil
	})
	if err != nil {
		r.set(caseRootFiles, engineFail, "the folder cannot be read: %v", err)
		return
	}
	faults = append(faults, packageFilesFaults(r.dir)...)
	if len(faults) > 0 {
		r.set(caseRootFiles, engineFail, "%s", strings.Join(faults, " "))
		return
	}
	r.set(caseRootFiles, enginePass, "every file matches its SHA-256 in %s", packageRootSums)
}

// packageFilesFaults compares the files the root's oa-engine.json lists in
// package_files with their SHA-256; a manifest without the list has none.
func packageFilesFaults(dir string) []string {
	data, err := os.ReadFile(filepath.Join(dir, enginePackageManifest))
	if err != nil {
		return nil
	}
	m, err := engine.Decode(data)
	if err != nil {
		return nil
	}
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(m.PackageFiles)) {
		got, err := rootFileSHA256(filepath.Join(dir, filepath.FromSlash(name)))
		switch {
		case err != nil:
			faults = append(faults, fmt.Sprintf("%s lists %s in package_files, and it cannot be read: %v.", enginePackageManifest, name, err))
		case got != m.PackageFiles[name]:
			faults = append(faults, fmt.Sprintf("%s differs from package_files in %s. Run the pack script again.", name, enginePackageManifest))
		}
	}
	return faults
}

func rootFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// declaration is the declaration case: declaration.json decodes, names 1 to
// 16 providers, and its program is a file in the root.
func (r *rootCheck) declaration() bool {
	raw, err := os.ReadFile(filepath.Join(r.dir, packageDeclarationFile))
	if err != nil {
		r.set(caseRootDeclaration, engineFail, "%s cannot be read: %v", packageDeclarationFile, err)
		return false
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		r.set(caseRootDeclaration, engineFail, "%s is not a provider declaration: %v", packageDeclarationFile, err)
		return false
	}
	if len(spec.Providers) < 1 || len(spec.Providers) > maxPackageProviders || len(spec.Servers)+len(spec.Remotes)+len(spec.Applications) != 0 {
		r.set(caseRootDeclaration, engineFail, "%s must name 1 to %d providers and nothing else", packageDeclarationFile, maxPackageProviders)
		return false
	}
	program, err := packageRootProgram(r.dir, spec.Program)
	if err != nil {
		var names []string
		if entries, rerr := os.ReadDir(r.dir); rerr == nil {
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
		}
		r.set(caseRootDeclaration, engineFail, "%s names the program %q, and the folder has no file of that name. The folder holds %s.",
			packageDeclarationFile, spec.Program, strings.Join(names, ", "))
		return false
	}
	shipped := spec.Program
	spec.Program = program
	if reason := registrationSpecValid(*spec); reason != "" {
		r.set(caseRootDeclaration, engineFail, "%s is invalid: %s", packageDeclarationFile, reason)
		return false
	}
	r.spec, r.program = spec, identity.CanonicalProgramPath(filepath.Clean(program))
	var names []string
	for _, facet := range spec.Providers {
		names = append(names, fmt.Sprintf("%s (%s)", facet.Name, strings.Join(facet.Services, ", ")))
	}
	r.set(caseRootDeclaration, enginePass, "%s starts %s for %s", packageDeclarationFile, shipped, strings.Join(names, "; "))
	return true
}

// manifestCase is the manifest case: oa-engine.json decodes, names this
// platform's build, and declares every part models.json names.
func (r *rootCheck) manifestCase() {
	m, err := readRootManifest(r.dir)
	if err != nil {
		r.set(caseRootManifest, engineFail, "%v", err)
		return
	}
	r.manifest = m
	if fault := rootOfferPartFault(r.dir, m); fault != "" {
		r.set(caseRootManifest, engineFail, "%s", fault)
		return
	}
	if raw, err := readInstalledOffersFile(filepath.Join(r.dir, packageOffersFile)); err == nil {
		r.offers, _ = decodePackageOffers(raw)
	}
	r.set(caseRootManifest, enginePass, "%s %s by %s", m.Name, m.Version, m.Publisher)
}

// readRootManifest decodes the root's oa-engine.json.
func readRootManifest(dir string) (*engine.EngineManifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, enginePackageManifest))
	if err != nil {
		return nil, fmt.Errorf("the folder has no readable %s: %w", enginePackageManifest, err)
	}
	m, err := engine.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not an engine manifest: %w", enginePackageManifest, err)
	}
	return m, nil
}

func rootStartCase(name string) string { return name + ": start" }

func rootCallCase(name, service string) string { return name + ": " + service }

func rootPiecesCase(name string) string { return name + ": " + inference.ChatV3Contract + " pieces" }

func rootCancelCase(name string) string { return name + ": " + inference.ChatV3Contract + " cancel" }

// rootCalls reports whether the check makes a call for service: the app
// contracts it calls. A provider's own content reader is read by those
// calls.
func rootCalls(service string) bool {
	return service != "abstraction.storage/content-reader@1"
}

// provider declares one provider of the package on the check's runtime,
// writes the rules a person's first answers would write, and makes one call
// for each service it declares.
func (r *rootCheck) provider(facet registration.ProviderFacet) {
	start := rootStartCase(facet.Name)
	// --model NAME declares the model for the provider's first profile,
	// --model PROFILE=NAME for that profile.
	// --model PATH or PROFILE=PATH hosts a model file for the check.
	profiles := rootProfiles(facet.Services)
	held, fileWords, named, err := r.modelFiles(profiles, r.rootModels)
	if err != nil {
		r.set(start, engineFail, "--model: %v", err)
		r.modelErr = err
		return
	}
	facet.Models = append(facet.Models, held...)
	// Files after -- that are an offer's files, by SHA-256, are held in the
	// check's own store and the offer is hosted by its recipe; the provider
	// starts with its declared words.
	words := r.rootWords
	offered, err := r.offerFiles(facet)
	if err != nil {
		r.set(start, engineFail, "the files after --: %v", err)
		r.modelErr = err
		return
	}
	if offered != nil {
		words = offered.words
	}
	if len(profiles) > 0 {
		for _, model := range named {
			profile, name, scoped := strings.Cut(model, "=")
			if !scoped || !slices.Contains(profiles, profile) {
				profile, name = profiles[0], model
			}
			facet.Models = append(facet.Models, registration.ScopedModel{Modality: profile, Model: name})
		}
	}
	// A package that serves the person's own models declares none: the
	// check declares the first offer of models.json, whose files it holds
	// only when the words after -- name them.
	offersOnly := false
	if len(facet.Models) == 0 && offered == nil {
		facet.Models = offeredModels(facet, r.offers)
		offersOnly = len(facet.Models) > 0 && len(words) == 0
	}
	f := providerFacetCompatibility(r.program, facet)
	d := f.Declaration.wire()
	// The provider starts with its declared arguments, the words after --
	// and --runtime-program, the one word a runtime adds to any package's
	// provider. The check's runtime points the provider's account folders
	// into the scratch folder.
	d.Arguments = append(d.Arguments, "--runtime-program", r.self)
	d.Arguments = append(d.Arguments, r.extra...)
	d.Arguments = append(d.Arguments, words...)
	d.Arguments = append(d.Arguments, fileWords...)
	d.Arguments = checkEndpointWords(d.Arguments, d.Endpoint)
	ctx, done := r.w.call()
	err = r.declareOn(ctx, d)
	done()
	if err != nil {
		r.set(start, engineFail, "the check's runtime refused the declaration of %s: %v", facet.Name, err)
		return
	}
	if offered != nil {
		// The runtime's pass for held offers names the offer on the facet
		// once the check's picture store reports its files.
		if err := r.holdOn(offered); err != nil {
			r.set(start, engineFail, "the check's runtime refused the store of %s's files: %v", offered.offer.Model, err)
			return
		}
		for _, modality := range offered.offer.Modalities {
			if slices.Contains(profiles, modality) {
				facet.Models = append(facet.Models, registration.ScopedModel{Modality: modality, Model: offered.offer.Model})
			}
		}
	}
	rules := [][2]string{{inference.ActionComplete, inference.ResourceHost(facet.Name)}}
	for _, profile := range packageProfiles(facet.Services) {
		switch profile {
		case router.ProfileImage, router.ProfileSpeech, router.ProfileVideo:
			rules = append(rules, [2]string{contentWriteAction, "output:" + profile}, [2]string{contentReadAction, "output:" + profile})
		}
		if profile == router.ProfileVideo {
			rules = append(rules, [2]string{host.JobSubmitAction, host.JobKindResource(inference.InferenceJobKind)})
		}
	}
	for _, rule := range rules {
		if err := r.permit(r.self, rule[0], rule[1]); err != nil {
			r.set(start, engineIncomplete, "the rule for this command on the check's runtime: %v", err)
			return
		}
	}
	models := r.listed(facet)
	if models == nil {
		models = map[string]string{}
	}
	if len(facet.Models) == 0 {
		r.set(start, engineFail, "%s declares no model. Name each model it serves under \"models\" in %s, such as {\"modality\": \"chat\", \"model\": \"%s\"}, or give one with --model.", facet.Name, packageDeclarationFile, r.manifest.Name)
		return
	} else if len(models) == 0 {
		r.set(start, engineFail, "%s is declared, and the runtime lists no model it serves.%s", facet.Name, r.providerLines(facet.Name))
		return
	} else {
		r.set(start, enginePass, "%s is declared and lists %s", facet.Name, strings.Join(sortedValues(models), ", "))
	}
	if offersOnly {
		var offered []string
		for _, m := range facet.Models {
			offered = append(offered, m.Model)
		}
		for _, service := range facet.Services {
			if !rootCalls(service) {
				continue
			}
			if service == imageContract {
				r.startAlone(facet.Name, service, models, offered)
				continue
			}
			r.set(rootCallCase(facet.Name, service), engineIncomplete, "not called: %s serves the person's own models, and the check holds no file of %s, which models.json offers. Name a model file with --model PATH.", facet.Name, strings.Join(offered, ", "))
			if service == inference.ChatV3Contract {
				r.set(rootPiecesCase(facet.Name), engineIncomplete, "not called: the check holds no model file; name one with --model PATH")
				r.set(rootCancelCase(facet.Name), engineIncomplete, "not called: the check holds no model file; name one with --model PATH")
			}
			if service == inference.ChatV3Contract && !slices.Contains(facet.Services, inference.Contract) {
				r.set(rootCallCase(facet.Name, inference.Contract), engineIncomplete, "not called: the check holds no model file; name one with --model PATH")
			}
		}
		return
	}
	// preload@1 is called first, while the engine holds no model; a later
	// preload of a model in use answers busy.
	services := slices.Clone(facet.Services)
	slices.SortStableFunc(services, func(a, b string) int {
		return boolOrder(b == inference.PreloadContract) - boolOrder(a == inference.PreloadContract)
	})
	for _, service := range services {
		if !rootCalls(service) {
			continue
		}
		r.call(facet.Name, service, rootAppContract(service), models)
		if service == inference.ChatV3Contract {
			r.stream(facet.Name, models)
		}
		// An app that speaks only chat@1 reaches a provider that serves
		// chat@3 alone; the check makes that call too.
		if service == inference.ChatV3Contract && !slices.Contains(facet.Services, inference.Contract) {
			r.call(facet.Name, inference.Contract, inference.Contract, models)
		}
	}
}

// startAlone starts provider name with one picture call for a model whose
// files the check does not hold. A provider that cannot start fails the
// case with its reason; one that starts leaves the case incomplete, as the
// check made no picture.
func (r *rootCheck) startAlone(name, service string, models map[string]string, offered []string) {
	target := rootCallCase(name, service)
	r.call(name, service, service, models)
	k := r.cases[target]
	if k == nil || k.Result == enginePass {
		return
	}
	if strings.Contains(k.Reason, inference.StartFailedPrefix) || strings.Contains(k.Reason, "provider:closed") || strings.Contains(k.Reason, "exited") {
		r.set(target, engineFail, "%s did not start: %s", name, k.Reason)
		return
	}
	r.set(target, engineIncomplete, "the check checked the start of %s alone and made no picture: it holds no file of %s, which models.json offers. Name the offer's files after --. The call ended: %s", name, strings.Join(offered, ", "), k.Reason)
}

// offeredModels names, for each profile facet serves, the first offer of
// models.json on one of facet's engines that has that modality. A package
// declares its models by offering them.
func offeredModels(facet registration.ProviderFacet, offers []registration.ModelOffer) []registration.ScopedModel {
	var out []registration.ScopedModel
	for _, profile := range rootProfiles(facet.Services) {
		for _, offer := range offers {
			onEngine := len(facet.Engines) == 0 || slices.ContainsFunc(facet.Engines, func(e registration.EngineFact) bool { return e.ID == offer.Engine })
			if onEngine && slices.Contains(offer.Modalities, profile) {
				out = append(out, registration.ScopedModel{Modality: profile, Model: offer.Model})
				break
			}
		}
	}
	return out
}

// sortedValues are m's distinct values, sorted.
func sortedValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// listed waits until the runtime's model listing names a model on the
// provider for each profile its services give, and answers the model by
// profile.
func (r *rootCheck) listed(facet registration.ProviderFacet) map[string]string {
	want := []string{}
	for _, m := range facet.Models {
		want = append(want, m.Modality)
	}
	ctx, done := r.w.call()
	defer done()
	routes, err := r.machine.ResolveRouter(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil
	}
	models := map[string]string{}
	after := ""
	for {
		snapshot, err := routes.WithContext(ctx).Models(true)
		if err == nil {
			for _, family := range snapshot.Models {
				for _, alias := range family.Names {
					if alias.Host != facet.Name {
						continue
					}
					for _, profile := range alias.Profiles {
						if _, ok := models[profile]; !ok {
							models[profile] = alias.Name
						}
					}
				}
			}
		}
		complete := true
		for _, profile := range want {
			if _, ok := models[profile]; !ok {
				complete = false
			}
		}
		if complete || ctx.Err() != nil || !hostsChange(ctx, routes, &after) {
			return models
		}
	}
}

// hostsChange waits within ctx until the runtime's hosts answer differently
// from after, the cursor of the last read, and moves after on. Without a
// cursor it only takes one and reports a change, so the caller reads again
// before it waits. Each wait lasts until ctx's deadline, or one call budget
// for a ctx without one. It reports false once the wait cannot go on.
func hostsChange(ctx context.Context, routes *routerclient.RouterClient, after *string) bool {
	for ctx.Err() == nil {
		wait := time.Duration(0)
		if *after != "" {
			wait = callBudget
			if deadline, ok := ctx.Deadline(); ok {
				wait = time.Until(deadline)
			}
		}
		seen, err := routes.WithContext(ctx).ObserveHosts(*after, wait.Milliseconds())
		if err != nil {
			return false
		}
		switch seen.Outcome {
		case routerwire.HostsObservationOutcomeGap:
			*after = ""
			return true
		case routerwire.HostsObservationOutcomeChanged, routerwire.HostsObservationOutcomeUnchanged:
			first := *after == ""
			*after = seen.Next
			if first || seen.Outcome == routerwire.HostsObservationOutcomeChanged {
				return true
			}
		default:
			return false
		}
	}
	return false
}

// call makes one call of service on provider name, through the runtime's
// inference service as an app makes it on contract app. A call the runtime answers while
// the provider starts is made again.
func (r *rootCheck) call(name, service, app string, models map[string]string) {
	target := rootCallCase(name, service)
	profiles := rootProfiles([]string{service})
	if len(profiles) == 0 {
		r.set(target, engineIncomplete, "%s could not be checked: engine check has no call for it", service)
		return
	}
	model, listed := models[profiles[0]]
	if !listed {
		r.set(target, engineIncomplete, "%s could not be checked: the runtime lists no %s model on %s. Name one with --model %s=NAME.", service, profiles[0], name, profiles[0])
		return
	}
	service = app
	probe := &engineCheck{w: r.w, machine: r.machine, provider: name, output: r.output, manifest: &engine.EngineManifest{Name: model, Serves: []string{service}},
		cases: map[string]*engineCase{}}
	probe.add(service)
	// A provider that is still activating changes the runtime's hosts once it
	// is ready; the call is made again then.
	// A model that is still loading answers engine:loading once the call's
	// wait ends; the call is made again and joins the load.
	var routes *routerclient.RouterClient
	after := ""
	loading := false
	for {
		if routes != nil && !loading && !hostsChange(r.w.ctx, routes, &after) {
			break
		}
		probe.callContract(service)
		k := probe.cases[service]
		loading = strings.Contains(k.Reason, "engine:loading")
		if !loading && !strings.Contains(k.Reason, "activating:") || r.w.ctx.Err() != nil {
			break
		}
		if loading {
			continue
		}
		if routes == nil {
			ctx, done := r.w.call()
			var err error
			routes, err = r.machine.ResolveRouter(ctx, client.Requirements{Scope: client.ScopeLocal})
			done()
			if err != nil {
				break
			}
		}
	}
	k := probe.cases[service]
	reason, result := k.Reason, k.Result
	refused := r.refusals()
	why, lines := r.providerReport(name)
	if result != enginePass && strings.Contains(lines, "The directory name is invalid") {
		r.set(target, engineIncomplete, "%s could not be checked: the engine's folder inside %s is longer than Windows allows (260 characters); set TEMP to a shorter folder and run the check again.", service, r.scratch)
		return
	}
	if result != enginePass {
		// The provider's own reason, such as an engine that exited before
		// it was ready, says more than the outcome the call ended with.
		if why == "" {
			why = k.Reason
			// A provider that closed says why in its last line, which its
			// runtime keeps as the provider's state.
			if exited := r.exitReason(name); exited != "" {
				why += "; " + exited
			}
		}
		reason = fmt.Sprintf("%s declares %s, and the call to %s did not answer: %s.%s%s", name, service, model, why, refused, lines)
	}
	r.set(target, result, "%s", reason)
}

// stream checks that provider name's chat@3 answer arrives in pieces and
// stops on Cancel, within the check's own time.
func (r *rootCheck) stream(name string, models map[string]string) {
	model, listed := models[router.ProfileChat]
	if !listed {
		r.set(rootPiecesCase(name), engineIncomplete, "not reached: the runtime lists no chat model on %s", name)
		r.set(rootCancelCase(name), engineIncomplete, "not reached: the runtime lists no chat model on %s", name)
		return
	}
	probe := &engineCheck{w: r.w, machine: r.machine, provider: name, manifest: &engine.EngineManifest{Name: model}, cases: map[string]*engineCase{}}
	for _, k := range []struct {
		name string
		run  func(context.Context, string)
	}{{rootPiecesCase(name), probe.chatPieces}, {rootCancelCase(name), probe.chatCancel}} {
		probe.add(k.name)
		k.run(r.w.ctx, k.name)
		got := probe.cases[k.name]
		reason := got.Reason
		if got.Result != enginePass {
			if why, _ := r.providerReport(name); why != "" {
				reason = "the engine did not answer: " + why
			}
		}
		r.set(k.name, got.Result, "%s", reason)
	}
}

// rootProfiles are the router profiles of a provider's services, with
// the provider-side chat@1 and preload@1 read as chat.
func rootProfiles(services []string) []string {
	var out []string
	for _, service := range services {
		contract := rootAppContract(service)
		if service == inference.PreloadContract {
			contract = inference.ChatV3Contract
		}
		for _, profile := range packageProfiles([]string{contract}) {
			if !slices.Contains(out, profile) {
				out = append(out, profile)
			}
		}
	}
	return out
}

// rootAppContract is the contract an app calls to reach a provider's
// service: chat@3 for the provider-side chat@1, the service itself for
// the others.
func rootAppContract(service string) string {
	if service == inference.Contract {
		return inference.ChatV3Contract
	}
	return service
}

// providerLines are the last records of the provider's program on the
// check's runtime and the last lines its engine wrote, which the provider
// kit shows under the check's runtime alone.
func (r *rootCheck) providerLines(name string) string {
	_, lines := r.providerReport(name)
	return lines
}

// providerReport is providerLines with the provider's reason apart: the
// error of its newest record that names its engine, "" when none does.
func (r *rootCheck) providerReport(name string) (string, string) {
	rows := r.providerRows(name)
	if len(rows) == 0 {
		return "", " The provider wrote nothing."
	}
	// The view lists the newest first.
	var records, engine []string
	reason := ""
	for _, row := range rows {
		rec := row.Record
		if text, ok := engineLine(rec); ok {
			if len(engine) < engineCheckOutputLines {
				engine = append(engine, text)
			}
			continue
		}
		if _, why, ok := strings.Cut(rec.Msg, engineStartFailed); ok && reason == "" {
			if _, rest, found := strings.Cut(why, ": "); found {
				reason = strings.TrimPrefix(rest, "holder ready: ")
			}
		}
		if len(records) < 5 {
			var line strings.Builder
			//unchecked: a strings.Builder takes every write
			_ = printViewRow(row, &line, false)
			records = append(records, strings.TrimSpace(line.String()))
		}
	}
	slices.Reverse(records)
	slices.Reverse(engine)
	out := ""
	if len(engine) > 0 {
		out += "\n  The engine's last lines:\n    " + strings.Join(engine, "\n    ")
	}
	if len(records) > 0 {
		out += "\n  The provider's last records:\n    " + strings.Join(records, "\n    ")
	}
	return reason, out
}

// engineStartFailed begins the model server's record of a call whose engine
// did not start; the call's service and the cause follow it.
const engineStartFailed = "the engine could not start for "

// engineCheckOutputLines bounds how many engine lines a failed case shows.
const engineCheckOutputLines = 12

// engineLine is the engine's own line a record carries: its output.line,
// which the provider kit adds under engine check's runtime alone, as an
// attribute or inside a provider's standard-error line.
func engineLine(rec logwire.Record) (string, bool) {
	if text, ok := rec.Attrs["output.line"]; ok {
		return text, true
	}
	if !strings.Contains(rec.Msg, `msg="engine output"`) {
		return "", false
	}
	_, rest, ok := strings.Cut(rec.Msg, " output.line=")
	if !ok {
		return "", false
	}
	if strings.HasPrefix(rest, `"`) {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return "", false
		}
		text, err := strconv.Unquote(quoted)
		return text, err == nil
	}
	text, _, _ := strings.Cut(rest, " ")
	return text, true
}

// providerRows are the provider program's records of the last hour on the
// check's runtime, newest first.
func (r *rootCheck) providerRows(name string) []logwire.ViewRow {
	ctx := r.w.ctx
	program, ok := declaredProviderProgram(ctx, r.machine, name)
	if !ok {
		return nil
	}
	views, err := resolveLogsView(ctx, r.machine)
	if err != nil {
		return nil
	}
	selection, err := logsViewSelection(program, nil, "", "", "", "", time.Now())
	if err != nil {
		return nil
	}
	page, err := views.Read(selection, "", logsViewRows)
	if err != nil || page.Outcome != logwire.ViewOutcomePage {
		return nil
	}
	return page.Rows
}

// refusals are the check runtime's records that name a right it refused.
func (r *rootCheck) refusals() string {
	var out, diagnostics strings.Builder
	if err := logsCommand([]string{"--endpoint", r.runtime.endpoint, "--timeout", "20s", "--source", "oa", "--level", "warn", "--text", "rights:"}, &out, &diagnostics); err != nil {
		return ""
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line = strings.TrimSpace(line); line != "" && strings.Contains(line, " on ") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return " The runtime refused:\n    " + strings.Join(lines[:min(len(lines), 3)], "\n    ")
}

// cleanup stops the check's runtime and removes its scratch folder, with
// the provider state an engine install left read-only.
func (r *rootCheck) cleanup() {
	if r.scratch == "" {
		return
	}
	if r.runtime != nil {
		//unchecked: engineCheck.cleanup stops it again and reports
		_ = r.runtime.stop()
	}
	if err := programfiles.Unlock(r.scratch); err != nil && !errors.Is(err, os.ErrNotExist) {
		//unchecked: a diagnostic line; removal reports what stays
		fmt.Fprintf(r.diagnostics, "engine check: unlock %s: %v\n", r.scratch, err)
	}
	r.engineCheck.cleanup()
}

// declareOn writes d on the check's runtime.
func (r *rootCheck) declareOn(ctx context.Context, d fwire.Declaration) error {
	registry, err := r.machine.ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		return err
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err == nil && list.Outcome != fwire.DeclarationListOutcomePage {
		err = errors.New(list.Outcome.String())
	}
	if err != nil {
		return err
	}
	change, err := registry.WithContext(ctx).Declare(list.Revision, d)
	if err != nil {
		return err
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		return fmt.Errorf("%s %s", change.Outcome, change.Reason)
	}
	return nil
}

// checkEndpointWords is args with the endpoint a package's declaration
// names in --endpoint NAME or --endpoint=NAME left to the check's runtime,
// as the runtime names the endpoint of an installation's provider: the
// runtime then gives the provider an address keyed by the check's own state
// folder. A provider endpoint named in words is one per account, which the
// person's own provider or a second check could hold.
func checkEndpointWords(args []string, endpoint string) []string {
	if endpoint == "" {
		return args
	}
	out := make([]string, 0, len(args)+1)
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == argEndpoint && i+1 < len(args) && args[i+1] == endpoint:
			out = append(out, argEndpoint, providerEndpointToken)
			i++
		case args[i] == argEndpoint+"="+endpoint:
			out = append(out, argEndpoint, providerEndpointToken)
		default:
			out = append(out, args[i])
		}
	}
	return out
}

// exitReason is why the provider declared as name last ended on the check's
// runtime, in words: its exit status and the last line it wrote, which the
// runtime keeps as the declaration's state (exited:exit status N: LINE). It
// is "" while the provider has not ended with a failure.
func (r *rootCheck) exitReason(name string) string {
	ctx, done := r.w.call()
	defer done()
	registry, err := r.machine.ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		return ""
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err != nil {
		return ""
	}
	for _, d := range list.Declarations {
		if d.Declaration.Name != name {
			continue
		}
		status, line, _ := strings.Cut(strings.TrimPrefix(d.Why, "exited:"), ": ")
		if !strings.HasPrefix(d.Why, "exited:exit status ") {
			return ""
		}
		if line == "" {
			return "the provider ended with " + status
		}
		return "the provider ended with " + status + ": " + line
	}
	return ""
}
