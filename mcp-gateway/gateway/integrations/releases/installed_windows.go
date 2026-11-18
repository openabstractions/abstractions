package releases

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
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
// package of upgradeCode; ok is false when none is installed. With a
// per-user and a per-machine copy it is the copy that holds the app's name.
func Installed(upgradeCode string) (version, title string, ok bool, err error) {
	product, version, ok, err := holdingProduct(upgradeCode)
	if !ok || err != nil {
		return "", "", false, err
	}
	if title, err = productInfo(product, "ProductName"); err != nil || title == "" {
		title = upgradeCode
	}
	return version, title, true, nil
}

// InstalledProduct is the product code of the installed package of
// upgradeCode that Installed reads, "" when none is installed.
func InstalledProduct(upgradeCode string) (string, error) {
	product, _, _, err := holdingProduct(upgradeCode)
	return product, err
}

// InstalledPackageFile is the package Windows Installer cached for the
// installed copy of upgradeCode, "" when none is installed.
func InstalledPackageFile(upgradeCode string) (string, error) {
	product, _, ok, err := holdingProduct(upgradeCode)
	if !ok || err != nil {
		return "", err
	}
	return productInfo(product, "LocalPackage")
}

// holdingProduct is the product code and version of the installed package
// of upgradeCode that holds the app's name.
func holdingProduct(upgradeCode string) (product, version string, ok bool, err error) {
	products, err := relatedProducts(upgradeCode)
	if err != nil || len(products) == 0 {
		return "", "", false, err
	}
	copies := make([]installedCopy, len(products))
	for i, product := range products {
		if copies[i].version, err = productInfo(product, "VersionString"); err != nil {
			return "", "", false, err
		}
		if len(products) > 1 {
			if copies[i].assignment, err = productInfo(product, "AssignmentType"); err != nil {
				return "", "", false, err
			}
		}
	}
	chosen, err := holdingCopy(copies)
	if err != nil {
		return "", "", false, err
	}
	return products[chosen], copies[chosen].version, true, nil
}

// installedCopy is one installed product's version and Windows Installer
// assignment type: "0" per-user, "1" per-machine.
type installedCopy struct {
	version, assignment string
}

// holdingCopy is the index of the copy that holds the app's name: the only
// copy, or of a per-user and a per-machine copy the per-user one when its
// version is higher, else the per-machine one.
func holdingCopy(copies []installedCopy) (int, error) {
	if len(copies) == 1 {
		return 0, nil
	}
	user, machine := -1, -1
	for i, c := range copies {
		switch {
		case c.assignment == "0" && user < 0:
			user = i
		case c.assignment != "0" && machine < 0:
			machine = i
		default:
			return 0, errors.New("Windows Installer found multiple packages for this integration.")
		}
	}
	if compareVersions(copies[user].version, copies[machine].version) > 0 {
		return user, nil
	}
	return machine, nil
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

// PerUser reports whether the package of upgradeCode that holds its app is
// installed for this account alone: a per-user product with no per-machine
// product of an equal or higher version beside it.
func PerUser(upgradeCode string) (bool, error) {
	products, err := relatedProducts(upgradeCode)
	if err != nil {
		return false, err
	}
	var user, machine string
	for _, product := range products {
		assignment, err := productInfo(product, "AssignmentType")
		if err != nil {
			return false, err
		}
		version, err := productInfo(product, "VersionString")
		if err != nil {
			return false, err
		}
		if assignment == "0" {
			user = version
		} else {
			machine = version
		}
	}
	return user != "" && (machine == "" || compareVersions(user, machine) > 0), nil
}

// compareVersions compares two dotted decimal versions part by part; a
// missing part counts as 0.
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}
