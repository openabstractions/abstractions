package setup

import (
	"encoding/json"
	"slices"
	"testing"

	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// The page's rows over recorded PCs, from the signed engine catalogue this
// build carries: found agents ticked on a fresh installation, Chat only when
// Fit's pick is the model the step downloads, Pictures from the first image
// offer without terms that fits, sizes with held files subtracted, and no row
// for a job this PC cannot run or an unsigned preview cannot add.
func TestChoicesOverRecordedPCs(t *testing.T) {
	packages := CatalogPackages()
	plan := CodingModelPlan()
	if len(plan.Assets) != 1 {
		t.Fatalf("the catalogue's coding plan has %d files", len(plan.Assets))
	}
	chatPkg, ok := defaultPackageIn(packages, ModalityChat)
	if !ok {
		t.Fatal("the catalogue names no chat package")
	}
	digest := "sha256:" + plan.Assets[0].Download.SHA256
	pick := func(served bool) *StepFit {
		return &StepFit{PoolBytes: 120 << 30, Pick: &StepPick{Title: plan.Title, Family: "qwen4", Digest: digest,
			DownloadBytes: plan.DownloadBytes, License: "Apache-2.0", Served: served}}
	}
	agents := []ChoiceAgent{
		{App: "claude", Title: "Claude", Version: "0.9.1", Bytes: 14 << 20, Present: true, Addable: true},
		{App: "codex", Title: "Codex", Version: "0.9.1", Bytes: 15 << 20, Present: true, Installed: true, Addable: true},
		{App: "opencode", Title: "OpenCode", Version: "0.9.1", Bytes: 18 << 20, Present: false, Addable: true},
	}
	var pictureFiles int64
	var pictureModel string
	var picturePkg CatalogPackage
	for _, p := range packages {
		for _, o := range p.OffersOf(ModalityImage) {
			if o.Terms == "" && pictureModel == "" {
				pictureModel, picturePkg = o.Model, p
				for _, f := range o.Files {
					pictureFiles += f.Artifact.Size
				}
			}
		}
	}
	if pictureModel == "" {
		t.Fatal("the catalogue offers no image model without terms")
	}
	unsigned := func() []CatalogPackage {
		out := slices.Clone(packages)
		for i := range out {
			out[i].Download.URL = ""
		}
		return out
	}()
	cases := []struct {
		name  string
		facts ChoiceFacts
		want  map[string]int64
		tick  []string
	}{
		{"large memory, three agents, fresh", ChoiceFacts{Fresh: true, Agents: agents, Chat: pick(false), ChatPlan: plan, Pool: 120 << 30, Packages: packages},
			map[string]int64{"integration:claude": 14 << 20, ChoiceChat: chatPkg.Download.Bytes + plan.DownloadBytes, ChoicePictures: picturePkg.Download.Bytes + pictureFiles},
			[]string{"integration:claude"}},
		{"same PC, an update", ChoiceFacts{Agents: agents, Chat: pick(false), ChatPlan: plan, Pool: 120 << 30, Packages: packages},
			map[string]int64{"integration:claude": 14 << 20, ChoiceChat: chatPkg.Download.Bytes + plan.DownloadBytes, ChoicePictures: picturePkg.Download.Bytes + pictureFiles},
			nil},
		{"8 GB card, no agent", ChoiceFacts{Fresh: true, Chat: &StepFit{PoolBytes: 8 << 30}, ChatPlan: plan, Pool: 8 << 30, Packages: packages},
			map[string]int64{}, nil},
		{"another model fits than the step downloads", ChoiceFacts{Fresh: true, Chat: &StepFit{PoolBytes: 30 << 30, Pick: &StepPick{Title: "Other", Digest: "sha256:00", DownloadBytes: 1}},
			ChatPlan: plan, Pool: 30 << 30, Packages: packages},
			map[string]int64{ChoicePictures: picturePkg.Download.Bytes + pictureFiles}, nil},
		{"chat served by a found host", ChoiceFacts{Fresh: true, Chat: pick(true), ChatPlan: plan, Pool: 120 << 30, Packages: packages,
			Installed: map[string]bool{picturePkg.Name: true}, Held: func(string) bool { return true }},
			map[string]int64{}, nil},
		{"update from 0.9.0 with the model and engine on disk", ChoiceFacts{Chat: pick(false), ChatPlan: plan, Pool: 120 << 30, Packages: packages,
			Installed: map[string]bool{chatPkg.Name: true}, Held: func(d string) bool { return d == digest }},
			map[string]int64{ChoiceChat: 0, ChoicePictures: picturePkg.Download.Bytes + pictureFiles}, nil},
		{"unsigned preview without addresses", ChoiceFacts{Fresh: true, Agents: agents, Chat: pick(false), ChatPlan: plan, Pool: 120 << 30, Packages: unsigned},
			map[string]int64{"integration:claude": 14 << 20}, []string{"integration:claude"}},
		{"unsigned preview with the packages beside Setup", ChoiceFacts{Chat: pick(false), ChatPlan: plan, Pool: 120 << 30, Packages: unsigned,
			Beside: func(CatalogPackage) bool { return true }},
			map[string]int64{ChoiceChat: chatPkg.Download.Bytes + plan.DownloadBytes, ChoicePictures: picturePkg.Download.Bytes + pictureFiles}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rows := ComposeChoices(c.facts)
			got := map[string]int64{}
			var ticked []string
			for _, r := range rows {
				got[r.ID] = r.Bytes
				if r.Ticked {
					ticked = append(ticked, r.ID)
				}
				if r.Kind == ChoicePictures && (r.Model != pictureModel || r.Package != picturePkg.Name) {
					t.Errorf("the Pictures row names %s from %s; adding installs %s from %s", r.Model, r.Package, pictureModel, picturePkg.Name)
				}
				if r.Kind == ChoiceChat && (r.PlanID != plan.ID || r.Detail != plan.Title+", runs with llama.cpp") {
					t.Errorf("the Chat row names %q plan %s; the step downloads %q plan %s", r.Detail, r.PlanID, plan.Title, plan.ID)
				}
			}
			if len(got) != len(c.want) {
				t.Fatalf("rows %v, want %v", got, c.want)
			}
			for id, bytes := range c.want {
				if b, ok := got[id]; !ok || b != bytes {
					t.Errorf("row %s: %d bytes (present %v), want %d", id, b, ok, bytes)
				}
			}
			if !slices.Equal(ticked, c.tick) {
				t.Errorf("ticked %v, want %v", ticked, c.tick)
			}
		})
	}
	rows := ComposeChoices(cases[0].facts)
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Key)
	}
	if NewChoices(rows, false, keys) != nil {
		t.Fatal("an update shows the page with nothing new")
	}
	if len(NewChoices(rows, false, keys[1:])) != len(rows) {
		t.Fatal("an update hides a new row")
	}
}

// The Pictures row names the model and the engine the signed catalogue
// offers, and its size is that package's archive and that model's files,
// read here straight from the catalogue's JSON.
func TestPicturesRowIsWhatTheCatalogueOffers(t *testing.T) {
	var catalogue struct {
		Packages []struct {
			Name, Title string
			Archive     struct{ Size int64 }
			Offers      []struct {
				Model, Title, Terms string
				Modalities          []string
				Files               []struct{ Artifact struct{ Size int64 } }
			}
		}
	}
	if err := json.Unmarshal(modelhost.EngineCatalogJSON, &catalogue); err != nil {
		t.Fatal(err)
	}
	want, wantBytes := "", int64(0)
	for _, p := range catalogue.Packages {
		for _, o := range p.Offers {
			if want == "" && o.Terms == "" && slices.Contains(o.Modalities, ModalityImage) {
				want, wantBytes = o.Title+", runs with stable-diffusion.cpp", p.Archive.Size
				if p.Title != "OpenAbstractions for stable-diffusion.cpp" {
					t.Fatalf("the catalogue's first picture engine is %q", p.Title)
				}
				for _, f := range o.Files {
					wantBytes += f.Artifact.Size
				}
			}
		}
	}
	if want != "Z-Image-Turbo, runs with stable-diffusion.cpp" {
		t.Fatalf("the catalogue's first picture offer reads %q", want)
	}
	row, ok := ChoiceByID(ComposeChoices(ChoiceFacts{Fresh: true, Pool: 120 << 30, Packages: CatalogPackages()}), ChoicePictures)
	if !ok || row.Detail != want || row.Bytes != wantBytes {
		t.Fatalf("the Pictures row reads %q, %d bytes (present %v); the catalogue offers %q, %d bytes", row.Detail, row.Bytes, ok, want, wantBytes)
	}
}

// A second Setup while the pictures download, or while a Finish still adds
// them, offers no Pictures row; neither does an account holding the model
// whatever root its engine package has.
func TestPicturesAreNotOfferedAgainWhileTheyArrive(t *testing.T) {
	base := ChoiceFacts{Pool: 120 << 30, Packages: CatalogPackages()}
	if _, ok := ChoiceByID(ComposeChoices(base), ChoicePictures); !ok {
		t.Fatal("no Pictures row on a PC that fits it")
	}
	fetching := base
	fetching.Fetching = func(string) bool { return true }
	adding := base
	adding.Adding = map[string]bool{ChoicePictures: true}
	held := base
	held.Held = func(string) bool { return true }
	for name, f := range map[string]ChoiceFacts{"downloading": fetching, "adding": adding, "held": held} {
		if row, ok := ChoiceByID(ComposeChoices(f), ChoicePictures); ok {
			t.Errorf("%s: the page offers %q again", name, row.Detail)
		}
	}
}

// An integration whose package may replace a file of its running agent says
// before Finish that the agent must close; one that declares it replaces
// none says the agent is on this PC.
func TestAnIntegrationThatNeedsItsAgentClosedSaysSo(t *testing.T) {
	agent := ChoiceAgent{App: "fixture", Title: "Fixture", Version: "1.0.0", Bytes: 1, Present: true, Addable: true}
	closing := agent
	closing.NeedsClose = true
	for _, c := range []struct {
		agent ChoiceAgent
		want  string
	}{{agent, "Fixture is on this PC"}, {closing, "Close Fixture completely, then try again."}} {
		rows := ComposeChoices(ChoiceFacts{Agents: []ChoiceAgent{c.agent}})
		if len(rows) != 1 || rows[0].Detail != c.want {
			t.Fatalf("rows %+v, want %q", rows, c.want)
		}
	}
}
