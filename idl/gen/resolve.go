package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Typed resolution (rulings 2026-11-24 generated-only-2, 1): one resolve
// call per service, named from its wire_name, sending the caller's scope and
// any when the caller gives none.
//
// The words of abstraction.<capability>/<profile>@<n> are the capability
// word, the profile's hyphen-separated words, then v<n> when n > 1. S1 writes
// a profile equal to the capability word once; S2 drops facade from the
// facade's own services. A name row of idl/sdk_names.tsv replaces the words.

// resolveSkipped are reached without resolution: the resolver itself, the
// caller observation at its endpoint, and the description every endpoint answers.
var resolveSkipped = map[string]bool{
	"abstraction.facade/resolver@1": true,
	"abstraction.facade/caller@1":   true,
	"abstraction.facade/endpoint@1": true,
	"abstraction.facade/endpoint@2": true,
}

var wireNameParts = regexp.MustCompile(`^abstraction\.([a-z][a-z0-9]*)/([a-z][a-z0-9]*(?:-[a-z][a-z0-9]*)*)@([1-9][0-9]*)$`)

func resolveWireParts(wire string) (capability, profile string, version int, err error) {
	m := wireNameParts.FindStringSubmatch(wire)
	if m == nil {
		return "", "", 0, fmt.Errorf("wire name %q is not abstraction.<capability>/<profile>@<n>", wire)
	}
	n, err := strconv.Atoi(m[3])
	if err != nil {
		return "", "", 0, fmt.Errorf("wire name %q: %w", wire, err)
	}
	return m[1], m[2], n, nil
}

// derivedWords are the lower-case words a wire name gives without a name row.
func derivedWords(wire string) ([]string, error) {
	capability, profile, version, err := resolveWireParts(wire)
	if err != nil {
		return nil, err
	}
	var words []string
	if capability != "facade" {
		words = append(words, capability)
	}
	if profile != capability {
		words = append(words, strings.Split(profile, "-")...)
	}
	if version > 1 {
		words = append(words, "v"+strconv.Itoa(version))
	}
	return words, nil
}

var baseWord = regexp.MustCompile(`[A-Z][a-z0-9]*`)

// resolved is one covered service of a definition.
type resolved struct {
	Def        *Definition
	Path       string // the definition's file
	Svc        Service
	Capability string // abstraction.<capability>
	Words      map[string][]string
	WaitMax    int64    // the largest wait_ms upper bound of its methods; 0 without one
	Unbounded  []string // methods whose wait_ms declares no range and has no published bound
}

// resolveWaitBounds are the wait_ms bounds of published methods that state
// them in prose, a contract rule or a hand-written client only: a range
// annotation would add bad_value decoding to a published codec (CONV-V1). A
// resolver returning the generated client binds the call budget plus the
// bound, the 35 s the removed hand-written wrappers set.
var resolveWaitBounds = map[string]string{
	"abstraction.facade/registry@1 Observe":          "0..30000",
	"abstraction.facade/registry@2 Observe":          "0..30000",
	"abstraction.facade/registry@2 ObservePinned":    "0..30000",
	"abstraction.facade/machines@1 Observe":          "0..30000",
	"abstraction.facade/applications@2 Observe":      "0..30000",
	"abstraction.storage/inventory-source@1 Observe": "0..30000",
	"abstraction.storage/content-changes@1 Observe":  "0..30000",
	"abstraction.asks/application@1 Observe":         "0..30000",  // ASK-W1
	"abstraction.asks/application@2 Observe":         "0..30000",  // ASK-W1
	"abstraction.asks/permission@1 Observe":          "0..30000",  // ASK-W1
	"abstraction.asks/notification@1 Observe":        "0..30000",  // ASK-W1
	"abstraction.credentials/manager@1 Store":        "0..120000", // its doc
	"abstraction.credentials/manager@1 Rotate":       "0..120000", // Store's
	"abstraction.config/observer@1 Observe":          "0..30000",
	"abstraction.inference/chat@1 Observe":           "0..30000",
	"abstraction.inference/chat@2 Observe":           "0..30000", // chat@1's DeltaPage
	"abstraction.inference/transcription@1 Observe":  "0..30000", // the shared operation wait
	"abstraction.inference/speech@1 Observe":         "0..30000", // the shared operation wait
	"abstraction.inference/live@1 Observe":           "0..30000", // the shared operation wait
	"abstraction.inference/image@1 Observe":          "0..30000", // the shared operation wait
	"abstraction.inference/image@2 Observe":          "0..30000", // the shared operation wait
	"abstraction.logging/observer@1 Observe":         "0..30000",
	"abstraction.logging/observer@2 Observe":         "0..30000",
	"abstraction.logging/reader@2 ReadMemory":        "0..30000",
	"abstraction.resource/leases@1 Acquire":          "0..120000",
	"abstraction.resource/leases@1 Observe":          "0..30000",
	"abstraction.router/router@1 ObserveOffer":       "0..30000",
}

func (r resolved) words(lang string) []string { return r.Words[lang] }

func pascalWords(words []string) string {
	var b strings.Builder
	for _, w := range words {
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	return b.String()
}

func snakeWords(words []string) string { return strings.Join(words, "_") }

// resolverName is the language's spelling of the service's resolve call.
func resolverName(lang string, r resolved) string {
	w := r.words(lang)
	switch lang {
	case "go":
		return "Resolve" + pascalWords(w)
	case "javascript":
		return "resolve" + pascalWords(w)
	}
	return "resolve_" + snakeWords(w)
}

// contractName is the language's spelling of the service's contract identity.
func contractName(lang string, r resolved) string {
	w := r.words(lang)
	switch lang {
	case "go":
		return pascalWords(w) + "Contract"
	case "cpp":
		return "k" + pascalWords(w) + "Contract"
	case "javascript":
		p := pascalWords(w)
		return strings.ToLower(p[:1]) + p[1:] + "Contract"
	}
	return strings.ToUpper(snakeWords(w)) + "_CONTRACT"
}

// resolveServices are the covered services of def in declaration order.
func resolveServices(def *Definition, path string, names *sdkNames) ([]resolved, error) {
	var out []resolved
	for _, svc := range def.Services {
		if resolveSkipped[svc.WireName] {
			continue
		}
		capability, _, _, err := resolveWireParts(svc.WireName)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc.Name, err)
		}
		derived, err := derivedWords(svc.WireName)
		if err != nil {
			return nil, err
		}
		r := resolved{Def: def, Path: path, Svc: svc, Capability: "abstraction." + capability, Words: map[string][]string{}}
		for lang := range sdkNameLanguages {
			r.Words[lang] = derived
			if v, ok := names.value(svc.WireName, lang, "name"); ok {
				var words []string
				for _, w := range baseWord.FindAllString(v, -1) {
					words = append(words, strings.ToLower(w))
				}
				r.Words[lang] = words
			}
		}
		for _, m := range svc.Methods {
			for _, f := range m.Args {
				if f.Name != "wait_ms" {
					continue
				}
				spec, ok := f.Ann["range"]
				if !ok {
					spec, ok = resolveWaitBounds[svc.WireName+" "+m.Name]
				}
				if !ok {
					r.Unbounded = append(r.Unbounded, m.Name)
					continue
				}
				if i := strings.Index(spec, ".."); i >= 0 {
					if max, err := strconv.ParseInt(strings.TrimSpace(spec[i+2:]), 10, 64); err == nil && max > r.WaitMax {
						r.WaitMax = max
					}
				}
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// checkResolveNames refuses two services whose names in lang differ only in
// case, or a name the language's resolver core already spends.
func checkResolveNames(lang string, rs []resolved, reserved ...string) error {
	seen := map[string]string{}
	for _, n := range reserved {
		seen[strings.ToLower(n)] = "the resolver core"
	}
	for _, r := range rs {
		for _, n := range []string{resolverName(lang, r), contractName(lang, r)} {
			if owner, ok := seen[strings.ToLower(n)]; ok {
				return fmt.Errorf("%s: %s of %s collides with %s", lang, n, r.Svc.WireName, owner)
			}
			seen[strings.ToLower(n)] = r.Svc.WireName
		}
	}
	return nil
}

// resolveSet loads the definitions a resolve-only aggregate covers: the
// definition named on the command line first, then each --resolve-from in order.
func resolveSet(lang, root string, main *Definition, mainPath string, from []string, names *sdkNames) ([]resolved, error) {
	mainPath, err := filepath.Abs(mainPath)
	if err != nil {
		return nil, err
	}
	all, err := resolveServices(main, mainPath, names)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", mainPath, err)
	}
	for _, rel := range from {
		path := filepath.Join(root, filepath.FromSlash(rel))
		def, err := loadDefinition(path)
		if err != nil {
			return nil, fmt.Errorf("--resolve-from %s: %w", rel, err)
		}
		rs, err := resolveServices(def, path, names)
		if err != nil {
			return nil, fmt.Errorf("--resolve-from %s: %w", rel, err)
		}
		all = append(all, rs...)
	}
	known := map[string]bool{}
	for _, r := range all {
		if known[r.Svc.WireName] {
			return nil, fmt.Errorf("%s is covered twice", r.Svc.WireName)
		}
		known[r.Svc.WireName] = true
	}
	// An aggregate covers every service of its language, so a row of that
	// language naming no covered service is a mistake; a Rust crate covers
	// one definition, and the aggregates check the others.
	if lang != "rust" {
		if err := names.checkKnown(lang, known); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// repoRoot is the repository holding definition: the directory with go.work.
func repoRoot(definition string) (string, error) {
	dir, err := filepath.Abs(filepath.Dir(definition))
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("typed resolution requires a repository go.work above %s", definition)
		}
		dir = parent
	}
}

// flatPackage is the definition's directory below openabstractions-flat,
// such as abstraction-logging.
func flatPackage(root, path string) (string, error) {
	rel, err := filepath.Rel(filepath.Join(root, "openabstractions-flat"), filepath.Dir(path))
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%s is outside openabstractions-flat", path)
	}
	return filepath.ToSlash(rel), nil
}

// firstSentence is the first sentence of a service doc, for a resolver's comment.
func firstSentence(doc string) string {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return ""
	}
	if strings.HasPrefix(doc, "[") {
		// [Sink](link). A sink for ... : keep the prose after the link.
		if i := strings.Index(doc, "). "); i >= 0 {
			doc = doc[i+3:]
		}
	}
	if i := strings.Index(doc, ". "); i >= 0 {
		doc = doc[:i+1]
	}
	if !strings.HasSuffix(doc, ".") {
		doc += "."
	}
	return doc
}

// waitBound refuses a resolver returning lang's generated client for a service
// whose wait_ms has no bound: the binding takes the call budget plus the
// largest bound (RULINGS-2026-11-24-generated-only-2.md, 1, "Transport budgets").
func waitBound(lang string, r resolved) error {
	if len(r.Unbounded) > 0 {
		return fmt.Errorf("%s %s %s: wait_ms declares no range, and a resolver returning the generated client binds the call budget plus the largest bound; declare a range or add the published bound to resolveWaitBounds", lang, r.Svc.WireName, strings.Join(r.Unbounded, ", "))
	}
	return nil
}
