package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The chat offers come from the default chat package's models.json in the
// signed catalogue. Every plan a person sees or an earlier release recorded
// keeps its offer, size, licence and identity.
func TestChatOffersFromTheDefaultPackageKeepEveryRecordedPlan(t *testing.T) {
	pkg, ok := DefaultEnginePackage(ModalityChat)
	if !ok || pkg.Title != "OpenAbstractions for llama.cpp" || AppsBytes(pkg.Download.Bytes) != "75 MB" {
		t.Fatalf("the default chat package is %+v, %v", pkg.Title, ok)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "coding_plans_recorded.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded []ModelPlan
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	all := append([]ModelPlan{CodingModelPlan()}, OtherCodingModelPlans()...)
	for _, m := range codingModels() {
		all = append(all, codingPlan(m, "Recommended coding model"))
	}
	if len(all) != len(recorded) {
		t.Fatalf("%d plans, %d recorded", len(all), len(recorded))
	}
	for i := range all {
		if !reflect.DeepEqual(all[i], recorded[i]) {
			got, _ := json.Marshal(all[i])
			want, _ := json.Marshal(recorded[i])
			t.Errorf("plan %d changed:\n got %s\nwant %s", i, got, want)
		}
		if recorded[i].Name != "Recommended coding model" {
			continue
		}
		if p, ok := CodingModelPlanByID(recorded[i].ID); !ok || p.ID != recorded[i].ID {
			t.Errorf("the recorded plan %s is not found by its ID", recorded[i].ID)
		}
	}
}

// Which package is the default is the catalogue's data: a stand-in
// catalogue whose default names another package moves chat to it.
func TestTheDefaultChatPackageIsCatalogueData(t *testing.T) {
	saved := engineCatalogJSON
	t.Cleanup(func() { engineCatalogJSON = saved })
	engineCatalogJSON = func() []byte {
		return []byte(`{"packages":[{"name":"standin-chat","title":"OpenAbstractions for Standin","archive":{"name":"s.msi","url":"https://example.invalid/s.msi","size":1048576,"sha256":"` + strings.Repeat("a", 64) + `"},"default_for":["chat"]}]}`)
	}
	pkg, ok := DefaultEnginePackage(ModalityChat)
	if !ok || pkg.Name != "standin-chat" {
		t.Fatalf("the default chat package is %+v, %v", pkg, ok)
	}
	if got := EngineNotDownloaded(NeedChat, pkg.Title, AppsBytes(pkg.Download.Bytes)); got != "Chat needs OpenAbstractions for Standin (1 MB), and it could not be downloaded." {
		t.Fatal(got)
	}
	if _, ok := DefaultEnginePackage(modalityVideo); ok {
		t.Fatal("a catalogue naming no video default answered one")
	}
}
