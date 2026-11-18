package setup

import (
	"runtime"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The kinds of row the page after the installation lists, and the ids of
// the job rows. An integration row's id is ChoiceIntegrationPrefix and its
// app.
const (
	ChoiceIntegration       = "integration"
	ChoiceChat              = "chat"
	ChoicePictures          = "pictures"
	ChoiceIntegrationPrefix = "integration:"
	// ModalityImage is the modality a picture offer serves.
	ModalityImage = "image"
)

// ChoiceRow is one optional part the page after the installation lists and
// adding installs. Bytes is what adding downloads: the engine package when it
// is not installed and the model files not already on this PC. Every
// field is display data; adding derives the row again from its id.
type ChoiceRow struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
	Bytes   int64  `json:"bytes"`
	Ticked  bool   `json:"ticked"`
	License string `json:"license,omitempty"`
	// Key names the facts the row stands on; an update shows the page only
	// for a key the last page did not show.
	Key string `json:"key"`
	// What adding installs: the integration's app, the engine package, the
	// offer's model and engine, and the chat model's reviewed plan.
	App     string `json:"app,omitempty"`
	Package string `json:"package,omitempty"`
	Model   string `json:"model,omitempty"`
	Engine  string `json:"engine,omitempty"`
	PlanID  string `json:"plan_id,omitempty"`
}

// ChoiceAgent is one integration whose agent may be on this PC.
type ChoiceAgent struct {
	App string
	// Title is the agent's own name, such as the one its maker gives it.
	Title     string
	Version   string
	Bytes     int64
	Present   bool
	Installed bool
	// Addable is whether this core can install the integration: the release
	// table pins its package and the list gives it an address.
	Addable bool
	// NeedsClose is whether installing it now waits for the agent to close:
	// its package does not declare that it replaces no file of the agent,
	// and the agent runs.
	NeedsClose bool
}

// ChoiceFacts are the facts of this PC the rows come from. Every fact
// is read before composing, so the page and adding compose the same rows.
type ChoiceFacts struct {
	// Fresh is a first installation: found agents' integrations are ticked.
	Fresh  bool
	Agents []ChoiceAgent
	// Chat is catalog@1 Fit for chat, and ChatPlan the reviewed plan the
	// setup step downloads.
	Chat     *StepFit
	ChatPlan ModelPlan
	// Pool is the memory a model may use on this PC, from Fit.
	Pool int64
	// Families are this PC's graphics families (MachineFamilies); the
	// Pictures row prefers the engine package built for them.
	Families []string
	// Packages are the signed engine catalogue's entries, in its order.
	Packages []CatalogPackage
	// Installed names the engine packages installed with standing.
	Installed map[string]bool
	// Held reports a model file already on this PC by its digest.
	Held func(digest string) bool
	// Beside reports a package archive beside Setup, which installs
	// without a download.
	Beside func(CatalogPackage) bool
	// Fetching reports a model file a running download fetches.
	Fetching func(digest string) bool
	// Adding names the rows an earlier Finish chose that are neither added
	// nor failed; they get no row.
	Adding map[string]bool
}

// ComposeChoices is the page's rows for facts: an integration for each found
// agent whose integration is missing, then Chat and Pictures when this
// computer can run them. A job this PC cannot run, or one already set
// up, has no row. Job rows are never ticked.
func ComposeChoices(f ChoiceFacts) []ChoiceRow {
	var rows []ChoiceRow
	for _, a := range f.Agents {
		if !a.Present || a.Installed || !a.Addable || a.App == "" || f.Adding[ChoiceIntegrationPrefix+a.App] {
			continue
		}
		detail := a.Title + " is on this PC"
		if a.NeedsClose {
			detail = "Close " + a.Title + " completely, then try again."
		}
		rows = append(rows, ChoiceRow{ID: ChoiceIntegrationPrefix + a.App, Kind: ChoiceIntegration,
			Title: "OpenAbstractions for " + a.Title, Detail: detail, Bytes: a.Bytes, Ticked: f.Fresh,
			Key: ChoiceIntegrationPrefix + a.App + "@" + a.Version, App: a.App})
	}
	if row, ok := chatChoice(f); ok {
		rows = append(rows, row)
	}
	if row, ok := picturesChoice(f); ok && !f.Adding[ChoicePictures] {
		rows = append(rows, row)
	}
	return rows
}

// ChoiceByID is the row of rows with id.
func ChoiceByID(rows []ChoiceRow, id string) (ChoiceRow, bool) {
	i := slices.IndexFunc(rows, func(r ChoiceRow) bool { return r.ID == id })
	if i < 0 {
		return ChoiceRow{}, false
	}
	return rows[i], true
}

// ChoiceLicences is the one line that names the licences of rows, "" when
// none carries one.
func ChoiceLicences(rows []ChoiceRow) string {
	var parts []string
	for _, r := range rows {
		if r.License != "" {
			parts = append(parts, r.Detail+": "+r.License)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Licences: " + strings.Join(parts, "; ") + "."
}

// NewChoices are rows unless an update's page would show only keys the last
// page showed; then none.
func NewChoices(rows []ChoiceRow, fresh bool, shown []string) []ChoiceRow {
	if fresh {
		return rows
	}
	for _, r := range rows {
		if !slices.Contains(shown, r.Key) {
			return rows
		}
	}
	return nil
}

// chatChoice is the Chat row: only when Fit's local pick is the model the
// setup step downloads, and the step can install chat's engine package.
func chatChoice(f ChoiceFacts) (ChoiceRow, bool) {
	if f.Chat == nil {
		return ChoiceRow{}, false
	}
	pick := localPick(*f.Chat)
	if pick == nil || pick.Served || !planDownloads(f.ChatPlan, *pick) {
		return ChoiceRow{}, false
	}
	var bytes int64
	pkg, ok := defaultPackageIn(f.Packages, ModalityChat)
	if !ok {
		return ChoiceRow{}, false
	}
	if !f.Installed[pkg.Name] {
		if !packageAddable(f, pkg) {
			return ChoiceRow{}, false
		}
		bytes += pkg.Download.Bytes
	}
	if !f.held(pick.Digest) {
		bytes += pick.DownloadBytes
	}
	license := pick.License
	if license == "" && len(f.ChatPlan.Licenses) > 0 {
		license = f.ChatPlan.Licenses[0]
	}
	return ChoiceRow{ID: ChoiceChat, Kind: ChoiceChat, Title: "Chat", Detail: runsWith(pick.Title, pkg), Bytes: bytes, License: license,
		Key: ChoiceChat + "@" + f.ChatPlan.ID + "@" + pkg.Name + "@" + pkg.Version, Package: pkg.Name, PlanID: f.ChatPlan.ID}, true
}

// picturesChoice is the Pictures row: the first catalogue package, in the
// order of how well its builds fit this PC's graphics card
// (picturePackages), with an image offer without terms that fits the pool,
// and that offer, its first such. A computer that holds every file of an
// engine package's image offer, or downloads the rest of them, already has pictures
// and gets no row.
func picturesChoice(f ChoiceFacts) (ChoiceRow, bool) {
	for _, pkg := range f.Packages {
		for _, offer := range pkg.OffersOf(ModalityImage) {
			if offerHeld(f, offer) {
				return ChoiceRow{}, false
			}
		}
	}
	for _, pkg := range picturePackages(f.Packages, f.Families) {
		installed := f.Installed[pkg.Name]
		if !installed && !packageAddable(f, pkg) {
			continue
		}
		for _, offer := range pkg.OffersOf(ModalityImage) {
			if offer.Terms != "" || len(offer.Files) == 0 || f.Pool <= 0 || product.OfferNeed(offer) > f.Pool {
				continue
			}
			var bytes int64
			if !installed {
				bytes += pkg.Download.Bytes
			}
			for _, file := range offer.Files {
				if !f.held(file.Artifact.Digest) {
					bytes += file.Artifact.Size
				}
			}
			title := offer.Title
			if title == "" {
				title = offer.Model
			}
			return ChoiceRow{ID: ChoicePictures, Kind: ChoicePictures, Title: "Pictures", Detail: runsWith(title, pkg), Bytes: bytes,
				License: offer.License, Key: ChoicePictures + "@" + pkg.Name + "@" + pkg.Version + "@" + offer.Model,
				Package: pkg.Name, Model: offer.Model, Engine: offer.Engine}, true
		}
	}
	return ChoiceRow{}, false
}

// picturePackages are packages ordered by the rank of their builds for this
// computer (product.PictureBuildRank), catalogue order breaking ties. A
// package whose every build for this platform names graphics families this
// computer lacks runs nowhere here and is left out. A package with no
// manifest in the catalogue keeps its place among the unranked.
func picturePackages(packages []CatalogPackage, families []string) []CatalogPackage {
	type ranked struct {
		pkg  CatalogPackage
		rank int
	}
	var out []ranked
	for _, pkg := range packages {
		m, ok := product.CatalogEnginePackage(pkg.Name)
		if !ok {
			out = append(out, ranked{pkg, 3})
			continue
		}
		rank := product.PictureBuildRank(m.Builds, runtime.GOOS, runtime.GOARCH, families)
		if rank != 0 && slices.ContainsFunc(m.Builds, func(b engine.EngineBuild) bool { return len(b.Targets) > 0 }) &&
			!slices.ContainsFunc(m.Builds, func(b engine.EngineBuild) bool { return len(b.Targets) == 0 }) {
			continue
		}
		out = append(out, ranked{pkg, rank})
	}
	slices.SortStableFunc(out, func(a, b ranked) int { return a.rank - b.rank })
	result := make([]CatalogPackage, len(out))
	for i, r := range out {
		result[i] = r.pkg
	}
	return result
}

// runsWith is a job row's words: the model and the engine package that runs
// it, by the package's catalogue title.
func runsWith(model string, pkg CatalogPackage) string {
	return model + ", runs with " + pkg.EngineName()
}

// EngineName is the engine's name a person reads: the package's catalogue
// title after "OpenAbstractions for ".
func (p CatalogPackage) EngineName() string {
	return strings.TrimPrefix(p.Title, "OpenAbstractions for ")
}

func (f ChoiceFacts) held(digest string) bool {
	return digest != "" && f.Held != nil && f.Held(digest)
}

func offerHeld(f ChoiceFacts, offer registration.ModelOffer) bool {
	if len(offer.Files) == 0 {
		return false
	}
	for _, file := range offer.Files {
		digest := file.Artifact.Digest
		if !f.held(digest) && (digest == "" || f.Fetching == nil || !f.Fetching(digest)) {
			return false
		}
	}
	return true
}

// packageAddable is whether engine install can supply pkg: the catalogue
// gives it an address, or its archive lies beside Setup.
func packageAddable(f ChoiceFacts, pkg CatalogPackage) bool {
	return pkg.Download.URL != "" || f.Beside != nil && f.Beside(pkg)
}

// defaultPackageIn is the one entry of packages whose default_for names
// modality.
func defaultPackageIn(packages []CatalogPackage, modality string) (CatalogPackage, bool) {
	var found []CatalogPackage
	for _, p := range packages {
		if slices.Contains(p.DefaultFor, modality) {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		return CatalogPackage{}, false
	}
	return found[0], true
}

// CatalogPackages are the signed engine catalogue's entries, in its order.
func CatalogPackages() []CatalogPackage { return catalogPackages() }
