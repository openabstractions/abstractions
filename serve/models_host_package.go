package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// A hosted model in an engine package is one ScopedModel in its facet's
// models and one ModelRecipe in its recipes, naming the facet's EngineFact.
// `models host` and `models unhost` edit the registration of the installed
// package through the registry's replace; the facet's arguments stay as the
// package wrote them.

// packageHostModality is the modality a model is hosted for.
const packageHostModality = "chat"

// packageRecordBound is the largest encoded registration `models host`
// writes: one frame, less room for the own-registration envelope that
// carries it to the provider.
const packageRecordBound = 1<<20 - 16<<10

var packageContentDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// packageFacet is one installed provider facet that lists an EngineFact.
type packageFacet struct {
	record registration.Registration
	facet  int
	// role is the package's one required part that reads added files.
	role string
	// off is true for a facet the person switched off.
	off bool
}

func (f packageFacet) provider() registration.ProviderFacet { return f.record.Spec.Providers[f.facet] }

// title is the name a person reads for the facet's package: its program's
// package title, else its first engine's name.
func (f packageFacet) title() string {
	if title := packageTitle(f.record.Spec.Program); title != "" {
		return title
	}
	if engines := f.provider().Engines; len(engines) > 0 {
		return engines[0].Name
	}
	return f.provider().Name
}

// installedRegistration reports a registration the installation wrote: an
// engine package's, or one a package took over.
func installedRegistration(r registration.Registration) bool {
	return r.Source == registration.SourceInstallation || r.Source == registration.SourceProductRecord
}

func servesModality(facet registration.ProviderFacet, modality string) bool {
	prefix := "abstraction.inference/" + modality + "@"
	return slices.ContainsFunc(facet.Services, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// readsFormat accepts a part whose manifest formats list format. An empty
// format, one the file did not tell, matches no part.
func readsFormat(format string) func([]string) bool {
	return func(formats []string) bool { return format != "" && slices.Contains(formats, format) }
}

// readsOneOf accepts a part whose manifest formats list one of formats.
func readsOneOf(formats []string) func([]string) bool {
	return func(listed []string) bool {
		return slices.ContainsFunc(formats, func(f string) bool { return f != "" && slices.Contains(listed, f) })
	}
}

// readsAnyFormat accepts a part that lists any format.
func readsAnyFormat(formats []string) bool { return len(formats) > 0 }

// addedFilePart is the role of the part of program's package manifest that
// takes an added file: the one required part, or with no required part the
// one part, whose formats reads accepts.
func addedFilePart(program string, reads func([]string) bool) (string, bool) {
	m := packageManifest(program)
	if m == nil {
		return "", false
	}
	var required, reading []int
	for i, part := range m.Parts {
		if part.Required {
			required = append(required, i)
		}
		if reads(part.Formats) {
			reading = append(reading, i)
		}
	}
	if len(required) == 0 && len(reading) == 1 {
		return m.Parts[reading[0]].Role, true
	}
	if len(required) != 1 || !reads(m.Parts[required[0]].Formats) {
		return "", false
	}
	return m.Parts[required[0]].Role, true
}

// singlePartRole is the role every object of recipe names, when they name
// one.
func singlePartRole(recipe registration.ModelRecipe) (string, bool) {
	if len(recipe.Objects) == 0 {
		return "", false
	}
	role := recipe.Objects[0].Role
	for _, o := range recipe.Objects[1:] {
		if o.Role != role {
			return "", false
		}
	}
	return role, true
}

// packageFacets are the installed facets that list an EngineFact and whose
// package has one required part whose formats reads accepts, and with
// engineID only those that list it.
func packageFacets(records []registration.Registration, engineID, modality string, reads func([]string) bool) []packageFacet {
	var out []packageFacet
	for _, r := range records {
		if !installedRegistration(r) {
			continue
		}
		for i, facet := range r.Spec.Providers {
			if len(facet.Engines) == 0 || !servesModality(facet, modality) {
				continue
			}
			if engineID != "" && !slices.ContainsFunc(facet.Engines, func(e registration.EngineFact) bool { return e.ID == engineID }) {
				continue
			}
			role, ok := addedFilePart(r.Spec.Program, reads)
			if !ok {
				continue
			}
			out = append(out, packageFacet{record: r, facet: i, role: role})
		}
	}
	return out
}

// packageTitleOfEngine is the title of the installed package whose manifest
// lists engineID, else engineID.
func packageTitleOfEngine(records []registration.Registration, engineID string) string {
	for _, r := range records {
		if installedRegistration(r) && packageListsEngine(r.Spec.Program, engineID) {
			if title := packageTitle(r.Spec.Program); title != "" {
				return title
			}
		}
	}
	return engineID
}

type packageHostRequest struct {
	command, engineID, name, store, object, content, format string
	// engineArgs are the person's engine words, which replace the facet's
	// own --engine-arg words when given.
	engineArgs []string
}

// storeLister pages one store of the storage inventory.
type storeLister interface {
	ListStore(store, continuation string, limit int64) (content.InventoryPage, error)
}

// addedObjectFormat is the model format of store/object: the one its name
// carries, else the one its descriptor in the inventory records, else the
// one its weights file's leading bytes state. It is "" when none tells, with
// a log line saying why.
func addedObjectFormat(ctx context.Context, inventory func(context.Context) (storeLister, error), store, object string) string {
	if format := source.FormatOf(object); format != "" {
		return format
	}
	lister, err := inventory(ctx)
	if err != nil {
		log.Printf("models host: the format of %s/%s: %v", store, object, err)
		return ""
	}
	continuation, root := "", ""
	for {
		page, err := lister.ListStore(store, continuation, 256)
		if err != nil || page.Outcome != content.InventoryOutcomePage {
			log.Printf("models host: the format of %s/%s: store inventory %s %v", store, object, page.Outcome.String(), err)
			return ""
		}
		for _, s := range page.Stores {
			if s.Name == store && s.Placement == content.PlacementLocal && s.Domain == "" && filepath.IsAbs(s.Locator) {
				root = s.Locator
			}
		}
		for _, item := range page.Manifests {
			if item.Manifest.ID != object {
				continue
			}
			if format := item.Manifest.Descriptor["format"]; format != "" {
				return format
			}
			if format := leadingFormat(root, item.Manifest); format != "" {
				return format
			}
		}
		if page.Complete || page.Continuation == "" || page.Continuation == continuation {
			log.Printf("models host: the store inventory records no format for %s/%s", store, object)
			return ""
		}
		continuation = page.Continuation
	}
}

// leadingFormat is the format the leading bytes of manifest's weights file
// state, the file below the store's root on this machine; "" when root is
// unknown, the weights are no single file in the store, or the bytes state
// none.
func leadingFormat(root string, manifest content.Manifest) string {
	if root == "" {
		return ""
	}
	for _, e := range manifest.Entries {
		if e.Role != "weights" || e.Locator == "" || strings.Contains(e.Locator, "!/") {
			continue
		}
		locator := filepath.FromSlash(e.Locator)
		if !filepath.IsLocal(locator) {
			continue
		}
		return source.LeadingFormat(filepath.Join(root, locator))
	}
	return ""
}

func readAllRegistrations(ctx context.Context, typed providerRegistrationEditor) ([]registration.Registration, error) {
	var all []registration.Registration
	cursor := ""
	for {
		page, err := typed.Registrations(ctx, cursor, 64)
		if err != nil {
			return nil, err
		}
		if page.Outcome != registration.OutcomePage {
			return nil, fmt.Errorf("registrations: %s: %s", page.Outcome.String(), page.Reason)
		}
		all = append(all, page.Registrations...)
		if page.Cursor == "" {
			return all, nil
		}
		if page.Cursor == cursor {
			return nil, errors.New("registry continuation did not advance")
		}
		cursor = page.Cursor
	}
}

// hostInPackage writes req's model and recipe into the installed package's
// facet.
func hostInPackage(ctx context.Context, typed providerRegistrationEditor, records []registration.Registration, req packageHostRequest, output, diagnostics io.Writer) error {
	mistake := func(sentence string) error {
		return oasetup.WriteMistake(diagnostics, fmt.Errorf("%s: %s", req.command, sentence), fmt.Sprintf("openabstractions %s: %s\n", req.command, sentence))
	}
	candidates := packageFacets(records, req.engineID, packageHostModality, readsFormat(req.format))
	if len(candidates) == 0 {
		log.Printf("%s: no installed engine package reads %s/%s (format %q)", req.command, req.store, req.object, req.format)
	}
	switch {
	case len(candidates) == 0 && req.format == "" && len(packageFacets(records, req.engineID, packageHostModality, readsAnyFormat)) > 0:
		// A package would take the file if its format were known.
		return mistake(fmt.Sprintf("The format of %s/%s isn't recognised.", req.store, req.object))
	case len(candidates) == 0 && req.engineID != "":
		return mistake(fmt.Sprintf("OpenAbstractions for %s serves only the models it offers.", packageTitleOfEngine(records, req.engineID)))
	case len(candidates) == 0:
		return mistake("No installed engine package takes models you add. Install an engine package first.")
	case len(candidates) > 1:
		titles := make([]string, 0, len(candidates))
		for _, c := range candidates {
			titles = append(titles, "OpenAbstractions for "+c.title())
		}
		return mistake(fmt.Sprintf("Several engine packages take models you add (%s); name one with --engine-id.", strings.Join(titles, ", ")))
	}
	target := candidates[0]
	engine := target.provider().Engines[0].ID
	if req.engineID != "" {
		engine = req.engineID
	}
	// The recipe names the model by its store object; a content pin is a
	// second model object, its digest, beside it.
	objects := []registration.RecipeObject{{Role: target.role, Store: req.store, Object: req.object}}
	if req.content != "" {
		content := strings.ToLower(strings.TrimPrefix(req.content, "sha256:"))
		if !packageContentDigest.MatchString(content) {
			return mistake("--content is a SHA-256 of 64 hexadecimal digits")
		}
		objects = append(objects, registration.RecipeObject{Role: target.role, Digest: "sha256:" + content})
	}
	spec, err := cloneRegistrationSpec(target.record.Spec)
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", req.command, err)}
	}
	facet := &spec.Providers[target.facet]
	hostModelInFacet(facet, engine, req.name, objects...)
	if len(req.engineArgs) > 0 {
		facet.Arguments = withEngineArgs(facet.Arguments, packageDeclaredArguments(spec.Program, facet.Name), req.engineArgs)
		if reason := packageRefusesWords(ctx, target.record, *facet); reason != "" {
			return mistake(fmt.Sprintf("OpenAbstractions for %s does not take these engine words: %s", target.title(), reason))
		}
	}
	encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, spec)
	if err != nil || len(encoded) > packageRecordBound || len(facet.Models) > 64 || len(facet.Recipes) > 64 {
		return refusal(req.command, "invalid", fmt.Sprintf("OpenAbstractions for %s holds as many models as it can; remove one first.", target.title()))
	}
	return replacePackageRecord(ctx, typed, target, *spec, req.command, output, fmt.Sprintf("hosted %s as %s in OpenAbstractions for %s", req.store+"/"+req.object, req.name, target.title()))
}

// unhostFromPackage removes the model whose recipe names store/object, and
// its recipe, from the installed facet that holds it. It reports false when
// no installed facet holds the object.
func unhostFromPackage(ctx context.Context, typed providerRegistrationEditor, records []registration.Registration, command, store, object string, output io.Writer) (bool, error) {
	for _, r := range records {
		if !installedRegistration(r) {
			continue
		}
		for i, facet := range r.Spec.Providers {
			probe := cloneProviderFacet(facet)
			if !unhostObjectFromFacet(&probe, store, object) {
				continue
			}
			spec, err := cloneRegistrationSpec(r.Spec)
			if err != nil {
				return true, &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
			}
			spec.Providers[i] = probe
			target := packageFacet{record: r, facet: i}
			return true, replacePackageRecord(ctx, typed, target, *spec, command, output, fmt.Sprintf("unhosted %s/%s", store, object))
		}
	}
	return false, nil
}

func cloneRegistrationSpec(spec registration.RegistrationSpec) (*registration.RegistrationSpec, error) {
	raw, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		return nil, err
	}
	return registration.DecodeRegistrationSpec(raw)
}

// errPackageRevision marks a package edit the registry refused because the
// record changed after it was read.
var errPackageRevision = errors.New("the package record changed after it was read")

// packageEditAttempts is how many reads models host makes of a package that
// the runtime's own pass keeps writing.
const packageEditAttempts = 4

func replacePackageRecord(ctx context.Context, typed providerRegistrationEditor, target packageFacet, spec registration.RegistrationSpec, command string, output io.Writer, done string) error {
	change, err := typed.Replace(ctx, target.record.Revision, spec)
	if err != nil {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	if change.Outcome == registration.OutcomeConflict && change.Reason == "revision" {
		return errors.Join(errPackageRevision, refusal(command, change.Outcome.String(), change.Reason))
	}
	if change.Outcome != registration.OutcomeApplied {
		return refusal(command, change.Outcome.String(), change.Reason)
	}
	_, err = fmt.Fprintln(output, done)
	return err
}

// packageHosted is every model the installed packages' recipes host: the
// recipe's store object, with the digest of a model object beside it as its
// content pin. A pin that names one reviewed catalogue entry carries the
// entry's size, as a 0.9.0 line wrote it; any other pin is listed as it is.
// A recipe pinned by content alone is listed by its digest.
func packageHosted(ctx context.Context, records []registration.Registration) []hostedModel {
	var out []hostedModel
	for _, r := range records {
		if !installedRegistration(r) {
			continue
		}
		for _, facet := range r.Spec.Providers {
			for _, recipe := range facet.Recipes {
				m := hostedModel{Name: recipe.Model}
				if _, ok := singlePartRole(recipe); !ok {
					continue
				}
				for _, o := range recipe.Objects {
					switch {
					case o.Store != "" && m.Store == "":
						m.Store, m.Object = o.Store, o.Object
					case o.Digest != "" && m.Content == "":
						m.Content = o.Digest
					}
				}
				if m.Store == "" && m.Content == "" {
					continue
				}
				if m.Store != "" && m.Content != "" {
					if pinned, err := catalogueContent(ctx, nil, m.Content, ""); err == nil {
						m.Content = pinned
					}
				}
				out = append(out, m)
			}
			_, words := readServeArguments(facet.Arguments)
			for _, m := range words {
				if !slices.ContainsFunc(out, func(o hostedModel) bool { return o.Store == m.Store && o.Object == m.Object }) {
					out = append(out, m)
				}
			}
		}
	}
	return out
}

// withEngineArgs is arguments with the --engine-arg words the person gave
// earlier replaced by words, each passed on unread as --engine-arg=WORD. The
// package's own words, defaults, stay. The package's program hands the words
// to its engine.
func withEngineArgs(arguments, defaults, words []string) []string {
	kept := map[string]int{}
	for _, w := range engineWords(defaults) {
		kept[w]++
	}
	out := make([]string, 0, len(arguments)+len(words))
	for i := 0; i < len(arguments); i++ {
		word, ok := "", false
		switch {
		case arguments[i] == "--engine-arg" && i+1 < len(arguments):
			word, ok = arguments[i+1], true
		case strings.HasPrefix(arguments[i], "--engine-arg="):
			word, ok = strings.TrimPrefix(arguments[i], "--engine-arg="), true
		}
		if !ok {
			out = append(out, arguments[i])
			continue
		}
		if kept[word] > 0 {
			kept[word]--
			out = append(out, arguments[i])
			if arguments[i] == "--engine-arg" {
				out = append(out, arguments[i+1])
			}
		}
		if arguments[i] == "--engine-arg" {
			i++
		}
	}
	for _, w := range words {
		out = append(out, "--engine-arg="+w)
	}
	return out
}

// engineWords are the --engine-arg words of arguments, in order.
func engineWords(arguments []string) []string {
	var out []string
	for i := 0; i < len(arguments); i++ {
		switch {
		case arguments[i] == "--engine-arg" && i+1 < len(arguments):
			i++
			out = append(out, arguments[i])
		case strings.HasPrefix(arguments[i], "--engine-arg="):
			out = append(out, strings.TrimPrefix(arguments[i], "--engine-arg="))
		}
	}
	return out
}

// packageDeclaredArguments are the arguments the declaration.json of the
// package root holding program gives facet, or nil when no root beside or
// above program declares that program and facet.
func packageDeclaredArguments(program, facet string) []string {
	dir := filepath.Dir(program)
	for range 4 {
		if args, ok := rootDeclaredArguments(dir, program, facet); ok {
			return args
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil
}

func rootDeclaredArguments(dir, program, facet string) ([]string, bool) {
	path := filepath.Join(dir, packageDeclarationFile)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	raw, err := readLimited(path, packageDeclarationLimit)
	if err != nil {
		log.Printf("models host: %s cannot be read: %v", path, err)
		return nil, false
	}
	same := func(declared string) bool {
		resolved, err := packageRootProgram(dir, declared)
		return err == nil && identity.SamePathName(resolved, program)
	}
	var f providerFile
	if json.Unmarshal(raw, &f) == nil && f.Version != 0 {
		if f.Declaration.Name == facet && same(f.Declaration.Program) {
			return f.Declaration.Arguments, true
		}
		return nil, false
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil || !same(spec.Program) {
		return nil, false
	}
	for _, p := range spec.Providers {
		if p.Name == facet {
			return p.Arguments, true
		}
	}
	return nil, false
}

// formatOfName is the model format a file name's extension states, or "".
func formatOfName(name string) string {
	return source.FormatOf(name)
}

// packageDeclareRefusal is the line the model server library writes when its
// declare command refuses the line it was given.
const packageDeclareRefusal = "modelhostd declare: "

// packageVerified reports a registration whose image proof the registry
// verified: a signed image.
var packageVerified = func(record registration.Registration) bool {
	return record.Verification == registration.VerificationVerified
}

// packageDeclareRuns reports whether the person's process may run record's
// program to check engine words: the registration is enabled and verified,
// its image is the standing one, and this process runs without elevation.
// Otherwise the provider checks the words when it starts.
func packageDeclareRuns(record registration.Registration) bool {
	switch {
	case record.State != registration.StateEnabled || !packageVerified(record):
		log.Printf("models host: %s is not enabled and verified; its provider checks the engine words when it starts", record.Spec.Program)
		return false
	case installElevated():
		log.Printf("models host: an elevated command runs no package program; %s checks the engine words when it starts", record.Spec.Program)
		return false
	case !standingPackageImage(record.Spec.Program, false):
		log.Printf("models host: %s is not the standing image; its provider checks the engine words when it starts", record.Spec.Program)
		return false
	}
	return true
}

// packageDeclareOutputLimit bounds what the person's process keeps of a
// package program's declare output, and packageReasonLimit the reason it
// shows from it.
const (
	packageDeclareOutputLimit = 64 << 10
	packageReasonLimit        = 1024
)

// packageDeclareWaitDelay is how long a finished declare's output pipes may
// stay open before they are closed.
const packageDeclareWaitDelay = time.Second

// packageDeclareOutput keeps the first packageDeclareOutputLimit bytes
// written to it and drops the rest.
type packageDeclareOutput struct{ b []byte }

func (o *packageDeclareOutput) Write(p []byte) (int, error) {
	if room := packageDeclareOutputLimit - len(o.b); room > 0 {
		o.b = append(o.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (o *packageDeclareOutput) String() string { return string(o.b) }

// plainPackageReason is reason without control characters or invalid
// UTF-8, cut to packageReasonLimit bytes at a character boundary.
func plainPackageReason(reason string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(reason, "") {
		if unicode.IsControl(r) || r == utf8.RuneError {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > packageReasonLimit {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// packageRefusesWords runs the package program's declare command over the
// facet's arguments and returns the reason it gives for refusing them, or "".
// A program that may not run here, cannot run, or answers in no words of the
// model server library, refuses nothing; its provider reads the words when it
// starts.
func packageRefusesWords(ctx context.Context, record registration.Registration, facet registration.ProviderFacet) string {
	args := slices.Clone(facet.Arguments)
	if len(args) == 0 || args[0] != "serve" || !packageDeclareRuns(record) {
		return ""
	}
	program := record.Spec.Program
	args[0] = "declare"
	for i, a := range args {
		args[i] = strings.ReplaceAll(a, providerEndpointToken, facet.Endpoint)
	}
	stderr := &packageDeclareOutput{}
	cmd := childproc.Hidden(exec.CommandContext(ctx, program, args...))
	cmd.Stdout, cmd.Stderr = io.Discard, stderr
	// Output pipes a grandchild holds open end with the call's context.
	cmd.WaitDelay = packageDeclareWaitDelay
	err := cmd.Run()
	var exit *exec.ExitError
	if err == nil || !errors.As(err, &exit) {
		if err != nil {
			log.Printf("models host: the engine words were not checked by %s: %v", program, err)
		}
		return ""
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		if reason, ok := strings.CutPrefix(strings.TrimSpace(line), packageDeclareRefusal); ok && strings.Contains(reason, "--engine-arg") {
			return plainPackageReason(reason)
		}
	}
	log.Printf("models host: %s declare exited %d without an engine word refusal", program, exit.ExitCode())
	return ""
}
