package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// test31Registry lists one store row. Its embedded nil registry fails the
// test on any Declare, Withdraw or ReplacePinned.
type test31Registry struct {
	engineRegistry
	row fwire.DeclarationStateV2
}

func (r *test31Registry) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	return wirePage(fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage, Revision: "listed",
		Declarations: []fwire.DeclarationStateV2{r.row}})
}

// Engine ruling 2026-11-30, test 31: the picture-store records in
// testdata/test31 were saved by the 0.8.0 and 0.8.1 sources' own
// registerPictureStoreAt (testdata/test31/producer_test.go). This version
// reads each journal, wants the exact declaration each saved for the same
// person's folders, and Configure accepts the listed registration with no
// registry write. The home root moves to this test's folder; every other
// byte is the old version's.
func TestOldPictureStoreRecordsMatchWithoutRegistryWrite(t *testing.T) {
	// The 0.8.0 and 0.8.1 records were saved by Windows installs and hold Windows paths.
	if runtime.GOOS != "windows" {
		t.Skip("the saved records hold Windows paths")
	}
	for _, version := range []string{"0.8.0", "0.8.1"} {
		for _, variant := range []string{"confirmed", "lost-reply"} {
			t.Run(version+"/"+variant, func(t *testing.T) {
				ctx := context.Background()
				folder := filepath.Join("testdata", "test31", version, variant)
				var receipt struct{ Version, Home, Config, Program string }
				raw, err := os.ReadFile(filepath.Join(folder, "receipt.json"))
				if err == nil {
					err = json.Unmarshal(raw, &receipt)
				}
				if err != nil || receipt.Version != version {
					t.Fatalf("receipt: %+v %v", receipt, err)
				}
				old, err := os.ReadFile(filepath.Join(folder, "plan.json"))
				if err != nil {
					t.Fatal(err)
				}

				// The same person's folders: the old version wants what 0.9.0 wants.
				oldJournal := Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
				if err := os.WriteFile(oldJournal.Path, old, 0o600); err != nil {
					t.Fatal(err)
				}
				saved, err := oldJournal.Load(ctx)
				if err != nil || saved.PictureStore == nil || saved.PictureStore.Confirmed != (variant == "confirmed") ||
					saved.PictureStore.DeclareUnresolved {
					t.Fatalf("this version read the %s record as %+v: %v", version, saved.PictureStore, err)
				}
				same := wireEmptyLists(pictureStoreDeclaration(receipt.Program, pictureStoreConfig(Home{Config: receipt.Config, Data: receipt.Home})))
				if !samePictureStoreDeclaration(wireEmptyLists(saved.PictureStore.Declaration), same) {
					t.Fatalf("%s saved %+v; this version wants %+v", version, saved.PictureStore.Declaration, same)
				}

				// Upgrade: Configure finds the old registration listed and keeps it.
				j, _, _, _, _ := pyTorchFixture(t)
				home, err := CurrentHome()
				if err != nil {
					t.Fatal(err)
				}
				relocated := bytes.ReplaceAll(old, jsonText(t, receipt.Home), jsonText(t, home.Data))
				if receipt.Config != filepath.Join(receipt.Home, "c") || home.Config != filepath.Join(home.Data, "c") {
					t.Fatalf("the fixture homes differ in shape: %+v %+v", receipt, home)
				}
				if err := os.WriteFile(j.Path, relocated, 0o600); err != nil {
					t.Fatal(err)
				}
				state, err := j.Load(ctx)
				if err != nil || state.PictureStore == nil {
					t.Fatalf("relocated journal: %v", err)
				}
				program := filepath.Join(home.Data, "program", "inventoryd.exe")
				if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(program, []byte("inert image"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(pyTorchModelStage(home), 0o700); err != nil {
					t.Fatal(err)
				}
				row := presenterPictureRow(state.PictureStore.Declaration, filepath.Join(filepath.Dir(program), "Abstraction Panel.exe"))
				row.State.Readiness, row.State.Accepted = fwire.DeclarationReadinessReady, []string{"store:oa-picture"}
				registry := &test31Registry{row: row}
				oldRegistry, oldRead := setupEngineRegistry, pictureStoreRead
				setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
				pictureStoreRead = func(context.Context) (bool, error) { return true, nil }
				t.Cleanup(func() { setupEngineRegistry, pictureStoreRead = oldRegistry, oldRead })

				if err := registerPictureStoreAt(ctx, j, home, program, nil); err != nil {
					t.Fatalf("Configure refused the %s registration: %v", version, err)
				}
				after, err := j.Load(ctx)
				if err != nil || after.PictureStore == nil || !after.PictureStore.Confirmed || after.PictureStore.DeclareUnresolved ||
					!samePictureStoreDeclaration(wireEmptyLists(after.PictureStore.Declaration), wireEmptyLists(state.PictureStore.Declaration)) {
					t.Fatalf("record after Configure: %+v %v", after.PictureStore, err)
				}
			})
		}
	}
}

func jsonText(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw[1 : len(raw)-1]
}
