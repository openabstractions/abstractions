package product

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// Product standing is the one rule serve and the Panel apply to decide that
// a program file is one OpenAbstractions shipped (A-SEC6): such a program
// may read by a product name, show no Publisher line in a prompt and rank as
// a shipped engine. A folder only an administrator writes (InstallFolders)
// vouches for its files by path. Any other folder, including the per-user
// installation's (UserInstallFolder) and the running program's own folder
// when it is one of those, vouches only for a file Windows verifies with the
// running program's own signer (SameSigner). A program any user-level
// process could drop into a folder never gains standing from the folder.

// InstallFolders are the folders whose programs have product standing by
// path, because only an administrator writes them. On Windows it is the
// per-machine installation, named by the ProgramFiles known folder
// (layout.ProgramFiles); the ProgramFiles variable is the starting program's
// choice and moves nothing here. On Linux and macOS it is the running
// program's own folder when root alone can change it and every folder above
// it (programfiles.RootOnly): an installation root placed by root. A per-user
// installation under the person's home has none.
func InstallFolders() []string {
	if runtime.GOOS != "windows" {
		return rootInstallFolders()
	}
	if dir, err := layout.ProgramFiles(); err == nil {
		return []string{filepath.Join(dir, "OpenAbstractions", "tools")}
	}
	return nil
}

// AccountInstallFolder is the per-user installation's folder on Windows under
// the account's recorded profile (layout.AccountLocalAppData), whatever
// USERPROFILE and LOCALAPPDATA say. It is "" elsewhere and when the profile
// cannot be read.
func AccountInstallFolder() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	if dir, err := layout.AccountLocalAppData(); err == nil {
		return filepath.Join(dir, "Programs", "OpenAbstractions", "tools")
	}
	return ""
}

// InstalledToolFolders are the Windows folders an installed OpenAbstractions
// Panel may sit in: InstallFolders, AccountInstallFolder, UserInstallFolder
// and the installations Windows Installer records (RegisteredToolFolders).
// The Panel's loopback guard and the journeys' tools copy read the one list.
// It decides only what is guarded and grants no standing. With an error it
// still returns every folder it found.
func InstalledToolFolders() ([]string, error) {
	if runtime.GOOS != "windows" {
		return nil, nil
	}
	folders := append(InstallFolders(), AccountInstallFolder(), UserInstallFolder())
	registered, err := RegisteredToolFolders()
	return append(folders, registered...), err
}

// UserInstallFolder is the per-user installation's folder on Windows, which
// any program the person runs may write.
func UserInstallFolder() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	if dir, err := layout.LocalAppData(); err == nil {
		return filepath.Join(dir, "Programs", "OpenAbstractions", "tools")
	}
	return ""
}

// SameFolder reports whether two absolute folder paths name the same folder.
// It compares names with 8.3 aliases expanded and follows no junction or
// other link: a link to an administrator's folder is not that folder, since
// whoever made the link may point it elsewhere.
func SameFolder(a, b string) bool {
	return sameName(a, b)
}

// SameProgram reports whether two absolute program paths name one of
// OpenAbstractions' own programs alike, as SameFolder compares folders: 8.3
// aliases expand, and no junction or other link is followed. A process
// started through a junction keeps that spelling, and its maker may point
// the junction at OpenAbstractions' folder afterwards, so file identity
// cannot vouch for it. Empty, relative and invalid paths never match.
func SameProgram(a, b string) bool {
	return sameName(a, b)
}

func sameName(a, b string) bool {
	if a == "" || b == "" || !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	a, b = identity.NormalizeSubjectProgram(filepath.Clean(a)), identity.NormalizeSubjectProgram(filepath.Clean(b))
	return identity.ValidSubjectProgram(a) && identity.ValidSubjectProgram(b) && identity.SamePathName(a, b)
}

// InFolder reports whether an absolute program path sits directly in folder,
// as SameFolder compares folders.
func InFolder(program, folder string) bool {
	if program == "" || !filepath.IsAbs(program) {
		return false
	}
	return SameFolder(filepath.Dir(filepath.Clean(program)), folder)
}

// Shipped reports whether program has product standing: it sits directly in
// one of protected, folders only an administrator writes, or directly in one
// of signed and sameSigner verifies its file. Callers pass InstallFolders,
// their own folder and UserInstallFolder, and SameSigner, or a test's
// replacements. An empty or relative program has none.
func Shipped(program string, protected, signed []string, sameSigner func(string) bool) bool {
	if program == "" || !filepath.IsAbs(program) {
		return false
	}
	for _, folder := range protected {
		if InFolder(program, folder) {
			return true
		}
	}
	for _, folder := range signed {
		if InFolder(program, folder) {
			return sameSigner != nil && sameSigner(program)
		}
	}
	return false
}

// Protected reports whether folder is one of protected, as SameFolder
// compares folders.
func Protected(folder string, protected []string) bool {
	for _, p := range protected {
		if SameFolder(folder, p) {
			return true
		}
	}
	return false
}

// signerAge is how long a signer answer is kept for one file identity.
const signerAge = 10 * time.Minute

// publisher names the publisher of a verified signature: the publisher key on
// Windows, the Developer ID team on macOS, the release subject and issuer on
// Linux, or the key id of a listed development certificate. A zero Key
// vouches for nothing. A use that needs the product as well compares whole
// verdicts (team and signing identifier on macOS).
type publisher struct {
	Key string
}

type signerAnswer struct {
	at     time.Time
	signer publisher
}

var (
	signerMu      sync.Mutex
	runningSigner *signerAnswer
	fileSigners   = map[string]signerAnswer{}
	// executable is the running program's file; a test replaces it.
	executable = os.Executable
	// fileSigner is a file's verified signer, zero for none; a test
	// replaces it.
	fileSigner = verifiedSigner
	// heldSigner is fileSigner for a file the caller holds open; a test
	// replaces it.
	heldSigner = verifiedHeldSigner
	// readSelfSigner reads the running program's own signer; a test replaces
	// it.
	readSelfSigner = runningProgramSigner
)

// signerCacheKey keys an answer by the file's path and its file identity
// (identity.ProgramKey), so a file replaced at the same path misses the cache
// and is verified again.
func signerCacheKey(program string) string {
	return program + "\x00" + identity.ProgramKey(program)
}

// Signed reports a program file whose signature identity verifies as trusted.
// On Windows that is an embedded signer, by SameSigner's verification and
// without its cache; a catalog-signed or unsigned file reads false. On Linux
// it is identity's detached-signature verdict (path.p7s): OA's release
// certificate, or a developer certificate on the machine's trust list.
// Another maker's signature, a changed file and a missing signature read
// false there. Every other platform reads false. Signed names a cause in a
// log line; standing compares signers (SameSigner).
func Signed(program string) bool {
	ok, _ := SignedVerdict(program)
	return ok
}

// SignedVerdict is Signed with identity's reason for a false answer, for a
// log line naming why a program has no standing.
func SignedVerdict(program string) (bool, string) {
	if program == "" {
		return false, "no program"
	}
	switch runtime.GOOS {
	case "windows":
		if fileSigner(program).Key != "" {
			return true, ""
		}
		return false, "no trusted embedded signature"
	case "linux":
		ensureReleaseSigner()
		return linuxVerdict(program)
	}
	return false, "this platform reads no signature for standing"
}

// linuxVerdict is identity's verdict on a Linux program file; a test replaces
// it.
var linuxVerdict = func(program string) (bool, string) {
	f, err := identity.OpenProgramFile(program)
	if err != nil {
		return false, err.Error()
	}
	defer f.Close()
	code, _, err := identity.VerifyHeldFile(f, nil)
	switch {
	case err != nil:
		return false, err.Error()
	case !code.Trusted:
		if code.Status == "" {
			return false, "unsigned"
		}
		return false, code.Status
	}
	return true, ""
}

var releaseSignerOnce sync.Once

// releaseAnchor is OA's Linux release authority and subject; a test replaces
// it, and nil leaves identity's anchor as the process set it.
var releaseAnchor = ownpublisher.LinuxReleaseAnchor

// ensureReleaseSigner names OA's Linux release certificate to identity once
// in each process that reads a signer, so a process that reads packages
// before or without the runtime's rights start still knows OA's release
// signature.
func ensureReleaseSigner() {
	releaseSignerOnce.Do(func() {
		if releaseAnchor != nil {
			identity.SetReleaseSigner(releaseAnchor())
		}
	})
}

// SameSignerAs reports a program file verified with the same signer as
// reference, an explicit file such as the moved image of the running
// program. os.Executable names the original path after a rename, so it
// cannot stand for a moved image. Both files are verified now, without
// SameSigner's cache. An unsigned reference vouches for nothing.
func SameSignerAs(program, reference string) bool {
	if program == "" || reference == "" {
		return false
	}
	key := fileSigner(reference).Key
	return key != "" && fileSigner(program).Key == key
}

// SameSigner reports a program file verified with the running program's own
// signer (publisher.Key): on Windows the embedded publisher key, on macOS the
// Developer ID team, on Linux the release subject, and on each the listed
// development certificate a development build carries. An unsigned running
// program, a missing file and a file of another signer vouch for nothing.
// Each answer is kept for ten minutes under the file's path and identity.
func SameSigner(program string) bool {
	self, file := signersOf(program)
	return self.Key != "" && file.Key == self.Key
}

func signersOf(program string) (self, file publisher) {
	if program == "" {
		return publisher{}, publisher{}
	}
	now := time.Now()
	self = selfSigner(now).signer
	if self.Key == "" {
		return publisher{}, publisher{}
	}
	cacheKey := signerCacheKey(program)
	signerMu.Lock()
	known, ok := fileSigners[cacheKey]
	signerMu.Unlock()
	if !ok || now.Sub(known.at) >= signerAge {
		known = signerAnswer{at: now, signer: fileSigner(program)}
		signerMu.Lock()
		if len(fileSigners) >= 64 {
			clear(fileSigners)
		}
		fileSigners[cacheKey] = known
		signerMu.Unlock()
	}
	return self, known.signer
}

// SameSignerHeld is SameSigner for a regular file the caller holds open. It
// verifies the bytes the handle names, without SameSigner's per-file cache,
// so the answer covers that file and no other a path could name before or
// after. A caller that records the file's identity reads it from the same
// handle.
func SameSignerHeld(f *os.File) bool {
	if f == nil {
		return false
	}
	self := selfSigner(time.Now()).signer
	return self.Key != "" && heldSigner(f).Key == self.Key
}

// selfSigner is the running program's own signer, kept for signerAge.
func selfSigner(now time.Time) *signerAnswer {
	signerMu.Lock()
	self := runningSigner
	signerMu.Unlock()
	if self != nil && now.Sub(self.at) < signerAge {
		return self
	}
	self = &signerAnswer{at: now, signer: readSelfSigner()}
	signerMu.Lock()
	runningSigner = self
	signerMu.Unlock()
	return self
}

// heldPathSigner opens program and reads the signer of the held file.
func heldPathSigner(program string) publisher {
	f, err := identity.OpenProgramFile(program)
	if err != nil {
		return publisher{}
	}
	defer f.Close()
	return heldSigner(f)
}
