//go:build windows

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// After an update from preview .24 with no engine package beside Setup, the
// model host waits with program:missing. engine install --wanted fetches the
// package its models name from the origin through the runtime's Download
// service; the registration returns at the package's program with its
// models, and its saved Block stands.
func TestWaitingModelHostGetsItsPackageThroughWanted(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.1-24.json", true)
	policy := c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(c.subject(c.old), use, "*", false); err != nil {
		t.Fatal(err)
	}
	if len(c.before.Models) == 0 {
		t.Fatal("the carried model host lists no model")
	}
	// The package is not beside Setup: the installation holds no root.
	protected := filepath.Dir(c.program)
	declaration := readBytes(t, filepath.Join(protected, packageDeclarationFile))
	if err := os.RemoveAll(protected); err != nil {
		t.Fatal(err)
	}
	if err := c.p.adoptAtStartup(c.run.ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.p.discoverProviderRegistrations(c.run.ctx, c.run.d, false); err != nil {
		t.Fatal(err)
	}
	row, ok := programRegistrationNow(c.run.d, c.old)
	if !ok {
		t.Fatal("the carried registration is not read")
	}
	// The supervisor lists a declaration whose program image is gone as
	// program:missing.
	if !programImageMissing(row.Spec.Program) {
		t.Fatalf("the carried registration's program %s is present", row.Spec.Program)
	}
	why := programMissingReason

	entry, archive := providerPackageArchive(t, "llamacpp", map[string][]byte{packageDeclarationFile: declaration})
	entry.Root, entry.Title = true, "OpenAbstractions for llamacpp"
	entry.Offers = append(entry.Offers, struct {
		Model string `json:"model"`
		Title string `json:"title"`
		Files []struct {
			Name     string `json:"name"`
			Artifact struct {
				Digest string `json:"digest"`
			} `json:"artifact"`
		} `json:"files"`
	}{Model: c.before.Models[0].Model})
	named := filepath.Join(t.TempDir(), "OpenAbstractions-for-llamacpp-0.9.1.zip")
	if err := os.Rename(archive, named); err != nil {
		t.Fatal(err)
	}
	body := readBytes(t, named)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, filepath.Base(r.URL.Path), time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(origin.Close)
	newInstallationDir(t)
	releaseRows(t, map[string]string{"llamacpp": named}, func(string) string { return origin.URL + "/" + filepath.Base(named) })
	account := withCatalogEntries(t, entry)
	withEnginePackagesRoot(t)
	saved := wantedDeclarations
	t.Cleanup(func() { wantedDeclarations = saved })
	wantedDeclarations = func(*engineInstallRun) (wire.DeclarationList, error) {
		facet := row.Spec.Providers[0]
		var models []string
		for _, m := range facet.Models {
			models = append(models, m.Model)
		}
		return wire.DeclarationList{Declarations: []wire.DeclarationState{
			{Declaration: wire.Declaration{Name: facet.Name, Models: models}, Why: why}}}, nil
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	var output, diagnostics bytes.Buffer
	if err := engineInstall([]string{"--wanted", "--json", "--endpoint", options.endpoint, "--runtime-program", runtimeExpectation(t).Program}, &output, &diagnostics); err != nil {
		t.Fatalf("engine install --wanted: %v\n%s", err, diagnostics.String())
	}
	c.program = filepath.Join(account, "llamacpp", "llamacpp-provider.exe")
	if _, err := os.Stat(c.program); err != nil {
		t.Fatalf("--wanted placed no root: %v\n%s", err, output.String())
	}

	if !c.p.takePackageNamesOver(c.run.ctx) {
		t.Fatal("the downloaded package did not take the model host over")
	}
	next, ok := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(c.program))
	if !ok || len(next.Spec.Providers) != 1 || next.State != registration.StateEnabled {
		t.Fatalf("the model host at the downloaded program: %+v %v", next, ok)
	}
	if got := next.Spec.Providers[0].Models; !slices.Equal(got, c.before.Models) {
		t.Fatalf("models %q, want %q", got, c.before.Models)
	}
	if r := policy.ReadRule(c.subject(c.program), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the Block did not follow to the downloaded program: %+v", r)
	}
}
