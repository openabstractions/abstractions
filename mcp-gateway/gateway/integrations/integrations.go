// Package integrations reads the integration catalogue, integrations.json. The catalogue lists the integrations
// OpenAbstractions knows: the name each entry's package registers, which
// stays protected for an image that package placed, and what Setup offers. It grants no right, enrollment
// or Keep. Which apps are agents now is the registry's answer.
//
// The document is compiled into the signed runtime images, so the copy every
// reader holds carries the image's signature. installer/integrations/ holds
// the shipped source; a test keeps the two equal.
package integrations

import (
	_ "embed"
	"log"
	"runtime"
	"strings"
	"sync"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

//go:embed integrations.json
var document []byte

// Integration is one catalogue entry.
type Integration = applications.Integration

var (
	loadOnce  sync.Once
	loaded    []Integration
	receivers map[string]int
	readable  bool
)

// All returns the catalogue entries in catalogue order. A document that does
// not decode yields no entries and one log line, and Readable reports false.
func All() []Integration {
	loadOnce.Do(load)
	out := make([]Integration, len(loaded))
	copy(out, loaded)
	return out
}

// parse also builds the receiver words: each entry's title and name. A word
// another entry already claims could take messages addressed to that app,
// and it is dropped with a log line. Further words a person uses for an
// agent come from its application manifest, which the runtime reads, and
// from the words an earlier release's catalogue held (formerReceiverWords).
func load() {
	loaded, receivers = parse(document)
	readable = receivers != nil
}

// Readable reports whether the compiled catalogue decoded. While it is false
// the catalogue vouches for no name: serve refuses every self-registration
// and the operator path keeps working.
// A test decodes the compiled document at build time.
func Readable() bool {
	loadOnce.Do(load)
	return readable
}

func parse(raw []byte) ([]Integration, map[string]int) {
	doc, err := applications.DecodeIntegrations(raw)
	if err != nil {
		log.Printf("integrations: catalogue unreadable: %v", err)
		return nil, nil
	}
	words := map[string]int{}
	seen := map[string]bool{}
	out := make([]Integration, 0, len(doc.Integrations))
	for _, e := range doc.Integrations {
		if e.Name == "" || seen[e.Name] {
			log.Printf("integrations: entry %q skipped: empty or repeated name", e.Name)
			continue
		}
		if e.Application != "" && seen["\x00"+e.Application] {
			log.Printf("integrations: entry %q skipped: application %q is another entry's", e.Name, e.Application)
			continue
		}
		seen[e.Name] = true
		if e.Application != "" {
			seen["\x00"+e.Application] = true
		}
		for _, word := range []string{e.Title, e.Name} {
			if i, claimed := words[word]; claimed && i != len(out) || word == "" {
				log.Printf("integrations: %s receiver word %q dropped: it could name another app", e.Name, word)
				continue
			}
			words[word] = len(out)
		}
		out = append(out, e)
	}
	for word, name := range formerReceiverWords {
		for i, e := range out {
			if _, claimed := words[word]; !claimed && e.Name == name {
				words[word] = i
			}
		}
	}
	return out, words
}

// Named returns the entry whose name is name.
func Named(name string) (Integration, bool) {
	for _, e := range All() {
		if e.Name == name {
			return e, true
		}
	}
	return Integration{}, false
}

// HelperBase is the name the entry's package registers: the helper's routing
// label and inbox name, the same on every platform.
func HelperBase(e Integration, _ string) string { return e.Application }

// HelperImage is the file name of the entry's helper image on platform: the
// registered name, with .exe on Windows. An entry without a registered name
// has none.
func HelperImage(e Integration, platform string) string {
	if e.Application == "" || platform != "windows" {
		return e.Application
	}
	return e.Application + ".exe"
}

// ForHelper returns the entry whose helper base on this platform is base.
func ForHelper(base string) (Integration, bool) { return forHelper(base, runtime.GOOS) }

func forHelper(base, platform string) (Integration, bool) {
	if base == "" {
		return Integration{}, false
	}
	for _, e := range All() {
		if HelperBase(e, platform) == base {
			return e, true
		}
	}
	return Integration{}, false
}

// ForHelperFile returns the entry whose helper image file name is leaf, by
// the platform's file-name rule.
func ForHelperFile(leaf, platform string) (Integration, bool) {
	for _, e := range All() {
		file := HelperImage(e, platform)
		if file == "" {
			continue
		}
		if (platform == "windows" && identity.SamePathName(leaf, file)) || (platform != "windows" && leaf == file) {
			return e, true
		}
	}
	return Integration{}, false
}

// Receiver translates a person's label for an agent (its title or name) into
// the entry. It translates display words only.
func Receiver(label string) (Integration, bool) {
	label = strings.TrimSpace(label)
	if label == "" {
		return Integration{}, false
	}
	all := All()
	if i, ok := receivers[label]; ok {
		return all[i], true
	}
	return Integration{}, false
}

// Helpers lists the catalogue's helper bases on this platform in catalogue
// order.
func Helpers() []string { return helpers(runtime.GOOS) }

func helpers(platform string) []string {
	all := All()
	out := make([]string, 0, len(all))
	for _, e := range all {
		if base := HelperBase(e, platform); base != "" {
			out = append(out, base)
		}
	}
	return out
}

// HelperOf is the helper base of the entry named name on this platform, or
// empty for a name outside the catalogue.
func HelperOf(name string) string {
	e, ok := Named(name)
	if !ok {
		return ""
	}
	return HelperBase(e, runtime.GOOS)
}

// NameOf is the declaration name of the entry whose helper base is base, or
// empty. Routing labels and generation suffixes stay separate.
func NameOf(base string) string {
	e, _ := ForHelper(base)
	return e.Name
}

// TitleOf names the agent whose helper base is base and reports whether base
// is a catalogue helper base.
func TitleOf(base string) (string, bool) {
	e, ok := ForHelper(base)
	return e.Title, ok
}

// ReceiverOf translates a person's label for an agent into its helper base
// and returns any other label unchanged. It translates display labels only;
// native enrollment, authorization and live inbox lookup remain the
// receiving service's authority.
func ReceiverOf(label string) string {
	if e, ok := Receiver(label); ok {
		if base := HelperBase(e, runtime.GOOS); base != "" {
			return base
		}
	}
	return label
}

// Family classifies a private routing label: a helper base, or on systems
// that publish versioned helper images, a helper base followed by "-" and
// 32 lowercase hex digits. Callers keep the exact label for every
// authorization, inbox and enrollment operation.
func Family(application string) string { return FamilyOn(application, runtime.GOOS) }

// FamilyOn is Family under platform's helper names and image rule.
func FamilyOn(application, platform string) string {
	versioned := platform == "darwin" || platform == "linux"
	for _, base := range helpers(platform) {
		if application == base {
			return base
		}
		if versioned && strings.HasPrefix(application, base+"-") && lowerHex(strings.TrimPrefix(application, base+"-"), 32) {
			return base
		}
	}
	return ""
}

func lowerHex(text string, digits int) bool {
	return len(text) == digits && strings.Trim(text, "0123456789abcdef") == ""
}

// Names lends the catalogue to the gateway library as its agent names
// (gateway.AgentNames): titles in catalogue order and helper titles.
type Names struct{}

func (Names) AgentTitles() []string {
	all := All()
	titles := make([]string, 0, len(all))
	for _, e := range all {
		if HelperBase(e, runtime.GOOS) != "" {
			titles = append(titles, e.Title)
		}
	}
	return titles
}

func (Names) AgentTitle(app string) (string, bool) { return TitleOf(Family(app)) }

// AdmittedTitle is the catalogue title of the integration that a registered
// application belongs to, read from the name the registry holds and its
// program. The registry binds an entry name or a helper family name only to
// an image this runtime trusts as that integration's own (serve's
// protectedNameAdmits), so the held name vouches for the title. A helper
// family name counts only with its own image file as program, so a program
// holding another file name reads as itself. Every other name reports false.
func AdmittedTitle(name, program string) (string, bool) {
	if name == "" {
		return "", false
	}
	if e, ok := Named(name); ok {
		return e.Title, e.Title != ""
	}
	base := Family(name)
	if base == "" {
		return "", false
	}
	leaf := program[strings.LastIndexAny(program, `/\`)+1:]
	if runtime.GOOS == "windows" {
		if len(leaf) <= 4 || !strings.EqualFold(leaf[len(leaf)-4:], ".exe") || !strings.EqualFold(leaf[:len(leaf)-4], name) {
			return "", false
		}
	} else if leaf != name || name != base {
		// A versioned image file carries its whole digest, and Setup's
		// registration of it holds the routing label: a file named as the
		// label is no helper image.
		return "", false
	}
	e, _ := ForHelper(base)
	return e.Title, e.Title != ""
}

// OwnTitle reports whether title, registered under name for program, is the
// title of that OpenAbstractions integration: name is admitted
// (AdmittedTitle) and title reads "OpenAbstractions for <App>"
// (appservice.IntegrationTitle). Registration, display titles, the Panel and
// the gateway decide by it which title that reads as OpenAbstractions an app
// may carry. It decides display words only; rights go by program identity.
func OwnTitle(name, program, title string) bool {
	app, ok := AdmittedTitle(name, program)
	return ok && appservice.IntegrationTitle(title, app)
}

// TitleFactsOf is appservice.TitleFactsOf with the Integration fact read from
// d's registered name (AdmittedTitle) and every catalogue title among the
// TakenTitles.
func TitleFactsOf(d wire.ApplicationDescriptor, all []wire.ApplicationDescriptor, publisher func(program string) string) appservice.TitleFacts {
	facts := appservice.TitleFactsOf(d, all, publisher)
	facts.Integration, _ = AdmittedTitle(d.Name, d.Program)
	for _, e := range All() {
		if e.Title != "" {
			facts.TakenTitles = append(facts.TakenTitles, e.Title)
		}
	}
	return facts
}
