//go:build windows

package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

const oaUpgradeCode = "{CEEF6550-5E44-4E83-8E18-A855C9D941CA}"
const modelHostFeatureID = "ModelHost"

const (
	msiSuccess     = 0
	msiMoreData    = 234
	msiNoMoreItems = 259
	msiLocal       = 3
	msiAbsent      = 2
	msiUnknown     = -1
)

var msi = windows.NewLazySystemDLL("msi.dll")
var enumRelated = msi.NewProc("MsiEnumRelatedProductsW")
var productInfo = msi.NewProc("MsiGetProductInfoW")
var queryFeature = msi.NewProc("MsiQueryFeatureStateW")
var configureFeature = msi.NewProc("MsiConfigureFeatureW")

func queryLemonadeFeature() (FeatureStatus, string, error) {
	return queryEngineFeature(Lemonade)
}

func queryEngineFeature(engine AppID) (FeatureStatus, string, error) {
	switch engine {
	case Lemonade, TheNoise, PyTorch:
		return queryAdapter(engineProgram(engine), engineFeatureTitle(engine))
	default:
		return FeatureStatus{}, "", errors.New("unknown installed engine feature")
	}
}

// queryAdapter reads an adapter every x64 core installs by its program in
// the installation's tools folder (adapterPresence); it queries no Windows Installer product.
func queryAdapter(providerBinary, title string) (FeatureStatus, string, error) {
	if runtime.GOARCH != "amd64" {
		return FeatureStatus{Reason: "The OpenAbstractions " + title + " feature requires Windows x64"}, "", nil
	}
	program, err := os.Executable()
	if err != nil {
		return FeatureStatus{}, "", err
	}
	return adapterPresence(program, providerBinary, title), "", nil
}

func queryModelHostFeature() (FeatureStatus, string, error) {
	program, err := os.Executable()
	if err != nil {
		return FeatureStatus{}, "", err
	}
	return modelHostFeatureAt(program, nil)
}

// modelHostFeatureAt reads the ModelHost feature of the core product
// installed where program runs from, and that product's code.
func modelHostFeatureAt(program string, core CoreProduct) (FeatureStatus, string, error) {
	if runtime.GOARCH != "amd64" {
		return FeatureStatus{Reason: "The OpenAbstractions ModelHost feature requires Windows x64", Unsupported: true}, "", nil
	}
	tools, ok := InstalledTools(program)
	if !ok {
		return FeatureStatus{Reason: "Open the installed OpenAbstractions Panel to add the llama.cpp feature"}, "", nil
	}
	if core == nil {
		core = windowsInstallerProduct
	}
	selected, state, err := core(filepath.Dir(tools), modelHostFeatureID)
	if err != nil {
		return FeatureStatus{}, "", err
	}
	if selected == "" {
		return FeatureStatus{Reason: "Install the current OpenAbstractions core package before adding ModelHost"}, "", nil
	}
	switch state {
	case FeatureAbsent:
		return FeatureStatus{Available: true, Reason: "Add the optional ModelHost feature to this OpenAbstractions installation"}, selected, nil
	case FeatureLocal:
		info, err := os.Lstat(filepath.Join(tools, "modelhostd.exe"))
		if err != nil || !info.Mode().IsRegular() {
			return FeatureStatus{Available: true, Reason: "Repair the ModelHost feature; its provider program is missing"}, selected, nil
		}
		return FeatureStatus{Available: true, Installed: true}, selected, nil
	case FeatureUnknown:
		return FeatureStatus{Reason: "Update the OpenAbstractions core package to one with ModelHost"}, selected, nil
	default:
		return FeatureStatus{Available: true, Reason: "The ModelHost feature must be installed locally"}, selected, nil
	}
}

// windowsInstallerProduct is the CoreProduct of this computer's Windows
// Installer: the OA product whose install location is root.
func windowsInstallerProduct(root, featureID string) (string, FeatureState, error) {
	products, err := relatedProducts(oaUpgradeCode)
	if err != nil {
		return "", FeatureUnknown, err
	}
	var selected string
	for _, product := range products {
		location, err := getProductInfo(product, "InstallLocation")
		if err != nil || !sameInstallPath(location, root) {
			continue
		}
		if selected != "" {
			return "", FeatureUnknown, fmt.Errorf("multiple OA products own install %q", root)
		}
		selected = product
	}
	if selected == "" {
		return "", FeatureUnknown, nil
	}
	feature, _ := windows.UTF16PtrFromString(featureID)
	product, _ := windows.UTF16PtrFromString(selected)
	state, _, _ := queryFeature.Call(uintptr(unsafe.Pointer(product)), uintptr(unsafe.Pointer(feature)))
	switch int32(state) {
	case msiAbsent:
		return selected, FeatureAbsent, nil
	case msiLocal:
		return selected, FeatureLocal, nil
	case msiUnknown:
		return selected, FeatureUnknown, nil
	default:
		return selected, FeatureElsewhere, nil
	}
}

func addModelHostFeature(ctx context.Context) (FeatureStatus, error) {
	status, product, err := queryModelHostFeature()
	if err != nil || status.Installed {
		return status, err
	}
	if !status.Available || product == "" {
		return status, errors.New(status.Reason)
	}
	if err := ctx.Err(); err != nil {
		return status, err
	}
	productText, _ := windows.UTF16PtrFromString(product)
	featureText, _ := windows.UTF16PtrFromString(modelHostFeatureID)
	code, _, _ := configureFeature.Call(uintptr(unsafe.Pointer(productText)), uintptr(unsafe.Pointer(featureText)), msiLocal)
	after, _, inspectErr := queryModelHostFeature()
	if inspectErr != nil {
		return FeatureStatus{}, inspectErr
	}
	if after.Installed {
		return after, nil
	}
	if code != msiSuccess {
		return after, fmt.Errorf("Windows Installer did not add ModelHost (code %d): %s", code, after.Reason)
	}
	return after, fmt.Errorf("Windows Installer returned success but ModelHost is not installed: %s", after.Reason)
}

// relatedProductAt is MsiEnumRelatedProductsW: the product code at index
// among upgrade's related products, written to code.
var relatedProductAt = func(upgrade *uint16, index uint32, code *uint16) uintptr {
	//unchecked: MsiEnumRelatedProductsW returns its error status in result; GetLastError is not this API's status
	result, _, _ := enumRelated.Call(uintptr(unsafe.Pointer(upgrade)), 0, uintptr(index), uintptr(unsafe.Pointer(code)))
	return result
}

// relatedProducts are the product codes Windows Installer relates to
// upgradeCode for this account: its per-user and per-machine installs.
// Windows Installer keeps the enumeration's position per thread and answers
// ERROR_INVALID_PARAMETER (87) to a nonzero index on a thread that did not
// ask for the one before it, so the whole enumeration runs on one thread.
func relatedProducts(upgradeCode string) ([]string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	upgrade, _ := windows.UTF16PtrFromString(upgradeCode)
	var products []string
	for index := uint32(0); ; index++ {
		var code [39]uint16
		result := relatedProductAt(upgrade, index, &code[0])
		switch result {
		case msiSuccess:
			products = append(products, windows.UTF16ToString(code[:]))
		case msiNoMoreItems:
			return products, nil
		default:
			return nil, fmt.Errorf("Windows Installer product enumeration failed (%d)", result)
		}
	}
}

func getProductInfo(product, property string) (string, error) {
	code, _ := windows.UTF16PtrFromString(product)
	name, _ := windows.UTF16PtrFromString(property)
	buffer := make([]uint16, 1024)
	size := uint32(len(buffer))
	result, _, _ := productInfo.Call(uintptr(unsafe.Pointer(code)), uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	if result == msiMoreData {
		buffer = make([]uint16, size+1)
		size = uint32(len(buffer))
		result, _, _ = productInfo.Call(uintptr(unsafe.Pointer(code)), uintptr(unsafe.Pointer(name)),
			uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	}
	if result != msiSuccess {
		return "", fmt.Errorf("Windows Installer product information failed (%d)", result)
	}
	return windows.UTF16ToString(buffer[:size]), nil
}

func sameInstallPath(first, second string) bool {
	if first == "" || second == "" {
		return false
	}
	same, err := identity.SameFile(first, second)
	return err == nil && same
}
