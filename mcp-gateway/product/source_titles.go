package product

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// MaxSourceTitle bounds, in runes, a title an app gives itself or a source
// in a question.
const MaxSourceTitle = 40

// SourceRegistrations are the sources apps registered, by source name.
// Unreadable says the registrations could not be read: then no source reads
// as OpenAbstractions' own.
type SourceRegistrations struct {
	Unreadable bool
	ByName     map[string]appSource
	// Shipped are the names OpenAbstractions itself declared.
	Shipped map[string]bool
}

// appSource is one source an app registered: the source's own title and the
// app's manifest title ("" when it cannot be read or is reserved).
// Declarations carry no title today, so Title stays empty until one does.
type appSource struct {
	Title, App string
	// Quoted reads the source by its quoted name; Unknown names no app.
	Quoted, Unknown bool
}

// SourceTitle is the words a person reads for a model server, model registry
// or hosted model service, or "" for the quoted name. A source an app
// registered names its app: "the app <App>", or "<Title> in the app <App>"
// when its own title differs. Only a source no app registered reads by
// OpenAbstractions' shipped lists: the host kind's title, the hosted
// preset's label, then the shipped model titles. Hugging Face is
// OpenAbstractions' own model registry.
func SourceTitle(name string, regs SourceRegistrations) string {
	if name == "" {
		return ""
	}
	if source, held := regs.ByName[name]; held {
		if source.Quoted {
			return ""
		}
		if source.Unknown {
			if title := CleanTitle(source.Title); title != "" {
				return title + " in an unknown app"
			}
			return "\u201c" + name + "\u201d in an unknown app"
		}
		app := CleanTitle(source.App)
		if app == "" {
			return "the app \u201c" + name + "\u201d"
		}
		if title := CleanTitle(source.Title); title != "" && !strings.EqualFold(title, app) {
			return title + " in the app " + app
		}
		return "the app " + app
	}
	lower := strings.ToLower(name)
	if lower == "hf" || lower == "huggingface" {
		return "Hugging Face"
	}
	if regs.Unreadable || !regs.Shipped[name] {
		return ""
	}
	loadHostKindsOnce()
	if title, ok := router.HostKindTitle(name); ok {
		return title
	}
	if preset, ok := hostedcatalogue.Lookup(lower); ok && preset.Label != "" {
		return preset.Label
	}
	engines, resources := ModelTitles()
	if title := resources[lower]; title != "" {
		return title
	}
	return engines[lower]
}

// CleanTitle is a title as one line: control and format characters and
// quote marks dropped, runs of space folded to one, and at most
// MaxSourceTitle runes.
func CleanTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.In(r, unicode.Quotation_Mark):
			return -1
		}
		return r
	}, title)
	title = strings.Join(strings.Fields(title), " ")
	if runes := []rune(title); len(runes) > MaxSourceTitle {
		title = string(runes[:MaxSourceTitle-1]) + "\u2026"
	}
	return title
}

// SourceRegistration is one declared source: its name, the program that
// declared it, and whether OpenAbstractions shipped the declaration. A
// hosted service also carries its declarer word (inference.thrift
// host_declarers) and whether its binding equals its preset exactly.
type SourceRegistration struct {
	Name, Program string
	// DeclaredBy is the program the runtime recorded as the declaration's
	// caller, or a declarer word such as "operator".
	DeclaredBy string
	Shipped    bool
	Hosted     bool
	Exact      bool
	Declarer   string
}

// HostedService reports a hosted binding that equals name's preset exactly.
func HostedService(name string, hosted bool, base, kind, credential string) bool {
	if !hosted {
		return false
	}
	b, err := hostedcatalogue.Select(name)
	return err == nil && b.Base == base && b.Kind == kind && b.Credential == credential
}

// AppTitles finds an app's manifest title by its program or by its
// registration name; either may be nil.
type AppTitles struct {
	ByProgram, ByName func(string) string
	// Listed is the title the list of things to add gives an app id; it
	// names a source the person declared ("operator") by that id.
	Listed func(string) string
	// Remembered is the last title proven for a source name while the
	// same program declares it, kept for a source whose app is gone.
	Remembered func(name, program, declaredBy string) string
}

func (a AppTitles) title(by func(string) string, key string) string {
	if by == nil || key == "" {
		return ""
	}
	title := by(key)
	if appservice.ReservedApplicationTitle(title) {
		return ""
	}
	return title
}

// RegisteredSources is the registrations SourceTitle reads. A hosted
// service the person set up (declarer operator or openabstractions) with its
// exact preset binding reads as OpenAbstractions' own, and with any other
// binding as its quoted name. A hosted service an app declared names that
// app (app:<name>), or an unknown app. Any other source OpenAbstractions did
// not ship names the app whose program declared it. A turned-off declaration
// is left out by the caller. Two declarations of one name that disagree
// leave the app unknown.
func RegisteredSources(sources []SourceRegistration, apps AppTitles) SourceRegistrations {
	out := SourceRegistrations{ByName: map[string]appSource{}, Shipped: map[string]bool{}}
	for _, s := range sources {
		if s.Name == "" {
			continue
		}
		if s.Shipped {
			out.Shipped[s.Name] = true
			continue
		}
		var source appSource
		switch {
		case s.Hosted && (s.Declarer == "operator" || s.Declarer == "openabstractions"):
			if s.Exact {
				out.Shipped[s.Name] = true
				continue
			}
			source = appSource{Quoted: true}
		case s.Hosted:
			if s.Exact {
				if preset, ok := hostedcatalogue.Lookup(strings.ToLower(s.Name)); ok {
					source.Title = preset.Label
				}
			}
			if name, ok := strings.CutPrefix(s.Declarer, "app:"); ok {
				source.App = apps.title(apps.ByName, name)
			}
			source.Unknown = source.App == ""
		default:
			source.App = apps.title(apps.ByProgram, s.Program)
			if source.App == "" && filepath.IsAbs(s.DeclaredBy) {
				source.App = apps.title(apps.ByProgram, s.DeclaredBy)
			}
			if source.App == "" && s.DeclaredBy == "operator" {
				source.App = apps.title(apps.Listed, s.Name)
			}
			if source.App == "" {
				if apps.Remembered != nil {
					if title := apps.Remembered(s.Name, s.Program, s.DeclaredBy); !appservice.ReservedApplicationTitle(title) {
						source.App = title
					}
				}
			}
		}
		if have, ok := out.ByName[s.Name]; ok && have != source {
			source = appSource{Unknown: true}
		}
		out.ByName[s.Name] = source
	}
	return out
}

var hostKindsOnce sync.Once

// loadHostKindsOnce reads the host kinds installed beside this program when
// none are loaded yet. A missing catalogue leaves the other lists.
func loadHostKindsOnce() {
	hostKindsOnce.Do(func() {
		if len(router.HostKinds()) > 0 {
			return
		}
		if self, err := os.Executable(); err == nil {
			_ = router.LoadHostKinds(filepath.Join(filepath.Dir(self), router.HostKindsFile))
		}
	})
}

// HostDeclarer is who set up a host, from its published declared_by: operator
// for a host the person added (AddHost records that word), openabstractions
// for a path own reports as OpenAbstractions' installed runtime or Panel,
// app:<name> for a path that kept registration <name>'s program names (app),
// and app for any other path or word. own and app may be nil.
func HostDeclarer(declaredBy string, own func(path string) bool, app func(path string) string) string {
	switch {
	case declaredBy == "operator":
		return "operator"
	case !filepath.IsAbs(declaredBy):
		return "app"
	case own != nil && own(declaredBy):
		return "openabstractions"
	}
	if app != nil {
		if name := app(declaredBy); name != "" {
			return "app:" + name
		}
	}
	return "app"
}

// OwnHostWriter reports a declarer component that sets hosted services up
// for the person: the Panel and the Presenter. The runtime itself counts
// too; it is no component.
func OwnHostWriter(component string) bool {
	return component == "oa:panel" || component == "oa:presenter"
}
