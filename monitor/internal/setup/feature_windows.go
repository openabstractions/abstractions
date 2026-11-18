//go:build windows

package setup

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

const oaUpgradeCode = "{CEEF6550-5E44-4E83-8E18-A855C9D941CA}"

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

func querySelectionProviderFeature() (FeatureStatus, string, error) {
	return queryEngineFeature(SelectionEngine)
}

func queryEngineFeature(engine AppID) (FeatureStatus, string, error) {
	if !featureEngine(engine) {
		return FeatureStatus{}, "", errors.New("unknown installed engine feature")
	}
	if runtime.GOARCH != "amd64" {
		return queryAdapter(engineProgram(engine), engineFeatureTitle(engine))
	}
	program, err := os.Executable()
	if err != nil {
		return FeatureStatus{}, "", err
	}
	return engineAdapterPresence(program, engine, engineProgram(engine), engineFeatureTitle(engine)), "", nil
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

// windowsInstallerProduct is the CoreProduct of this PC's Windows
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
