//go:build windows

package product

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"unsafe"

	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"

	identity "github.com/openabstractions/abstraction-identity"
)

// coreUpgradeCode is the OpenAbstractions core package's upgrade code
// (installer/abstraction.wxs), as bootstrap selects the installed runtime.
const coreUpgradeCode = "{CEEF6550-5E44-4E83-8E18-A855C9D941CA}"

// maxCoreProducts bounds the related products read. An account may register
// any number of per-user products under the upgrade code.
const maxCoreProducts = 64

// Windows Installer contexts: managed user, unmanaged user, machine.
var installContexts = [...]uint32{1, 2, 4}

var (
	msiDLL          = windows.NewLazySystemDLL("msi.dll")
	msiEnumRelated  = msiDLL.NewProc("MsiEnumRelatedProductsW")
	msiProductInfoX = msiDLL.NewProc("MsiGetProductInfoExW")
	msiComponentX   = msiDLL.NewProc("MsiGetComponentPathExW")
)

const (
	errorUnknownProduct  = syscall.Errno(1605)
	errorUnknownProperty = syscall.Errno(1608)
	machineContext       = uint32(4)
	componentLocal       = int32(3)
)

// RegisteredToolFolders are the tools folders of the OpenAbstractions core
// installations Windows Installer records for this account and this machine:
// each registered product's InstallLocation, which APPLICATIONFOLDER may put
// anywhere (installer/README.md). The environment moves none of them. A
// per-user record is the account's own to edit, so these folders only add to
// what a guard covers and never give a program product standing.
func RegisteredToolFolders() ([]string, error) {
	// Windows Installer wants successive related-product queries on one
	// thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, proc := range []*windows.LazyProc{msiEnumRelated, msiProductInfoX} {
		if err := proc.Find(); err != nil {
			return nil, err
		}
	}
	return recordedToolFolders(installRecords)
}

// installQueries are the Windows Installer reads RegisteredToolFolders makes:
// the related product at an index of an upgrade code, and a product's
// property in one install context.
type installQueries struct {
	related  func(upgrade string, index uint32) (string, error)
	property func(product string, context uint32, property string) (string, error)
}

// installRecords are this machine's Windows Installer records. Tests replace
// them.
var installRecords = installQueries{relatedProduct, registeredProperty}

func recordedToolFolders(q installQueries) ([]string, error) {
	var folders []string
	for index := uint32(0); ; index++ {
		if index >= maxCoreProducts {
			return folders, errors.New("more registered OpenAbstractions products than are read")
		}
		product, err := q.related(coreUpgradeCode, index)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return folders, nil
		}
		if err != nil {
			return folders, fmt.Errorf("enumerate registered OpenAbstractions products: %w", err)
		}
		for _, context := range installContexts {
			location, err := q.property(product, context, "InstallLocation")
			if errors.Is(err, errorUnknownProduct) || errors.Is(err, errorUnknownProperty) {
				continue
			}
			if err != nil {
				return folders, fmt.Errorf("read the registered OpenAbstractions install location: %w", err)
			}
			if location != "" && filepath.IsAbs(location) {
				folders = append(folders, filepath.Join(filepath.Clean(location), "tools"))
			}
		}
	}
}

// coreToolsComponents are the established x64 key-path component GUIDs
// produced from installer/abstraction.wxs.
var coreToolsComponents = map[string]string{
	"openabstractions.exe":        "{BC296A4F-C77A-5D17-BD3B-36568D5B1727}",
	"openabstractionsw.exe":       "{2C28F8E3-1A67-5148-A732-918456B909BB}",
	"inventoryd.exe":              "{E4B892A5-4859-53CE-83C8-AF2361AE25C3}",
	"modelhostd.exe":              "{2B187FC8-6FF1-5B73-B0CE-A0045BD21E95}",
	"modelpack.exe":               "{7490ED46-63A7-5216-905F-4718430D6112}",
	"openabstractions-mcp.exe":    "{1358F7F6-B86C-5EDF-AA4A-9C14824921A4}",
	"openabstractions-system.exe": "{DC40A021-D26B-4ADE-89BF-0A12F6ABA2C2}",
	"residencyd.exe":              "{138A8D8E-A04A-57F7-A6B0-8F0311A42780}",
}

// MachineInstallOwnsPrograms reports whether Windows Installer records both
// local components of the same installed machine-scope OA product at these
// paths. The caller separately proves file identity, contents and protection.
func MachineInstallOwnsPrograms(ctx context.Context, server, program string) (bool, error) {
	if runtime.GOARCH != "amd64" {
		return false, nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, proc := range []*windows.LazyProc{msiEnumRelated, msiProductInfoX, msiComponentX} {
		if err := proc.Find(); err != nil {
			return false, err
		}
	}
	return machineInstallOwnsPrograms(ctx, server, program, installRecords, machineComponentPath)
}

// coreToolsComponent is the coreToolsComponents entry the file name names,
// compared as identity compares path names, with its key.
func coreToolsComponent(name string) (string, string) {
	for key, component := range coreToolsComponents {
		if identity.SamePathName(name, key) {
			return key, component
		}
	}
	return "", ""
}

func machineInstallOwnsPrograms(ctx context.Context, server, program string, q installQueries, componentPath func(string, string) (string, error)) (bool, error) {
	serverName, serverComponent := coreToolsComponent(filepath.Base(server))
	if serverName != "openabstractions.exe" && serverName != "openabstractionsw.exe" {
		return false, nil
	}
	_, programComponent := coreToolsComponent(filepath.Base(program))
	folder := filepath.Dir(server)
	if programComponent == "" || !InFolder(program, folder) {
		return false, nil
	}
	found := false
	for index := uint32(0); index < maxCoreProducts; index++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		product, err := q.related(coreUpgradeCode, index)
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return found, ctx.Err()
		}
		if err != nil {
			return false, err
		}
		state, err := q.property(product, machineContext, "State")
		if errors.Is(err, errorUnknownProduct) || err == nil && state == "1" {
			continue
		}
		if err != nil {
			return false, err
		}
		if state != "5" {
			continue
		}
		root, err := q.property(product, machineContext, "InstallLocation")
		if err != nil {
			return false, err
		}
		if !filepath.IsAbs(root) || !SameFolder(folder, filepath.Join(root, "tools")) {
			continue
		}
		if found {
			return false, errors.New("more than one registered OA product owns the machine tools folder")
		}
		serverPath, err := componentPath(product, serverComponent)
		if err != nil {
			return false, err
		}
		programPath, err := componentPath(product, programComponent)
		if err != nil {
			return false, err
		}
		if !SameProgram(serverPath, server) || !SameProgram(programPath, program) {
			return false, nil
		}
		found = true
	}
	return false, errors.New("more registered OpenAbstractions products than are read")
}

func machineComponentPath(product, component string) (string, error) {
	productCode, err := windows.UTF16PtrFromString(product)
	if err != nil {
		return "", err
	}
	componentCode, err := windows.UTF16PtrFromString(component)
	if err != nil {
		return "", err
	}
	value := make([]uint16, 32768)
	size := uint32(len(value))
	//unchecked: MsiGetComponentPathExW returns INSTALLSTATE; GetLastError is not its status
	result, _, _ := msiComponentX.Call(uintptr(unsafe.Pointer(productCode)), uintptr(unsafe.Pointer(componentCode)),
		0, uintptr(machineContext), uintptr(unsafe.Pointer(&value[0])), uintptr(unsafe.Pointer(&size)))
	if int32(result) != componentLocal {
		return "", nil
	}
	if size >= uint32(len(value)) {
		return "", errors.New("the installed component path exceeds its bound")
	}
	return windows.UTF16ToString(value[:size]), nil
}

// relatedProduct is MsiEnumRelatedProductsW: the product code at index among
// upgrade's related products.
func relatedProduct(upgrade string, index uint32) (string, error) {
	code, err := windows.UTF16PtrFromString(upgrade)
	if err != nil {
		return "", err
	}
	var product [39]uint16
	//unchecked: MsiEnumRelatedProductsW returns its error status in result; GetLastError is not this API's status
	result, _, _ := msiEnumRelated.Call(uintptr(unsafe.Pointer(code)), 0, uintptr(index), uintptr(unsafe.Pointer(&product[0])))
	if result != 0 {
		return "", syscall.Errno(result)
	}
	return windows.UTF16ToString(product[:]), nil
}

// registeredProperty is MsiGetProductInfoExW for this account's product in
// one context.
func registeredProperty(product string, context uint32, property string) (string, error) {
	code, err := windows.UTF16PtrFromString(product)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(property)
	if err != nil {
		return "", err
	}
	value := make([]uint16, 32768)
	size := uint32(len(value))
	//unchecked: MsiGetProductInfoExW returns its error status in result; GetLastError is not this API's status
	result, _, _ := msiProductInfoX.Call(uintptr(unsafe.Pointer(code)), 0, uintptr(context), uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&value[0])), uintptr(unsafe.Pointer(&size)))
	if result != 0 {
		return "", syscall.Errno(result)
	}
	if size >= uint32(len(value)) {
		return "", errors.New("the registered property exceeds its bound")
	}
	return windows.UTF16ToString(value[:size]), nil
}

// InstalledEngineOffers are the models.json files that Windows Installer
// records for the engine packages installed for everyone (rulings AI and AK,
// decisions/RULING-2026-12-05-package-offers.md change 2). Each is the local
// path of the offers component of the installed product's own version, kept
// only when the same product's program component is the engine's provider
// program in the machine tools folder with product standing. A package
// installed for one account is the account's to edit and gives no file. So
// does a package whose APPLICATIONFOLDER moved it out of the ProgramFiles
// known folder: a folder chosen at install time may be one the person's
// programs write, and the offers name what Download fetches.
func InstalledEngineOffers(ctx context.Context) ([]EngineOffersFile, error) {
	if runtime.GOARCH != "amd64" {
		return nil, nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, proc := range []*windows.LazyProc{msiEnumRelated, msiProductInfoX, msiComponentX} {
		if err := proc.Find(); err != nil {
			return nil, err
		}
	}
	programFiles, err := layout.ProgramFiles()
	if err != nil {
		return nil, err
	}
	return installedEngineOffers(ctx, engineInstallers, installRecords, machineComponentPath, programFiles, InstallFolders())
}

// installedEngineOffers keeps a recorded file only at its package's own place
// under programFiles, a folder only an administrator writes, and only when the
// same product records its program component as the engine's program in
// programFiles' OpenAbstractions tools folder, with standing among protected
// (Shipped). A product that fails either shows no rows, and the returned error
// names it for the log.
func installedEngineOffers(ctx context.Context, engines map[string]EngineInstaller, q installQueries, componentPath func(string, string) (string, error), programFiles string, protected []string) ([]EngineOffersFile, error) {
	var files []EngineOffersFile
	var refused []error
	for _, id := range slices.Sorted(maps.Keys(engines)) {
		engine := engines[id]
		if !engine.Offers || engine.Upgrade == "" {
			continue
		}
		for index := uint32(0); ; index++ {
			if err := ctx.Err(); err != nil {
				return files, err
			}
			if index >= maxCoreProducts {
				return files, fmt.Errorf("more registered %s products than are read", engine.Title)
			}
			product, err := q.related("{"+engine.Upgrade+"}", index)
			if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
				break
			}
			if err != nil {
				return files, fmt.Errorf("enumerate registered %s products: %w", engine.Title, err)
			}
			state, err := q.property(product, machineContext, "State")
			if errors.Is(err, errorUnknownProduct) || errors.Is(err, errorUnknownProperty) {
				continue
			}
			if err != nil {
				return files, err
			}
			if state != "5" {
				continue
			}
			version, err := q.property(product, machineContext, "VersionString")
			if err != nil {
				return files, err
			}
			component := EngineComponent(engine.Upgrade, "offers", version)
			if component == "" {
				continue
			}
			path, err := componentPath(product, component)
			if err != nil {
				return files, err
			}
			if path == "" || !filepath.IsAbs(path) {
				continue
			}
			want := filepath.Join(programFiles, "OpenAbstractions", "engines", id, "offers", version, "models.json")
			if programFiles == "" || !SameProgram(filepath.Clean(path), want) {
				refused = append(refused, fmt.Errorf("the %s package's offers at %s are outside %s and show no rows", engine.Title, path, want))
				continue
			}
			program, err := componentPath(product, EngineComponent(engine.Upgrade, "program", version))
			if err != nil {
				return files, err
			}
			wantProgram := filepath.Join(programFiles, "OpenAbstractions", "tools", engine.Program)
			if program == "" {
				refused = append(refused, fmt.Errorf("the %s package records no local program at %s, so its offers show no rows", engine.Title, wantProgram))
				continue
			}
			if engine.Program == "" || !SameProgram(program, wantProgram) || !Shipped(program, protected, nil, nil) {
				refused = append(refused, fmt.Errorf("the %s package records its program at %s, not the standing %s, so its offers show no rows", engine.Title, program, wantProgram))
				continue
			}
			files = append(files, EngineOffersFile{Engine: id, Product: product, Path: filepath.Clean(path)})
		}
	}
	return files, errors.Join(refused...)
}
