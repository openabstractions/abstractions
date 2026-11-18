package setup

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

var updateSetupWording = flag.Bool("update-setup-wording", false, "update the shared native-route fixture from the catalogue's current Setup wording")

type setupWordingFixture struct {
	Name        string            `json:"name"`
	Facts       map[string]string `json:"facts"`
	Title       string            `json:"title"`
	Instruction string            `json:"instruction"`
	Details     string            `json:"details"`
}

// The shared native-route fixture holds the catalogue's Setup wording for
// every pick state and picture plan of the person's own run, and for an
// app's request for each use; a wording change updates it explicitly with
// -update-setup-wording.
func TestStepQuestionWordingMatchesFixture(t *testing.T) {
	w := newStepWorld(t)
	picture := newPictureFake(w)
	chatPlan := CodingModelPlan()
	pick := &StepPick{Title: chatPlan.Title, Family: "qwen4-35b-a3b", License: strings.Join(chatPlan.Licenses, ", "), Digest: "sha256:" + chatPlan.Assets[0].Download.SHA256}
	var fixtures []setupWordingFixture
	add := func(name string, got StepQuestion) {
		t.Helper()
		if got.renderErr != nil {
			t.Fatal(got.renderErr)
		}
		if got.Title == "" || got.Instruction == "" || got.Details == "" {
			t.Fatalf("%s: empty part %+v", name, got)
		}
		fixtures = append(fixtures, setupWordingFixture{name, got.Facts, got.Title, got.Instruction, got.Details})
	}
	for _, image := range []struct {
		name string
		plan ModelPlan
	}{{"bf16", ApprovedBF16Plan()}, {"pytorch", testRecordedPlan("flux2-klein-4b-compact")}, {"alternative", TheNoiseModelPlan()}} {
		work := &stepPictureWork{plan: image.plan, offer: picture.offer}
		for _, withPictures := range []bool{false, true} {
			var p *stepPictureWork
			if withPictures {
				p = work
			}
			for _, state := range []string{"download", "served", "hosted", "local"} {
				copy := *pick
				copy.Served = state == "served"
				copy.Hosted = state == "hosted"
				if state == "local" {
					copy.Local = &StepLocal{}
				}
				got := stepQuestionForRequester(&copy, chatPlan, p, nil)
				if state == "download" && (withPictures || image.name == "bf16") {
					add(fmt.Sprintf("%s/pictures-%v", image.name, withPictures), got)
				} else if got.renderErr != nil {
					t.Fatal(got.renderErr)
				}
			}
		}
	}
	add("request/code", stepQuestionForRequester(pick, chatPlan, nil, &StepRequester{App: "Quill Editor", Use: UseCode}))
	add("request/image", stepQuestionForRequester(nil, ModelPlan{}, &stepPictureWork{plan: ApprovedBF16Plan(), offer: picture.offer}, &StepRequester{App: "Easel Studio", Use: UseImage}))
	path := "testdata/setup_question_wording.json"
	if *updateSetupWording {
		raw, err := json.MarshalIndent(fixtures, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll("testdata", 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var retained []setupWordingFixture
	if err := json.Unmarshal(raw, &retained); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fixtures, retained) {
		t.Fatal("shared native-route fixture differs from the catalogue's Setup wording; review the change and update it with -update-setup-wording")
	}
}
