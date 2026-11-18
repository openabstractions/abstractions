// Package integrations reads the integration catalogue, integrations.json. The catalogue lists the integrations
// OpenAbstractions knows: which names are protected, which helper images may
// register themselves, and what Setup offers. It grants no right, enrollment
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

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/manifest"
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

// parse also builds the receiver words: each entry's title and labels. A
// word shaped as an application name translates only to its own entry's
// name, and a word goes to the first entry that claims it. Any other word
// could take messages addressed to another app, and it is dropped with a log
// line.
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
		seen[e.Name] = true
		labels := e.Labels
		e.Labels = nil
		for i, word := range append([]string{e.Title}, labels...) {
			_, claimed := words[word]
			if claimed || word == "" || word != e.Name && manifest.ValidName(word) {
				log.Printf("integrations: %s receiver word %q dropped: it could name another app", e.Name, word)
				continue
			}
			words[word] = len(out)
			if i > 0 {
				e.Labels = append(e.Labels, word)
			}
		}
		out = append(out, e)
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

// FormerStartProfileOf is the start profile an earlier release stored for
// application, an app's declaration name or its helper's routing label, and
// reports whether its catalogue entry names one.
func FormerStartProfileOf(application string) (applications.FormerStartProfile, bool) {
	e, ok := Named(application)
	if !ok {
		e, ok = ForHelper(Family(application))
	}
	if !ok || e.FormerStartProfile == nil {
		return applications.FormerStartProfile{}, false
	}
	return *e.FormerStartProfile, true
}

// FormerStartProfileNames are the names of every start profile an earlier
// release stored, in catalogue order.
func FormerStartProfileNames() []string {
	var out []string
	for _, e := range All() {
		if e.FormerStartProfile != nil {
			out = append(out, e.FormerStartProfile.Name)
		}
	}
	return out
}

// HelperBase is the entry's helper image name without an executable suffix
// on platform: the helper's routing label and inbox name.
func HelperBase(e Integration, platform string) string {
	file := e.HelperImages[platform]
	if platform == "windows" && len(file) > 4 && strings.EqualFold(file[len(file)-4:], ".exe") {
		return file[:len(file)-4]
	}
	return file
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
		file := e.HelperImages[platform]
		if file == "" {
			continue
		}
		if (platform == "windows" && identity.SamePathName(leaf, file)) || (platform != "windows" && leaf == file) {
			return e, true
		}
	}
	return Integration{}, false
}

// Receiver translates a person's label for an agent (its title or one of its
// labels) into the entry. It translates display words only.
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
// (gateway.AgentNames): titles in catalogue order, receiver labels and
// helper titles.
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

func (Names) AgentReceiver(label string) string { return ReceiverOf(label) }

func (Names) AgentTitle(app string) (string, bool) { return TitleOf(Family(app)) }
