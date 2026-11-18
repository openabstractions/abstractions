//go:build windows

package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

// windowsDevStore keeps development keys in Cert:\CurrentUser\My: a
// non-exportable CNG key with a self-signed code-signing certificate.
type windowsDevStore struct{}

func devStore() devKeyStore { return windowsDevStore{} }

// devStoreScript makes the key. It reads the publisher from the
// environment, so no publisher text becomes script text, and removes the
// copy New-SelfSignedCertificate also places in the intermediate store.
const devStoreScript = `$ErrorActionPreference = 'Stop'
$c = New-SelfSignedCertificate -Type CodeSigningCert -Subject ('CN=' + $env:OA_DEV_PUBLISHER + ' (OpenAbstractions development)') ` +
	`-CertStoreLocation Cert:\CurrentUser\My -KeyExportPolicy NonExportable -Provider 'Microsoft Software Key Storage Provider' ` +
	`-KeyAlgorithm RSA -KeyLength 3072 -HashAlgorithm SHA256 -NotAfter (Get-Date).AddYears(10)
Remove-Item ('Cert:\CurrentUser\CA\' + $c.Thumbprint) -ErrorAction SilentlyContinue
[Convert]::ToBase64String($c.RawData)`

func (windowsDevStore) create(publisher, _ string) ([]byte, bool, error) {
	cmd := childproc.Hidden(exec.Command(powershellPath(), "-NoProfile", "-NonInteractive", "-Command", devStoreScript))
	cmd.Env = append(os.Environ(), "OA_DEV_PUBLISHER="+publisher)
	out, err := cmd.Output()
	if err != nil {
		return nil, false, fmt.Errorf("the key was not made in your certificate store: %w", err)
	}
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil || len(der) == 0 {
		return nil, false, errors.New("the key was made but its certificate could not be read")
	}
	return der, true, nil
}

// signable finds the certificate in Cert:\CurrentUser\My and reports its
// SHA-1 thumbprint when this account holds its private key.
func (windowsDevStore) signable(public []byte) (string, bool) {
	name, _ := windows.UTF16PtrFromString("MY")
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM, 0, 0,
		windows.CERT_SYSTEM_STORE_CURRENT_USER|windows.CERT_STORE_READONLY_FLAG|windows.CERT_STORE_OPEN_EXISTING_FLAG, uintptr(unsafe.Pointer(name)))
	if err != nil {
		return "", false
	}
	defer windows.CertCloseStore(store, 0)
	var cert *windows.CertContext
	for {
		cert, err = windows.CertEnumCertificatesInStore(store, cert)
		if err != nil || cert == nil {
			return "", false
		}
		der := unsafe.Slice(cert.EncodedCert, cert.Length)
		if !bytes.Equal(der, public) {
			continue
		}
		var size uint32
		ok, _, _ := procCertGetCertificateContextProperty.Call(uintptr(unsafe.Pointer(cert)), certKeyProvInfoPropID, 0, uintptr(unsafe.Pointer(&size)))
		held := ok != 0 && size > 0
		windows.CertFreeCertificateContext(cert)
		if !held {
			return "", false
		}
		sum := sha1.Sum(public)
		return strings.ToUpper(hex.EncodeToString(sum[:])), true
	}
}

func (s windowsDevStore) remove(public []byte) error {
	thumb, ok := s.signable(public)
	if !ok {
		return nil
	}
	cmd := childproc.Hidden(exec.Command(powershellPath(), "-NoProfile", "-NonInteractive", "-Command",
		`$ErrorActionPreference = 'Stop'; Remove-Item ('Cert:\CurrentUser\My\' + $env:OA_DEV_THUMBPRINT) -DeleteKey`))
	cmd.Env = append(os.Environ(), "OA_DEV_THUMBPRINT="+thumb)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (windowsDevStore) signingLine(thumbprint string) string {
	return "signtool sign /fd SHA256 /sha1 " + thumbprint + " <file>"
}

// powershellPath is Windows PowerShell under the system folder.
func powershellPath() string {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return "powershell.exe"
	}
	return filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
}

// devAccount is this account's SID.
func devAccount() string {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return ""
	}
	return user.User.Sid.String()
}

// devTrustFolderSDDL grants SYSTEM and Administrators full control and
// Users read, with no inheritance from above.
const devTrustFolderSDDL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"

// ensureDevTrustFolder creates folder administrator-only when missing and
// holds it and every folder above it, opened without following a link and
// without delete sharing, until release: a junction among them is refused,
// and none can be renamed or replaced while the caller writes. A folder that
// exists and fails the administrator-only folder check gets Administrators
// as owner and the protected list folder DACL, and is checked again; one
// that still fails is refused. Entries another account placed in it keep
// their owner, and the list reader ignores them.
func ensureDevTrustFolder(folder string) (release func(), err error) {
	if err := createMissingFolders(filepath.Dir(folder)); err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(devTrustFolderSDDL)
	if err != nil {
		return nil, err
	}
	attrs := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	p, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return nil, err
	}
	parents, err := holdHandoverFolders(folder)
	if err != nil {
		return nil, fmt.Errorf("the trust list folder %s: %w", folder, err)
	}
	defer parents()
	if err := windows.CreateDirectory(p, attrs); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return nil, fmt.Errorf("create %s: %w", folder, err)
	}
	held, err := holdHandoverFolders(filepath.Join(folder, "entry"))
	if err != nil {
		return nil, fmt.Errorf("the trust list folder %s: %w", folder, err)
	}
	defer func() {
		if err != nil {
			held()
		}
	}()
	if devTrustFolderCheck(folder) == nil {
		return held, nil
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return nil, err
	}
	// The repair opens the folder itself, never what a link or junction
	// at its name points to, and sets owner and DACL through that handle.
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("the trust list folder %s is not administrator-only and could not be repaired: %w", folder, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return nil, fmt.Errorf("the trust list folder %s is a link, a junction or a file, and is refused", folder)
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		admins, nil, dacl, nil); err != nil {
		return nil, fmt.Errorf("the trust list folder %s is not administrator-only and could not be repaired: %w", folder, err)
	}
	if err := devTrustFolderCheck(folder); err != nil {
		return nil, fmt.Errorf("the trust list folder %s is not administrator-only: %w", folder, err)
	}
	return held, nil
}

// createMissingFolders creates each missing folder of dir from the top
// down. A folder that exists, a junction included, is left for the hold
// that follows to judge.
func createMissingFolders(dir string) error {
	var missing []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

// holdDevTrustFolder holds folder and every folder above it as
// ensureDevTrustFolder does, creating nothing.
func holdDevTrustFolder(folder string) (func(), error) {
	return holdHandoverFolders(filepath.Join(folder, "entry"))
}

// devTrustFolderCheck is the check the list reader applies to the folder.
// Tests replace it.
var devTrustFolderCheck = func(folder string) error {
	return trustedpath.CheckFolderWithin(folder, trustedpath.MachineOwners())
}

// holdHandoverFolders opens every folder above path, from the volume root
// down, without following a link, refuses a junction or other reparse
// point among them, and holds each open without delete sharing until
// release, so none can be renamed or replaced while the entry is read.
func holdHandoverFolders(path string) (release func(), err error) {
	var held []windows.Handle
	release = func() {
		for _, h := range held {
			windows.CloseHandle(h)
		}
	}
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	var dirs []string
	for dir := filepath.Dir(clean); len(dir) > len(volume)+1; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		p, err := windows.UTF16PtrFromString(dirs[i])
		if err != nil {
			release()
			return nil, err
		}
		h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
			windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			release()
			return nil, fmt.Errorf("the entry file's folder %s: %w", dirs[i], err)
		}
		held = append(held, h)
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			release()
			return nil, err
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			release()
			return nil, fmt.Errorf("the entry file's folder %s is a link or junction", dirs[i])
		}
	}
	return release, nil
}

// consumeDevHandover opens path once without following a link, refuses a
// reparse point, a folder and a file with more than one name, reads at most
// one entry and a byte, hands the bytes to use and, when use succeeds,
// deletes the file through the same handle.
func consumeDevHandover(path string, use func([]byte) error) error {
	release, err := holdHandoverFolders(path)
	if err != nil {
		return err
	}
	defer release()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.DELETE, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return fmt.Errorf("the entry file: %w", err)
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 {
		return errors.New("the entry file is a link, a folder or has more than one name")
	}
	raw, err := io.ReadAll(io.LimitReader(f, identity.MaxDevTrustEntryBytes+1))
	if err != nil {
		return err
	}
	if err := use(raw); err != nil {
		return err
	}
	remove := uint8(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1)
}

// elevationParameters is args as one command line, each argument quoted
// as the C runtime and CommandLineToArgvW parse it.
func elevationParameters(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = windows.EscapeArg(a)
	}
	return strings.Join(quoted, " ")
}

// elevateSelf runs this program with args through the administrator prompt
// and waits for it. A non-zero exit status is an error.
func elevateSelf(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(self)
	params, err := windows.UTF16PtrFromString(elevationParameters(args))
	if err != nil {
		return err
	}
	info := devShellExecuteInfo{mask: 0x40 | 0x100, verb: verb, file: file, parameters: params}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, callErr := procDevShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return errors.New("administrator approval was declined")
		}
		return callErr
	}
	if info.process == 0 {
		return errors.New("the elevated step started with no process handle")
	}
	defer windows.CloseHandle(info.process)
	if _, err := windows.WaitForSingleObject(info.process, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.process, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the elevated step ended with status %d", code)
	}
	return nil
}

// certKeyProvInfoPropID is CERT_KEY_PROV_INFO_PROP_ID.
const certKeyProvInfoPropID = 2

var procCertGetCertificateContextProperty = windows.NewLazySystemDLL("crypt32.dll").NewProc("CertGetCertificateContextProperty")

var procDevShellExecuteExW = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// devShellExecuteInfo is SHELLEXECUTEINFOW on 64-bit Windows.
type devShellExecuteInfo struct {
	size       uint32
	mask       uint32
	window     windows.Handle
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instance   windows.Handle
	idList     uintptr
	class      *uint16
	classKey   windows.Handle
	hotKey     uint32
	icon       windows.Handle
	process    windows.Handle
}
