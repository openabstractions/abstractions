package product

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMachineInstallOwnsProgramsRequiresBothMachineComponents(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "tools")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	server, provider := filepath.Join(folder, "openabstractions.exe"), filepath.Join(folder, "inventoryd.exe")
	for _, path := range []string{server, provider} {
		if err := os.WriteFile(path, []byte("inert installer path fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, state, component string
		count                  uint32
		want                   bool
		wantErr                bool
	}{
		{name: "matching machine", state: "5", component: provider, count: 1, want: true},
		{name: "per user only", count: 1},
		{name: "advertised", state: "1", component: provider, count: 1},
		{name: "component absent", state: "5", count: 1},
		{name: "component path differs", state: "5", component: server, count: 1},
		{name: "ambiguous machine products", state: "5", component: provider, count: 2, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			q := installQueries{
				related: func(upgrade string, index uint32) (string, error) {
					if upgrade != coreUpgradeCode {
						t.Fatalf("wrong upgrade code %q", upgrade)
					}
					if index >= test.count {
						return "", windows.ERROR_NO_MORE_ITEMS
					}
					return []string{"one", "two"}[index], nil
				},
				property: func(_ string, scope uint32, name string) (string, error) {
					if scope != machineContext {
						t.Fatalf("read MSI scope %d", scope)
					}
					switch name {
					case "State":
						if test.state == "" {
							return "", errorUnknownProduct
						}
						return test.state, nil
					case "InstallLocation":
						return root, nil
					default:
						t.Fatalf("read unexpected MSI property %s", name)
						return "", nil
					}
				},
			}
			component := func(_ string, key string) (string, error) {
				switch key {
				case coreToolsComponents["openabstractions.exe"]:
					return server, nil
				case coreToolsComponents["inventoryd.exe"]:
					return test.component, nil
				default:
					t.Fatalf("read unexpected MSI component %s", key)
					return "", nil
				}
			}
			got, err := machineInstallOwnsPrograms(context.Background(), server, provider, q, component)
			if got != test.want || (err != nil) != test.wantErr {
				t.Fatalf("owns = %v, err = %v, want %v, error = %v", got, err, test.want, test.wantErr)
			}
		})
	}
}

// The tools folder of every OpenAbstractions installation Windows Installer
// records is listed, whatever the environment says: Windows Installer keeps
// InstallLocation, which APPLICATIONFOLDER may put anywhere. This test reads
// this machine's records and only reads them. An installed Panel in a
// recorded folder is among InstalledToolFolders, which the Panel's guard
// reads, under the forged per-user folders this package's tests run with.
func TestRegisteredToolFoldersReadTheInstallerRecords(t *testing.T) {
	registered, err := RegisteredToolFolders()
	if err != nil {
		t.Fatal(err)
	}
	all, err := InstalledToolFolders()
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range registered {
		if !filepath.IsAbs(folder) || !strings.EqualFold(filepath.Base(folder), "tools") {
			t.Errorf("registered folder %q is no absolute tools folder", folder)
		}
		if !slices.Contains(all, folder) {
			t.Errorf("install folders %q miss the registered %q", all, folder)
		}
		if _, err := os.Stat(filepath.Join(folder, "Abstraction Panel.exe")); err == nil {
			t.Logf("registered installation with a Panel: %s", folder)
		}
	}
	if len(registered) == 0 {
		t.Log("Windows Installer records no OpenAbstractions installation here")
	}
}

// recordsFixture answers Windows Installer reads from a table: products by
// index, and InstallLocation by product and context. A context a product has
// no row for answers ERROR_UNKNOWN_PRODUCT.
func recordsFixture(products []string, locations map[string]map[uint32]any) installQueries {
	return installQueries{
		related: func(upgrade string, index uint32) (string, error) {
			if upgrade != coreUpgradeCode {
				return "", errorUnknownProduct
			}
			if int(index) >= len(products) {
				return "", windows.ERROR_NO_MORE_ITEMS
			}
			return products[index], nil
		},
		property: func(product string, context uint32, property string) (string, error) {
			if property != "InstallLocation" {
				return "", errorUnknownProperty
			}
			switch answer := locations[product][context].(type) {
			case string:
				return answer, nil
			case error:
				return "", answer
			}
			return "", errorUnknownProduct
		},
	}
}

func replaceInstallRecords(t *testing.T, q installQueries) {
	saved := installRecords
	installRecords = q
	t.Cleanup(func() { installRecords = saved })
}

func TestPictureEngineMissingRequiresRegisteredCoreFolders(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	if err := os.Mkdir(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tools, "openabstractions.exe"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	replaceInstallRecords(t, recordsFixture(nil, nil))
	if PictureEngineMissing(DiffusersModelsHost) || PictureEngineMissing("") {
		t.Fatal("an unregistered core cannot prove a picture engine is missing")
	}
	machine, other := "{11111111-1111-1111-1111-111111111111}", "{22222222-2222-2222-2222-222222222222}"
	locations := map[string]map[uint32]any{machine: {4: root}, other: {2: filepath.Join(root, "unread-core")}}
	installRecords = recordsFixture([]string{machine}, locations)
	if !PictureEngineMissing(DiffusersModelsHost) || !PictureEngineMissing("") {
		t.Fatal("the registered core's custom tools folder did not prove absence")
	}
	installRecords = recordsFixture([]string{machine, other}, locations)
	if PictureEngineMissing(DiffusersModelsHost) || PictureEngineMissing("") {
		t.Fatal("an unresolved registered core cannot prove a picture engine is missing")
	}
	locations[other][2] = syscall.Errno(1610)
	if PictureEngineMissing(DiffusersModelsHost) || PictureEngineMissing("") {
		t.Fatal("an unreadable install enumeration cannot prove a picture engine is missing")
	}
}

// An installation APPLICATIONFOLDER put outside ProgramFiles and the profile
// is among InstalledToolFolders, the list the Panel's guard reads, in
// whichever context Windows Installer records it. Relative and empty
// locations add nothing.
func TestInstalledToolFoldersListAnInstallationMovedByApplicationFolder(t *testing.T) {
	machine := `{11111111-1111-1111-1111-111111111111}`
	user := `{22222222-2222-2222-2222-222222222222}`
	odd := `{33333333-3333-3333-3333-333333333333}`
	replaceInstallRecords(t, recordsFixture([]string{machine, user, odd}, map[string]map[uint32]any{
		machine: {4: `D:\Elsewhere\OpenAbstractions\`},
		user:    {1: errorUnknownProperty, 2: `E:\Apps\OA`},
		odd:     {2: `relative\OA`, 4: ""},
	}))
	folders, err := InstalledToolFolders()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`D:\Elsewhere\OpenAbstractions\tools`, `E:\Apps\OA\tools`} {
		if !slices.Contains(folders, want) {
			t.Errorf("install folders %q miss the recorded %q", folders, want)
		}
	}
	for _, folder := range folders {
		if folder != "" && !filepath.IsAbs(folder) {
			t.Errorf("install folders list the relative %q", folder)
		}
	}
}

// A record that cannot be read is an error, which the guard reads as guard,
// and every folder read before it stays listed. More related products than
// are read is an error too.
func TestRegisteredToolFoldersReportUnreadRecords(t *testing.T) {
	first := `{11111111-1111-1111-1111-111111111111}`
	broken := `{22222222-2222-2222-2222-222222222222}`
	replaceInstallRecords(t, recordsFixture([]string{first, broken}, map[string]map[uint32]any{
		first:  {4: `D:\Elsewhere\OpenAbstractions`},
		broken: {2: syscall.Errno(1610)},
	}))
	folders, err := RegisteredToolFolders()
	if err == nil {
		t.Fatal("an unreadable record read as no error")
	}
	if !slices.Contains(folders, `D:\Elsewhere\OpenAbstractions\tools`) {
		t.Errorf("folders %q dropped the record read before the error", folders)
	}
	if _, err := InstalledToolFolders(); err == nil {
		t.Error("InstalledToolFolders hid the unreadable record")
	}
	many := make([]string, maxCoreProducts+1)
	for i := range many {
		many[i] = first
	}
	replaceInstallRecords(t, recordsFixture(many, nil))
	if _, err := RegisteredToolFolders(); err == nil {
		t.Errorf("%d related products read as all of them", len(many))
	}
}

// An engine package's offers count only at their own place in the ProgramFiles
// known folder, and only when the same product records its program component
// as the engine's program in the machine tools folder, with product standing
// (decisions/RULING-2026-12-05-package-offers.md change 2). A machine install
// whose APPLICATIONFOLDER moved the file, for instance to a folder at the
// drive root that every account may change, shows no rows and reports where
// the file was. So does a product whose program component is missing, sits
// outside the machine tools folder or names another file.
func TestInstalledEngineOffersStayBesideTheInstalledProgram(t *testing.T) {
	const upgrade = "0E6A3F1C-5B7D-4E8A-9C21-3D4F5A6B7C8D"
	engines := map[string]EngineInstaller{"lemonade": {Title: "Lemonade", Program: "lemonaded.exe", Upgrade: upgrade, Offers: true}}
	programFiles := `C:\Program Files`
	tools := filepath.Join(programFiles, "OpenAbstractions", "tools")
	kept := filepath.Join(programFiles, "OpenAbstractions", "engines", "lemonade", "offers", "1.0.0", "models.json")
	program := filepath.Join(tools, "lemonaded.exe")
	for _, test := range []struct {
		name, offers, program, reported string
		kept                            bool
	}{
		{name: "beside the installed program", offers: kept, program: program, kept: true},
		{name: "offers moved", offers: `C:\OA\engines\lemonade\offers\1.0.0\models.json`, program: program, reported: `C:\OA\engines`},
		{name: "program component missing", offers: kept, reported: "lemonaded.exe"},
		{name: "program outside the machine tools folder", offers: kept, program: `C:\OA\tools\lemonaded.exe`, reported: `C:\OA\tools`},
		{name: "program names another file", offers: kept, program: filepath.Join(tools, "openabstractions.exe"), reported: "openabstractions.exe"},
	} {
		t.Run(test.name, func(t *testing.T) {
			const product = "{11111111-1111-1111-1111-111111111111}"
			q := installQueries{
				related: func(code string, index uint32) (string, error) {
					if code != "{"+upgrade+"}" || index > 0 {
						return "", windows.ERROR_NO_MORE_ITEMS
					}
					return product, nil
				},
				property: func(_ string, context uint32, property string) (string, error) {
					switch {
					case context != machineContext:
						return "", errorUnknownProduct
					case property == "State":
						return "5", nil
					case property == "VersionString":
						return "1.0.0", nil
					}
					return "", errorUnknownProperty
				},
			}
			components := map[string]string{
				EngineComponent(upgrade, "offers", "1.0.0"):  test.offers,
				EngineComponent(upgrade, "program", "1.0.0"): test.program,
			}
			files, err := installedEngineOffers(t.Context(), engines, q, func(_, component string) (string, error) {
				path, ok := components[component]
				if !ok {
					t.Fatalf("asked for component %s", component)
				}
				return path, nil
			}, programFiles, []string{tools})
			if test.kept {
				if len(files) != 1 || files[0].Path != kept || files[0].Product != product || err != nil {
					t.Fatalf("the offers beside the installed program were not kept: %+v, %v", files, err)
				}
				return
			}
			if len(files) != 0 {
				t.Fatalf("offers were kept: %+v", files)
			}
			if err == nil || !strings.Contains(err.Error(), test.reported) {
				t.Fatalf("the refused offers were not reported: %v", err)
			}
		})
	}
}

// A package installed for one account yields no installed offers: its
// models.json is the account's to edit. EngineOffers then lists the
// catalog's offers, which the signed program carries.
func TestAccountScopeOffersAreIgnoredForTheCatalogs(t *testing.T) {
	const upgrade = "0E6A3F1C-5B7D-4E8A-9C21-3D4F5A6B7C8D"
	engines := map[string]EngineInstaller{"pytorch": {Title: "Diffusers", Program: "pytorchd.exe", Upgrade: upgrade, Offers: true}}
	q := installQueries{
		related: func(_ string, index uint32) (string, error) {
			if index > 0 {
				return "", windows.ERROR_NO_MORE_ITEMS
			}
			return "{22222222-2222-2222-2222-222222222222}", nil
		},
		property: func(_ string, context uint32, property string) (string, error) {
			switch {
			case context == machineContext:
				return "", errorUnknownProduct
			case property == "State":
				return "5", nil
			case property == "VersionString":
				return "1.0.0", nil
			}
			return "", errorUnknownProperty
		},
	}
	planted := `C:\Users\p\AppData\Local\Programs\OpenAbstractions\engines\pytorch\offers\1.0.0\models.json`
	files, err := installedEngineOffers(t.Context(), engines, q, func(_, _ string) (string, error) { return planted, nil },
		`C:\Program Files`, nil)
	if len(files) != 0 || err != nil {
		t.Fatalf("the account-scope offers counted: %+v, %v", files, err)
	}
	prior, priorRoots := installedOffersFiles, installedRoots
	installedOffersFiles = func(context.Context) ([]EngineOffersFile, error) { return files, err }
	installedRoots = func() []InstalledPackage { return nil }
	t.Cleanup(func() { installedOffersFiles, installedRoots = prior, priorRoots })
	if got := EngineOffers(t.Context(), "pytorch"); len(got) != 0 {
		t.Fatalf("an engine with no proven offers lists %d", len(got))
	}
	got := SetupOffers(t.Context(), "pytorch")
	want := CatalogEngineOffers("pytorch")
	if len(got) == 0 || len(got) != len(want) || got[0].Model != want[0].Model {
		t.Fatalf("Setup lists %d offers; the catalogue has %d", len(got), len(want))
	}
}
