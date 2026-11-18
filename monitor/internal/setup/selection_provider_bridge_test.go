package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// withLemonadeJournal points the provider bridge at journal for one test.
func withSelectionProviderJournal(t *testing.T, journal Journal) {
	t.Helper()
	saved := selectionProviderJournal
	selectionProviderJournal = func() (Journal, error) { return journal, nil }
	t.Cleanup(func() { selectionProviderJournal = saved })
}

// lemonadeInfoFor is a setup-info reply version 2 whose selection binds a
// at its install folder, with a's pin and pairing as the provider's entry.
func selectionProviderInfoFor(t *testing.T, a Artifact, root string, selected bool) setupInfoReply {
	t.Helper()
	destination, err := installPath(a)
	if err != nil {
		t.Fatal(err)
	}
	info := setupInfoReply{Version: 2, ProviderRoot: root, ProviderID: selectionProviderID, SelectionPresent: selected,
		DownloadDir: filepath.Join(root, "engine-downloads"),
		KnownPackages: []knownPackageInfo{{Version: a.Version, ArchiveSHA256: a.SHA256, ProgramSHA256: a.SHA256,
			BackendArchiveSHA256: a.TestedBackendSHA256, ModelRevision: a.TestedModelRevision}}}
	if selected {
		info.ActivePackage = &activePackageInfo{Version: a.Version, Program: filepath.Join(destination, "lemonade-embeddable-2026.39.1-windows-x64", "lemond.exe")}
	}
	return info
}

func TestSelectionProviderSetupInfoBindsTheInstalledVersion(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("reviewed provider package is Windows amd64 only")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	cache, err := layout.AccountData()
	if err != nil {
		t.Fatal(err)
	}
	artifact := selectionProviderArtifact(t)
	root := filepath.Join(cache, "OpenAbstractions", "providers", "lemonade")
	parse := func(info setupInfoReply, active *Artifact) error {
		raw, _ := json.Marshal(info)
		_, err := parseSelectionProviderInfo(raw, active)
		return err
	}
	info := selectionProviderInfoFor(t, artifact, root, true)
	if err := parse(info, &artifact); err != nil {
		t.Fatal(err)
	}
	if err := parse(selectionProviderInfoFor(t, artifact, root, false), nil); err != nil {
		t.Fatalf("a provider with no selection before Setup installed Lemonade: %v", err)
	}
	if err := parse(info, nil); err == nil {
		t.Fatal("a provider selection was accepted while Setup has no installed version")
	}
	changed := info
	changed.ActivePackage = &activePackageInfo{Version: artifact.Version, Program: filepath.Join(cache, "another-app", "lemond.exe")}
	if err := parse(changed, &artifact); err == nil {
		t.Fatal("provider reported a package outside the installed version's folder")
	}
	changed = info
	changed.ProviderRoot = filepath.Join(filepath.Dir(cache), "another-user")
	if err := parse(changed, &artifact); err == nil {
		t.Fatal("provider reported private state outside this user's cache")
	}
	changed = info
	changed.KnownPackages = []knownPackageInfo{info.KnownPackages[0]}
	changed.KnownPackages[0].ModelRevision = "1111111111111111111111111111111111111111"
	if err := parse(changed, &artifact); err == nil {
		t.Fatal("a provider entry with another pairing was accepted")
	}
	changed.KnownPackages[0] = info.KnownPackages[0]
	changed.KnownPackages[0].ArchiveSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if err := parse(changed, &artifact); err == nil {
		t.Fatal("a provider entry for another archive was accepted")
	}
	changed = info
	changed.Version = 1
	if err := parse(changed, &artifact); err == nil {
		t.Fatal("a reply version 1 was accepted")
	}
	raw := []byte(`{"version":2,"provider_root":` + string(mustJSON(t, root)) + `,"provider_id":"lemonade-image","selection_present":false,"known_packages":[{"version":"v1","archive_sha256":"a","program_sha256":"b","backend_archive_sha256":"c","model_revision":"d"}],"package_program":"C:\\x"}`)
	if _, err := parseSelectionProviderInfo(raw, nil); err == nil {
		t.Fatal("a reply carrying package_program was accepted")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// An existing Lemonade setup whose engine files lack the read-only folder ACL
// (inference CONTRACT.md INF-F3) verifies incomplete. Setup then runs the
// engine-files step, which leaves the 16 GB private model as it is, instead
// of refusing or copying the model again. An explicit replacement replaces
// the backends and the model and names the installed version.
func TestExistingSelectionProviderSetupInstallsOnlyTheEngineFiles(t *testing.T) {
	f := newUpdateFixture(t, "lemonade-engine", packageEntries("lemonade-engine", "2.0.0"))
	withSelectionProviderJournal(t, f.journal)
	cache, err := layout.AccountData()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cache, "OpenAbstractions", "providers", "lemonade")
	info := selectionProviderInfoFor(t, f.v1, root, true)
	inputs := t.TempDir()
	var paths []string
	for _, name := range []string{"main", "encoder", "vae", "backend.zip"} {
		path := filepath.Join(inputs, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	var configured [][]string
	installed := false
	cli := selectionProviderCLI
	t.Cleanup(func() { selectionProviderCLI = cli })
	selectionProviderCLI = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "setup-info":
			return json.Marshal(info)
		case "verify-setup":
			return json.Marshal(verificationReply{Version: 1, Verified: installed})
		case "configure":
			configured = append(configured, args)
			installed = true
			return nil, nil
		}
		return nil, errors.New("unexpected provider command")
	}
	// The retained version stays the installed one while the update is
	// pending; the real receipt check reads its folder.
	if err := ConfigureSelectionProvider(context.Background(), root, paths[0], paths[1], paths[2], paths[3], nil, false); err != nil {
		t.Fatalf("an existing setup without engine files was refused: %v", err)
	}
	want := []string{"configure", "--activate-reviewed-package", "--engine-files-only", "--vulkan-backend-archive", paths[3]}
	if len(configured) != 1 || !slices.Equal(configured[0], want) {
		t.Fatalf("configure ran as %q, want only the engine-files step %q", configured, want)
	}
	installed, configured = false, nil
	if err := ConfigureSelectionProvider(context.Background(), root, paths[0], paths[1], paths[2], paths[3], nil, true); err != nil {
		t.Fatal(err)
	}
	if len(configured) != 1 || !slices.Contains(configured[0], "--replace-backend") || !slices.Contains(configured[0], "--replace-private-model") ||
		!slices.Contains(configured[0], "--bf16-main") || slices.Contains(configured[0], "--engine-files-only") {
		t.Fatalf("an explicit replacement ran as %q", configured)
	}
	if i := slices.Index(configured[0], "--package"); i < 0 || configured[0][i+1] != f.v1.Version {
		t.Fatalf("configure does not name the installed version: %q", configured[0])
	}
}

func TestSelectionProviderSetupReplyRejectsUnexpectedFieldsAndTrailingData(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte(`{"version":1,"verified":true,"extra":1}`),
		[]byte(`{"version":1,"verified":true}{"version":1,"verified":true}`),
	} {
		var proof verificationReply
		if err := decodeProviderReply(raw, &proof); err == nil {
			t.Fatalf("accepted extra provider output: %s", raw)
		}
	}
}

// An offered model is added to the configured provider by its verb, roles in
// a fixed order, and the bridge reads the staged models back from setup-info.
func TestSelectionProviderModelAddNamesEachDownloadAndReadsTheStagedModels(t *testing.T) {
	f := newUpdateFixture(t, "lemonade-engine", packageEntries("lemonade-engine", "2.0.0"))
	withSelectionProviderJournal(t, f.journal)
	cache, err := layout.AccountData()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cache, "OpenAbstractions", "providers", "lemonade")
	info := selectionProviderInfoFor(t, f.v1, root, true)
	info.StagedModels = []string{BF16ModelID}
	inputs := t.TempDir()
	files := map[string]string{"vae": filepath.Join(inputs, "vae"), "main": filepath.Join(inputs, "main")}
	for _, path := range files {
		if err := os.WriteFile(path, []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var added [][]string
	cli := selectionProviderCLI
	t.Cleanup(func() { selectionProviderCLI = cli })
	selectionProviderCLI = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "setup-info":
			return json.Marshal(info)
		case "verify-setup":
			return json.Marshal(verificationReply{Version: 1, Verified: true})
		case "model":
			added = append(added, args)
			info.StagedModels = append(info.StagedModels, args[3])
			return []byte(`{"version":1,"ok":true,"model":"` + args[3] + `"}`), nil
		}
		return nil, errors.New("unexpected provider command")
	}
	if staged, err := SelectionProviderStagedModels(context.Background()); err != nil || !slices.Equal(staged, []string{BF16ModelID}) {
		t.Fatalf("staged %v %v", staged, err)
	}
	acceptedMain := files["main"]
	if err := StageSelectionProviderModel(context.Background(), root, "user.Z-Image-Turbo", files, func(done, total int64) error {
		if done == 0 && total == 0 {
			files["main"] = "unverified-after-admission"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	files["main"] = acceptedMain
	want := []string{"model", "add", "--id", "user.Z-Image-Turbo", "--file", "main=" + files["main"], "--file", "vae=" + files["vae"]}
	if len(added) != 1 || !slices.Equal(added[0], want) {
		t.Fatalf("model add ran as %q, want %q", added, want)
	}
	for name, bad := range map[string]map[string]string{"relative": {"main": "main"}, "unknown role": {"lora": files["main"]}} {
		if err := StageSelectionProviderModel(context.Background(), root, "user.Z-Image-Turbo", bad, nil); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if err := StageSelectionProviderModel(context.Background(), filepath.Join(root, "other"), "user.Z-Image-Turbo", files, nil); err == nil {
		t.Fatal("another provider root accepted")
	}
	// The provider is the authority: a model this Setup does not know is left
	// out, logged once, and the known models stay usable.
	var logged []string
	savedLog := logUnknownModel
	t.Cleanup(func() { logUnknownModel = savedLog; unknownStagedModels.Delete("user.Unknown") })
	logUnknownModel = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	info.StagedModels = []string{BF16ModelID, "user.Unknown", "user.Z-Image-Turbo"}
	for range 2 {
		staged, err := SelectionProviderStagedModels(context.Background())
		if err != nil || !slices.Equal(staged, []string{BF16ModelID, "user.Z-Image-Turbo"}) {
			t.Fatalf("staged %v %v", staged, err)
		}
	}
	if len(logged) != 1 || !strings.Contains(logged[0], `"user.Unknown"`) {
		t.Fatalf("an unknown staged model was logged %q", logged)
	}
}

// The picture package proof reads the account's selection through the
// provider's setup-info, as 0.9.0 and 0.9.0.4 left it: the selected version
// and the models it serves. Monitor reads no provider file itself.
func TestPicturePackageProofReadsTheSelectionThroughTheProvider(t *testing.T) {
	f := newUpdateFixture(t, "lemonade-engine", packageEntries("lemonade-engine", "2.0.0"))
	withSelectionProviderJournal(t, f.journal)
	cache, err := layout.AccountData()
	if err != nil {
		t.Fatal(err)
	}
	info := selectionProviderInfoFor(t, f.v1, filepath.Join(cache, "OpenAbstractions", "providers", "lemonade"), true)
	info.StagedModels = []string{BF16ModelID}
	cli := selectionProviderCLI
	t.Cleanup(func() { selectionProviderCLI = cli })
	selectionProviderCLI = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "setup-info" {
			return json.Marshal(info)
		}
		return nil, errors.New("unexpected provider command")
	}
	state, err := f.journal.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	plan := ApprovedBF16Plan()
	proof, err := portablePicturePackageProof(context.Background(), f.journal, state, fwire.DeclarationWithExtensions{}, plan)
	if err != nil || proof.artifact.Version != f.v1.Version {
		t.Fatalf("the stored selection was not proved: %+v %v", proof, err)
	}
	info.StagedModels = []string{"user.Z-Image-Turbo"}
	if _, err := portablePicturePackageProof(context.Background(), f.journal, state, fwire.DeclarationWithExtensions{}, plan); err == nil {
		t.Fatal("a selection without the plan's model was proved")
	}
}
