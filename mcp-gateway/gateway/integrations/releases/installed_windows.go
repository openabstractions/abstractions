package releases

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	msi            = windows.NewLazySystemDLL("msi.dll")
	enumRelated    = msi.NewProc("MsiEnumRelatedProductsW")
	getProductInfo = msi.NewProc("MsiGetProductInfoW")
)

const (
	msiSuccess     = 0
	msiMoreData    = 234
	msiNoMoreItems = 259
)

// Installed is the release and title Windows Installer records for the
// package of upgradeCode; ok is false when none is installed.
func Installed(upgradeCode string) (version, title string, ok bool, err error) {
	products, err := relatedProducts(upgradeCode)
	if err != nil || len(products) == 0 {
		return "", "", false, err
	}
	if len(products) > 1 {
		return "", "", false, errors.New("Windows Installer found multiple packages for this integration.")
	}
	if version, err = productInfo(products[0], "VersionString"); err != nil {
		return "", "", false, err
	}
	if title, err = productInfo(products[0], "ProductName"); err != nil || title == "" {
		title = upgradeCode
	}
	return version, title, true, nil
}

func relatedProducts(upgradeCode string) ([]string, error) {
	// Windows Installer keeps the enumeration's position per thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	upgrade, err := windows.UTF16PtrFromString(upgradeCode)
	if err != nil {
		return nil, err
	}
	var products []string
	for index := uint32(0); ; index++ {
		var code [39]uint16
		result, _, _ := enumRelated.Call(uintptr(unsafe.Pointer(upgrade)), 0, uintptr(index), uintptr(unsafe.Pointer(&code[0])))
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

func productInfo(product, property string) (string, error) {
	code, _ := windows.UTF16PtrFromString(product)
	name, _ := windows.UTF16PtrFromString(property)
	buffer := make([]uint16, 1024)
	size := uint32(len(buffer))
	result, _, _ := getProductInfo.Call(uintptr(unsafe.Pointer(code)), uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	if result == msiMoreData {
		buffer = make([]uint16, size+1)
		size = uint32(len(buffer))
		result, _, _ = getProductInfo.Call(uintptr(unsafe.Pointer(code)), uintptr(unsafe.Pointer(name)),
			uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	}
	if result != msiSuccess {
		return "", fmt.Errorf("Windows Installer product information failed (%d)", result)
	}
	return windows.UTF16ToString(buffer[:size]), nil
}
