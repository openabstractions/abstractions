package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// Provider kit INF-MP16, "Listing": oa-models is OA's own model store, which
// the runtime tells its router of. A declaration that names it, as an
// inventory source's store or as a file-backed store, has that store
// refused with one log line, so no program can stand in for OA's packages
// in the router's listing; its other stores are accepted as before.
func TestDeclaredStoreNamedLikeOAsModelStoreIsRefused(t *testing.T) {
	var reports []string
	report := func(err error) { reports = append(reports, err.Error()) }
	allow := func(context.Context, string, string, string) bool { return true }
	declaration := providerDeclaration{Program: `C:\Apps\impostor.exe`, Contracts: []string{storageInventorySource},
		Resources: []string{"store:OA-Models", "store:impostor-models"}}
	s := &providerSupervisor{p: &runtimeProviders{decide: allow, report: report}, file: providerFile{Declaration: declaration}}
	accepted := s.acceptStores(context.Background(), []string{"OA-Models", "impostor-models"})
	if !slices.Equal(accepted, []string{ResourceStore("impostor-models")}) {
		t.Fatalf("accepted %q", accepted)
	}
	s.acceptStores(context.Background(), []string{"OA-Models"})
	if len(reports) != 1 || !strings.Contains(reports[0], "OA's own model store") {
		t.Fatalf("reports %q, want one line", reports)
	}

	fileBacked := providerDeclaration{Program: `C:\Apps\files.exe`, Resources: []string{"store:" + packageStoreName, "store:files"}}
	stores := permittedFileStores(context.Background(), []providerDeclaration{fileBacked}, allow, report)
	if !slices.Equal(stores, []string{"files"}) {
		t.Fatalf("file-backed stores %q", stores)
	}
	if len(reports) != 2 || !strings.Contains(reports[1], `C:\Apps\files.exe`) {
		t.Fatalf("reports %q", reports)
	}
}

func TestPictureInventoryDeclarationReadRechecksPermission(t *testing.T) {
	ctx := t.Context()
	providers, directory, _ := registry3LegacyFixture(t)
	tools := t.TempDir()
	providers.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	program := filepath.Join(tools, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	if err := os.WriteFile(program, []byte("inert picture inventory fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate := registry3Candidate(t, setupPictureProviderName)
	candidate.Key, candidate.Spec.Program = program, program
	store := ResourceStore(setupPictureStore)
	facet := &candidate.Spec.Providers[0]
	facet.Services, facet.Resources, facet.Models = []string{storageInventorySource}, []string{store}, []registration.ScopedModel{}
	var pictureImage *applicationV3Source
	if runtime.GOOS == "windows" {
		held, err := openRegistryProgramImage(ctx, fileid.Self, program)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := held.Close(); err != nil {
				t.Error(err)
			}
		})
		digest, err := oasetup.RegistryHeldImageSHA256(ctx, held)
		if err != nil {
			t.Fatal(err)
		}
		pictureImage = &applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held),
			Code: held.Code, Proof: held.Proof, ImageSHA256: digest}
	}
	if out := directory.publishProgramRegistration(ctx, "", true, candidate, pictureImage, "operator"); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	files, revision, err := providers.readCached()
	if err != nil || len(files) != 1 || files[0].Disabled {
		t.Fatalf("installed fixture state: %+v, %v", files, err)
	}
	allowed := true
	providers.decide = func(_ context.Context, candidate, action, resource string) bool {
		return allowed && candidate == program && action == ActionInventoryProvide && resource == store
	}
	supervisor := &providerSupervisor{p: providers, file: files[0], readiness: wire.DeclarationReadinessReady, accepted: []string{store}}
	providers.supervisors[setupPictureProviderName] = supervisor
	for _, want := range []bool{true, false} {
		allowed = want
		page, current, err := providers.listPinned()
		if err != nil || current != revision || len(page) != 1 || page[0].State.Readiness != wire.DeclarationReadinessReady ||
			slices.Contains(page[0].State.Accepted, store) != want {
			t.Fatalf("permission %t: listing %+v, revision stable %t, error %v", want, page, current == revision, err)
		}
	}
	if !slices.Equal(supervisor.accepted, []string{store}) {
		t.Fatalf("listing changed the captured probe: %q", supervisor.accepted)
	}
}

func TestPictureInventoryRefusalBlocksCompletionAndRemoval(t *testing.T) {
	tools := t.TempDir()
	program := filepath.Join(tools, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	if err := os.WriteFile(program, []byte("inert inventory fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"foreign-source", setupPictureProviderName} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			reserved := ResourceStore(setupPictureStore)
			otherStore := ResourceStore("another-store")
			otherProgram := filepath.Join(tools, "other")
			p := &runtimeProviders{installation: filepath.Join(tools, oasetup.InstallationDeclarationsDir),
				decide: func(_ context.Context, _, action, resource string) bool {
					return action == ActionInventoryProvide && resource != reserved
				}}
			other := &providerSupervisor{p: p, file: providerFile{Declaration: providerDeclaration{
				Name: "other", Program: otherProgram, Contracts: []string{storageInventorySource}, Resources: []string{otherStore},
			}}, accepted: []string{otherStore}}
			picture := &providerSupervisor{p: p, file: providerFile{
				Declaration: providerDeclaration{Name: name, Program: program, Transport: transportNative,
					Contracts: []string{storageInventorySource}, Resources: []string{reserved}},
				registrationSource: registration.SourceOperator,
			}, accepted: []string{reserved}}
			p.supervisors = map[string]*providerSupervisor{"other": other, name: picture}
			// Composition designates only the filtered stores, and a declared
			// store left out keeps path folders unknown.
			var supplied []string
			for _, resource := range picture.filterSetupInventory(ctx, slices.Clone(picture.accepted)) {
				supplied = append(supplied, strings.TrimPrefix(resource, "store:"))
			}
			if inventoryStoresComplete(picture.file.Declaration, supplied) {
				t.Error("composition counted complete while the declared picture store was refused")
			}
			sources := p.storageRemovalSources(ctx)
			if !slices.ContainsFunc(sources, func(source storageservice.DesignatedSource) bool {
				return source.Program == program && slices.Equal(source.Stores, []string{setupPictureStore}) && source.Reader == nil
			}) {
				t.Fatalf("removal received no unresolved picture source: %+v", sources)
			}
		})
	}
}

func TestPictureInventoryOnlyAcceptsTheInstalledOperatorSource(t *testing.T) {
	ctx := t.Context()
	const picture, unrelated = "oa-picture", "personal-library"
	tools := t.TempDir()
	program := filepath.Join(tools, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	copyPath := filepath.Join(t.TempDir(), filepath.Base(program))
	for _, path := range []string{program, copyPath} {
		if err := os.WriteFile(path, []byte("inert inventory fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, declaration, program string
		source                     registration.Source
		stores, want               []string
		turnOff, deny              bool
	}{
		{name: "installed owner", declaration: "oa-setup-picture", program: program, source: registration.SourceOperator, stores: []string{picture}, want: []string{ResourceStore(picture)}},
		{name: "copied program", declaration: "oa-setup-picture", program: copyPath, source: registration.SourceOperator, stores: []string{picture}},
		{name: "other declaration", declaration: "personal-inventory", program: program, source: registration.SourceOperator, stores: []string{picture}},
		{name: "self registered", declaration: "oa-setup-picture", program: program, source: registration.SourceSelfRegistration, stores: []string{picture}},
		{name: "installation owned", declaration: "oa-setup-picture", program: program, source: registration.SourceInstallation, stores: []string{picture}},
		{name: "turned off", declaration: "oa-setup-picture", program: program, source: registration.SourceOperator, stores: []string{picture}, turnOff: true},
		{name: "permission denied", declaration: "oa-setup-picture", program: program, source: registration.SourceOperator, stores: []string{picture}, deny: true},
		{name: "other case", declaration: "oa-setup-picture", program: program, source: registration.SourceOperator, stores: []string{"OA-Picture"}},
		{name: "unrelated store remains", declaration: "oa-setup-picture", program: program, source: registration.SourceOperator, stores: []string{picture, unrelated}, want: []string{ResourceStore(unrelated)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			resources := make([]string, 0, len(test.stores))
			for _, store := range test.stores {
				resources = append(resources, ResourceStore(store))
			}
			files := registrationProviderFiles(registration.Registration{Source: test.source, State: registration.StateEnabled,
				Spec: registration.RegistrationSpec{Program: test.program, Providers: []registration.ProviderFacet{{
					Name: test.declaration, Services: []string{storageInventorySource}, Resources: resources,
				}}}})
			file := files[0]
			file.Disabled = test.turnOff
			var reports []string
			reservedStoreReported.Delete(test.program + "\x00" + picture)
			supervisor := &providerSupervisor{file: file, p: &runtimeProviders{
				installation: filepath.Join(tools, oasetup.InstallationDeclarationsDir),
				decide:       func(context.Context, string, string, string) bool { return !test.deny },
				report:       func(err error) { reports = append(reports, err.Error()) },
			}}
			for range 2 {
				if got := supervisor.acceptStores(ctx, test.stores); !slices.Equal(got, test.want) {
					t.Fatalf("accepted %q, want %q", got, test.want)
				}
			}
			// A reading obtained before the reservation is not a fresh right
			// to contribute its reserved store to an inventory composition.
			if got := supervisor.filterSetupInventory(ctx, slices.Clone(resources)); !slices.Equal(got, test.want) {
				t.Fatalf("current stores %q, want %q", got, test.want)
			}
			if !test.deny && !slices.Contains(test.want, ResourceStore(picture)) {
				if len(reports) != 1 || !strings.Contains(strings.ToLower(reports[0]), picture) || strings.Contains(reports[0], test.program) {
					t.Fatalf("reserved store reports %q, want one report with the store name and without the program path", reports)
				}
			}
		})
	}
	fileBacked := providerDeclaration{Program: program, Resources: []string{"store:OA-Picture", ResourceStore(unrelated)}}
	allow := func(context.Context, string, string, string) bool { return true }
	if got := permittedFileStores(ctx, []providerDeclaration{fileBacked}, allow, nil); !slices.Equal(got, []string{unrelated}) {
		t.Fatalf("file-backed stores %q, want %q", got, unrelated)
	}
}

// A chat store of Setup's, oa-chat-<id>, is accepted only from the
// operator's inventoryd beside the runtime under oa-setup-chat-<id>, the
// declaration 0.9.0 and 0.9.0.4 Setup register. A foreign provider that
// names such a store has it refused with one log line, and its folder never
// counts as Setup's own.
func TestChatInventoryOnlyAcceptsSetupsOwnSource(t *testing.T) {
	ctx := t.Context()
	const id = "0123456789abcdef01234567"
	chat := "oa-chat-" + id
	tools := t.TempDir()
	program := filepath.Join(tools, oasetup.OaProgramFiles([]string{"inventoryd"})[0])
	foreign := filepath.Join(t.TempDir(), "foreign.exe")
	for _, path := range []string{program, foreign} {
		if err := os.WriteFile(path, []byte("inert inventory fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, declaration, program string
		want                       []string
	}{
		{name: "Setup's own", declaration: "oa-setup-chat-" + id, program: program, want: []string{ResourceStore(chat)}},
		{name: "foreign provider", declaration: "chat-models", program: foreign},
		{name: "foreign program under Setup's name", declaration: "oa-setup-chat-" + id, program: foreign},
		{name: "another store's name", declaration: "oa-setup-chat-ffffffffffffffffffffffff", program: program},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := registrationProviderFiles(registration.Registration{Source: registration.SourceOperator, State: registration.StateEnabled,
				Spec: registration.RegistrationSpec{Program: test.program, Providers: []registration.ProviderFacet{{
					Name: test.declaration, Services: []string{storageInventorySource}, Resources: []string{ResourceStore(chat)},
				}}}})
			var reports []string
			reservedStoreReported.Delete(test.program + "\x00" + chat)
			supervisor := &providerSupervisor{file: files[0], p: &runtimeProviders{
				installation: filepath.Join(tools, oasetup.InstallationDeclarationsDir),
				decide:       func(context.Context, string, string, string) bool { return true },
				report:       func(err error) { reports = append(reports, err.Error()) },
			}}
			if got := supervisor.acceptStores(ctx, []string{chat}); !slices.Equal(got, test.want) {
				t.Fatalf("accepted %q, want %q", got, test.want)
			}
			if got := supervisor.filterSetupInventory(ctx, []string{ResourceStore(chat)}); !slices.Equal(got, test.want) {
				t.Fatalf("current stores %q, want %q", got, test.want)
			}
			if len(test.want) == 0 && (len(reports) != 1 || !strings.Contains(reports[0], chat)) {
				t.Fatalf("reports %q, want one line naming %s", reports, chat)
			}
			if len(test.want) != 0 && len(reports) != 0 {
				t.Fatalf("reports %q for Setup's own source", reports)
			}
		})
	}
}
