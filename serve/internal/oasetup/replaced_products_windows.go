package oasetup

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go-core/installerchange"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// IntegrationUpgradeCode is the fixed UpgradeCode of the integration
// package of name: the name-based UUID the package build derives from
// https://openabstractions.org/apps/<name>-integration.
func IntegrationUpgradeCode(name string) string {
	// RFC 4122 URL namespace.
	namespace := []byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	h := sha1.New()
	h.Write(namespace)
	h.Write([]byte("https://openabstractions.org/apps/" + name + "-integration"))
	u := h.Sum(nil)[:16]
	u[6] = u[6]&0x0f | 0x50
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("{%X-%X-%X-%X-%X}", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// relatedProducts are the ProductCodes Windows Installer relates to
// upgrade, in every context it reports to this account.
func relatedProducts(upgrade string) ([]string, error) {
	proc := windows.NewLazySystemDLL("msi.dll").NewProc("MsiEnumRelatedProductsW")
	if err := proc.Find(); err != nil {
		return nil, err
	}
	code16, err := windows.UTF16PtrFromString(upgrade)
	if err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var codes []string
	for index := uint32(0); ; index++ {
		var code [39]uint16
		result, _, callErr := proc.Call(uintptr(unsafe.Pointer(code16)), 0, uintptr(index), uintptr(unsafe.Pointer(&code[0])))
		if result == uintptr(windows.ERROR_NO_MORE_ITEMS) {
			return codes, nil
		}
		if result != 0 {
			return nil, msiError(result, callErr)
		}
		codes = append(codes, windows.UTF16ToString(code[:]))
	}
}

// ReplacedProducts reads which per-user products of the replaced
// UpgradeCodes this account still holds while the integration's package is
// installed for the machine, and the machine product's ProductCode. With no
// machine product it answers none: the package's own upgrade removed them.
//
// helper is the program the app's registration names; a per-user copy of
// the integration's own package whose folder holds it stays.
func ReplacedProducts(integration string, replaces []string, helper string, related func(string) ([]string, error), info func(context uintptr, code, property string) (string, error)) (string, []string, error) {
	if len(replaces) == 0 {
		return "", nil, nil
	}
	owners, err := related(IntegrationUpgradeCode(integration))
	if err != nil {
		return "", nil, err
	}
	machine := ""
	for _, code := range owners {
		if _, err := info(msiContextMachine, code, "VersionString"); err == nil {
			machine = code
			break
		}
	}
	if machine == "" {
		return "", nil, nil
	}
	var products []string
	// A per-user copy of the integration's own package with another
	// ProductCode is an older build beside the machine one.
	for _, code := range owners {
		if code == machine || !ProductCodePattern.MatchString(code) {
			continue
		}
		if _, err := info(msiContextUserUnmanaged, code, "VersionString"); err != nil {
			continue
		}
		if folder, err := info(msiContextUserUnmanaged, code, "InstallLocation"); err == nil && underFolder(helper, folder) {
			continue
		}
		products = append(products, code)
	}
	for _, upgrade := range replaces {
		if !ProductCodePattern.MatchString(upgrade) {
			continue
		}
		codes, err := related(upgrade)
		if err != nil {
			return machine, products, err
		}
		for _, code := range codes {
			if !ProductCodePattern.MatchString(code) {
				continue
			}
			if _, err := info(msiContextUserUnmanaged, code, "VersionString"); err == nil {
				products = append(products, code)
			}
		}
	}
	return machine, products, nil
}

// RetireReplacedProducts removes, in this account's own context, each
// per-user product of the integration's replaced UpgradeCodes while its
// package is installed for the machine. Each removal runs the old
// package's upgrade-removal path, so the app's connection, records and
// settings stay.
// It answers how many it removed.
func RetireReplacedProducts(ctx context.Context, integration string, replaces []string, helper string) (int, error) {
	machine, products, err := ReplacedProducts(integration, replaces, helper, relatedProducts, MsiProductInfoIn)
	if err != nil || len(products) == 0 {
		return 0, err
	}
	removed := 0
	var all []error
	for _, code := range products {
		change := installerchange.Change{Kind: "remove", Package: code, Arguments: retireArguments(code, machine)}
		if err := installerchange.Msiexec(ctx, change); err != nil && !restartPending(err) {
			all = append(all, fmt.Errorf("%s: %w", code, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(all...)
}

// retireArguments are msiexec's arguments for the quiet upgrade-removal of
// product beside the machine package: no restart and no restart prompt.
func retireArguments(product, machine string) []string {
	return []string{"/x", product, "/qn", "/norestart", "REBOOT=ReallySuppress",
		"REMOVE=ALL", "UPGRADINGPRODUCTCODE=" + machine, "OAKEEPMAINTENANCE=1"}
}

// restartPending reports msiexec's exit 3010: removed, a restart finishes it.
func restartPending(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == int(windows.ERROR_SUCCESS_REBOOT_REQUIRED)
}

// underFolder reports whether program lies inside folder, as the volume
// answers: a short name, a junction or another spelling of folder counts. A
// question the volume leaves unanswered counts as inside: that package may
// hold the registered helper, and it stays installed.
func underFolder(program, folder string) bool {
	if program == "" || folder == "" {
		return false
	}
	_, inside, err := fileid.InsideRel(program, folder)
	return err != nil || inside
}
