package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// An application's own installer starts the Panel with the application's
// Facade application manifest (`--register-application <file>`) or its name
// (`--remove-application <name>`). The run asks nothing and opens no window
// (application_native.go): the Panel registers or removes the entry with its
// own application.manage. A registration the service refuses is logged.
// Every text shown comes from the manifest file or the registered entry, as
// untrusted text.

// readApplicationManifest reads and checks the installer's manifest file
// before anything is shown. ctx bounds the read of the app's declared host
// program.
func readApplicationManifest(ctx context.Context, path string) (fwire.ApplicationDescriptor, error) {
	file, err := os.Open(path)
	if err != nil {
		return fwire.ApplicationDescriptor{}, fmt.Errorf("the application manifest could not be read: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, appservice.MaxApplicationDescriptorBytes+1))
	if err != nil {
		return fwire.ApplicationDescriptor{}, fmt.Errorf("the application manifest could not be read: %w", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fwire.ApplicationDescriptor{}, err
	}
	localAppData, pictures, err := manifestAccountFolders()
	if err != nil {
		return fwire.ApplicationDescriptor{}, fmt.Errorf("this account's folders could not be read: %w", err)
	}
	folders := manifestFolders{"app": filepath.Dir(absolute), "local_app_data": localAppData, "pictures": pictures}
	official := manifestOfficialProgram(ctx, data, localAppData)
	return appservice.ParseApplicationDescriptorResolving(data, func(value string, program bool) (string, error) {
		if program {
			return folders.resolveProgram(value, official)
		}
		return folders.resolve(value, false)
	})
}

// manifestOfficialProgram is the official program the app this manifest
// registers declares in its kept Panel manifest, placed in this account's local
// application data folder; none for an app that declares none.
func manifestOfficialProgram(ctx context.Context, data []byte, localAppData string) officialProgram {
	var named struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(data, &named) != nil || !validApplicationName(named.Name) || localAppData == "" {
		return officialProgram{}
	}
	official, ok := declaredHostOf(ctx, setup.AppID(named.Name))
	if !ok || official.LocalAppData == "" || official.Signer == "" {
		return officialProgram{}
	}
	return officialProgram{Program: filepath.Join(localAppData, filepath.FromSlash(official.LocalAppData)), Signer: official.Signer}
}

// manifestAccountFolders is accountFolders; a test names its own folders.
var manifestAccountFolders = accountFolders

// reservedTitleRefusal is the one sentence the Panel gives an installer's
// manifest whose title is a product name (reservedTitle): an app may not
// read as OpenAbstractions in the Panel. The refusal is logged and listed in
// Activity.
const reservedTitleRefusal = "This app's title is a name OpenAbstractions uses for itself, so the Panel does not register it."

// applicationDigest identifies one manifest the person saw; "" is none.
func applicationDigest(descriptor *fwire.ApplicationDescriptor) string {
	if descriptor == nil {
		return ""
	}
	raw, _ := json.Marshal(descriptor)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// registeredApplication reads the entry registered under name. readable is
// false when the Panel cannot list the directory.
func registeredApplication(ctx context.Context, apps setupApplications, name string) (entry *fwire.ApplicationDescriptor, readable bool) {
	page, err := apps.Observe(ctx, "", 0)
	if err != nil || page.Outcome != fwire.ApplicationOutcomePage && page.Outcome != fwire.ApplicationOutcomeStale {
		return nil, false
	}
	for _, listed := range page.Applications {
		if listed.Descriptor.Name == name {
			found := listed.Descriptor
			return &found, true
		}
	}
	return nil, true
}

type applicationSettled struct {
	Message string `json:"message"`
}

// applicationConflict is a confirmation the Panel refused, in one sentence:
// the request stays as it was. Any other error is a service failure.
type applicationConflict string

func (c applicationConflict) Error() string { return string(c) }

type applicationUnknown string

func (u applicationUnknown) Error() string { return string(u) }

// applicationChanged refuses a confirmation whose registered entry changed
// after the person saw it; the request waits for a fresh review.
const applicationChanged applicationConflict = "the registered entry changed since this page was shown; reload and review it again"

// writeApplicationOutcome answers one confirmation over HTTP.
func writeApplicationOutcome(w http.ResponseWriter, settled applicationSettled, err error) {
	var conflict applicationConflict
	switch {
	case errors.As(err, &conflict):
		http.Error(w, string(conflict), http.StatusConflict)
	case err != nil:
		panelError(w, err)
	default:
		panelJSON(w, settled)
	}
}

func (p *servicePanel) applicationRoutes(mux *http.ServeMux, key string) {
}

// applicationStart is what the command line asked of this run: a manifest to
// register (and the file it came from) or a name to remove, already checked.
// recorded is the program the installer's own record gave the name to remove
// when the run started (removalRecordedProgram).
type applicationStart struct {
	register *fwire.ApplicationDescriptor
	manifest string
	remove   string
	recorded string
}

// parseApplicationStart checks --register-application and
// --remove-application before anything is applied, and names the request
// they select. A malformed manifest is refused here and never applied. The
// reads take ctx; a start whose ctx ended is not done and names no request.
func parseApplicationStart(ctx context.Context, manifest, remove, page string) (applicationStart, string, error) {
	switch {
	case manifest == "" && remove == "":
		if page == "register-application" || page == "remove-application" {
			return applicationStart{}, "", errors.New("the application page needs --register-application <file> or --remove-application <name>")
		}
		return applicationStart{}, page, nil
	case manifest != "" && remove != "":
		return applicationStart{}, "", errors.New("give --register-application or --remove-application, not both")
	case manifest != "":
		descriptor, err := readApplicationManifest(ctx, manifest)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return applicationStart{}, "", err
		}
		absolute, err := filepath.Abs(manifest)
		if err != nil {
			return applicationStart{}, "", err
		}
		return applicationStart{register: &descriptor, manifest: absolute}, "register-application", nil
	default:
		if !validApplicationName(remove) {
			return applicationStart{}, "", errors.New("the application name to remove is not a registered-name shape")
		}
		recorded := removalRecordedProgram(ctx, remove)
		if err := ctx.Err(); err != nil {
			return applicationStart{}, "", err
		}
		return applicationStart{remove: remove, recorded: recorded}, "remove-application", nil
	}
}

// removalRecordedProgram reads, at request intake, the program the
// installer's Applications record gives name: the record names its manifest,
// and the manifest its program. An uninstaller starts this run without
// waiting and goes on to delete that record and the manifest, so the
// identity is read first and the removal matches against it
// (uninstallerProgram). "" is no record, or one that does not read.
func removalRecordedProgram(ctx context.Context, name string) string {
	manifest := installedRecords()[name]
	if manifest == "" || !filepath.IsAbs(manifest) {
		return ""
	}
	descriptor, err := readApplicationManifest(ctx, manifest)
	if err != nil || descriptor.Name != name {
		return ""
	}
	return descriptor.Program
}

// applicationProbeProgram is a clean absolute path on this platform, used only
// to check a name against the manifest rule.
var applicationProbeProgram = func() string {
	if runtime.GOOS == "windows" {
		return `C:\probe.exe`
	}
	return "/probe"
}()

// validApplicationName holds a removal's name to the manifest's name rule.
func validApplicationName(name string) bool {
	probe := fwire.ApplicationDescriptor{Name: name, Program: applicationProbeProgram, Title: "x"}
	return appservice.ValidApplicationDescriptor(probe) == nil
}
