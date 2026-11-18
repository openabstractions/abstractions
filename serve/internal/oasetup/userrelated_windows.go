package oasetup

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

const msiContextUserUnmanaged = 2

const (
	ErrorUnknownProduct  = syscall.Errno(1605)
	ErrorUnknownProperty = syscall.Errno(1608)
)

var procMsiGetProductInfoEx = windows.NewLazySystemDLL("msi.dll").NewProc("MsiGetProductInfoExW")

const CoreUpgradeCode = "{CEEF6550-5E44-4E83-8E18-A855C9D941CA}"

// MSI owns the UpgradeCode relation. Only product codes returned by its native
// resolver are passed through the existing registration/folder reader.
func InstalledCoreProducts() ([]string, error) {
	proc := windows.NewLazySystemDLL("msi.dll").NewProc("MsiEnumRelatedProductsW")
	if err := proc.Find(); err != nil {
		return nil, err
	}
	upgrade, err := windows.UTF16PtrFromString(CoreUpgradeCode)
	if err != nil {
		return nil, err
	}
	// Windows Installer keeps the enumeration's position per thread and
	// answers ERROR_INVALID_PARAMETER (87) to a nonzero index on another one.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var codes []string
	for index := uint32(0); ; index++ {
		var code [39]uint16
		result, _, callErr := proc.Call(uintptr(unsafe.Pointer(upgrade)), 0, uintptr(index), uintptr(unsafe.Pointer(&code[0])))
		if result == uintptr(windows.ERROR_NO_MORE_ITEMS) {
			return codes, nil
		}
		if result != 0 {
			return nil, msiError(result, callErr)
		}
		codes = append(codes, windows.UTF16ToString(code[:]))
	}
}

func InstalledCoreFolders(info ProductInfoFunc, enumerate func() ([]string, error), canonical func() (string, error)) ([]string, []string, error) {
	codes, err := enumerate()
	if err != nil {
		return nil, nil, err
	}
	if len(codes) == 0 {
		return nil, nil, nil
	}
	products, err := RelatedProducts(strings.Join(codes, ";"), info)
	if err != nil {
		return nil, nil, err
	}
	folder, err := canonical()
	if err != nil {
		return nil, nil, err
	}
	return UpgradeFolders(folder, products)
}

var ProductCodePattern = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}$`)

// ProductInfoFunc reads one product property for the current user's per-user
// unmanaged instance.
type ProductInfoFunc func(code, property string) (string, error)

type RelatedProduct struct {
	Code, Location, Version string
}

const msiContextMachine = 4

// MsiProductInfo is MsiGetProductInfoExW with the current user and the per-user
// unmanaged context. It only reads registration.
func MsiProductInfo(code, property string) (string, error) {
	return MsiProductInfoIn(msiContextUserUnmanaged, code, property)
}

// msiMachineProductInfo reads a per-machine product's registration.
func msiMachineProductInfo(code, property string) (string, error) {
	return MsiProductInfoIn(msiContextMachine, code, property)
}

func MsiProductInfoIn(context uintptr, code, property string) (string, error) {
	if err := procMsiGetProductInfoEx.Find(); err != nil {
		return "", err
	}
	c, err := windows.UTF16PtrFromString(code)
	if err != nil {
		return "", err
	}
	p, err := windows.UTF16PtrFromString(property)
	if err != nil {
		return "", err
	}
	var size uint32
	r, _, callErr := procMsiGetProductInfoEx.Call(uintptr(unsafe.Pointer(c)), 0, context,
		uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return "", msiError(r, callErr)
	}
	buf := make([]uint16, size+1)
	size = uint32(len(buf))
	r, _, callErr = procMsiGetProductInfoEx.Call(uintptr(unsafe.Pointer(c)), 0, context,
		uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return "", msiError(r, callErr)
	}
	return windows.UTF16ToString(buf[:size]), nil
}

// msiError is the MSI return code, which errors.Is matches, with the call's
// last error added when it names a different failure.
func msiError(code uintptr, lastErr error) error {
	status := syscall.Errno(code)
	if errno, ok := lastErr.(syscall.Errno); !ok || errno == 0 || errno == status {
		return status
	}
	return fmt.Errorf("%w (last error: %v)", status, lastErr)
}

func RelatedProductCodes(list string) ([]string, error) {
	var codes []string
	seen := map[string]bool{}
	for _, code := range strings.Split(list, ";") {
		if !ProductCodePattern.MatchString(code) {
			return nil, fmt.Errorf("related products %q are not ProductCode GUIDs separated by semicolons", list)
		}
		code = strings.ToUpper(code)
		if !seen[code] {
			seen[code] = true
			codes = append(codes, code)
		}
	}
	return codes, nil
}

// RelatedProducts reads each related product's version and recorded folder. A
// product that is not registered for this account means the upgrade detection
// and the registration disagree, and nothing can be targeted safely.
func RelatedProducts(list string, info ProductInfoFunc) ([]RelatedProduct, error) {
	codes, err := RelatedProductCodes(list)
	if err != nil {
		return nil, err
	}
	var out []RelatedProduct
	for _, code := range codes {
		version, err := info(code, "VersionString")
		if errors.Is(err, ErrorUnknownProduct) {
			return nil, fmt.Errorf("related product %s is not installed for this account", code)
		}
		if err != nil {
			return nil, fmt.Errorf("read the version of related product %s: %w", code, err)
		}
		location, err := info(code, "InstallLocation")
		if errors.Is(err, ErrorUnknownProperty) {
			location, err = "", nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the install location of related product %s: %w", code, err)
		}
		out = append(out, RelatedProduct{Code: code, Location: location, Version: version})
	}
	return out, nil
}

// UpgradeFolders is the incoming package's folder and every related product's
// recorded folder, each validated and listed once. A product with no recorded
// folder is named in a note.
func UpgradeFolders(folder string, related []RelatedProduct) ([]string, []string, error) {
	root, err := UserInstallFolder(folder)
	if err != nil {
		return nil, nil, err
	}
	folders := []string{root}
	var notes []string
	for _, p := range related {
		if p.Location == "" {
			notes = append(notes, fmt.Sprintf("related product %s %s records no install location; only %s is covered", p.Code, p.Version, root))
			continue
		}
		location, err := UserInstallFolder(p.Location)
		if err != nil {
			return nil, nil, fmt.Errorf("related product %s: %w", p.Code, err)
		}
		if !containsFolder(folders, location) {
			folders = append(folders, location)
		}
	}
	return folders, notes, nil
}

// UserInstallFolder accepts the MSI-formatted install folder. The installer
// passes "[APPLICATIONFOLDER]." so the property's trailing backslash does not
// escape the closing quote; Clean removes the dot.
func UserInstallFolder(folder string) (string, error) {
	if strings.ContainsRune(folder, '"') {
		return "", fmt.Errorf("install folder %q contains a quote; the command line was split incorrectly", folder)
	}
	if !filepath.IsAbs(folder) {
		return "", fmt.Errorf("install folder %q is not an absolute path", folder)
	}
	clean := filepath.Clean(folder)
	if filepath.Dir(clean) == clean {
		return "", fmt.Errorf("install folder %q is a volume root; refusing to cover every folder on it", folder)
	}
	path, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return "", err
	}
	attributes, err := windows.GetFileAttributes(path)
	if err == nil && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", fmt.Errorf("install folder %q is a reparse point; choose a regular local folder in the installer, such as a new folder under Program Files", folder)
	}
	if err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return "", fmt.Errorf("inspect install folder %q: %w", folder, err)
	}
	return fileid.CanonicalProgramPath(clean), nil
}

// containsFolder reports whether folders already lists folder: by file
// identity when both exist (identity.SameFile), and by name when either is
// still to be created, as the incoming package's folder can be
// (identity.SamePathName).
func containsFolder(folders []string, folder string) bool {
	for _, f := range folders {
		if same, err := identity.SameFile(f, folder); err == nil {
			if same {
				return true
			}
			continue
		}
		if identity.SamePathName(strings.TrimRight(f, `\/`), strings.TrimRight(folder, `\/`)) {
			return true
		}
	}
	return false
}
