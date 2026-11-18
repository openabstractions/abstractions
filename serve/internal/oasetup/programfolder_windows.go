package oasetup

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

// programFolderSDDL is machineUpgradeSDDL with read and run for all app
// packages and all restricted app packages, as Program Files gives them.
const programFolderSDDL = MachineUpgradeSDDL + "(A;OICI;0x1200a9;;;AC)(A;OICI;0x1200a9;;;S-1-15-2-2)"

// trustedInstallerSID is NT SERVICE\TrustedInstaller.
const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// programFolderEntries are the folders the package installs into the chosen
// folder; no file lies in the chosen folder itself.
var programFolderEntries = []string{"tools", "catalogs", "catalog", "packages", "examples", "dev"}

// movedAsideName matches an object a repair moved aside.
var movedAsideName = regexp.MustCompile(`\.untrusted-[0-9]+$`)

// programFolderOwner reports the owners and grantees a program folder may
// name: SYSTEM, Administrators and TrustedInstaller.
func programFolderOwner(_, sid string) bool {
	return administrativeOwnerSID("", sid) || sid == trustedInstallerSID
}

// standardProgramFolder is Program Files\OpenAbstractions.
func standardProgramFolder() (string, error) {
	files, err := layout.ProgramFiles()
	if err != nil {
		return "", err
	}
	return filepath.Join(files, "OpenAbstractions"), nil
}

// sameProgramFolder reports whether dir is the folder standard: by file
// identity when both exist, by name when either does not exist yet.
func sameProgramFolder(dir, standard string) bool {
	if same, err := identity.SameFile(dir, standard); err == nil {
		return same
	}
	return identity.SamePathName(dir, standard)
}

func programFolderMachineOps() MachineFolderOps {
	return MachineFolderOps{Owner: "S-1-5-32-544", Sddl: programFolderSDDL, Trusted: programFolderOwner, Now: time.Now}
}

// repairProgramFolderCommand applies the rule to the chosen folder dir, or,
// with rollback, removes the folders a rolled-back install created there.
// installer says the installer names the product installed or upgraded.
func repairProgramFolderCommand(output io.Writer, dir string, rollback, installer bool) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("repair-machine-folder: an administrator token is required")
	}
	dir = filepath.Clean(dir)
	standard, err := standardProgramFolder()
	if err != nil {
		return err
	}
	if sameProgramFolder(dir, standard) {
		return printLine(output, dir+" is the standard program folder")
	}
	command := "service repair-machine-folder --program"
	var notes []string
	if rollback {
		command += "-rollback"
		notes, err = RollbackProgramFolder(dir, programFolderMachineOps())
	} else {
		enablePrivileges("SeBackupPrivilege", "SeRestorePrivilege", "SeTakeOwnershipPrivilege")
		notes, err = RepairProgramFolder(dir, installer, ProgramFolderVolume, programFolderMachineOps())
	}
	for _, note := range notes {
		RecordInstallerNote(InstallerActionsPath, "machine", command, note, time.Now())
		if perr := printLine(output, note); perr != nil {
			return errors.Join(err, perr)
		}
	}
	return err
}

// ProgramFolderVolume refuses a folder whose drive cannot hold the rule.
func ProgramFolderVolume(dir string) error {
	if !filepath.IsAbs(dir) || strings.HasPrefix(dir, `\\`) {
		return fmt.Errorf("%s is not a folder on a local drive; a machine install needs one", dir)
	}
	if filepath.Clean(filepath.VolumeName(dir)+`\`) == dir {
		return fmt.Errorf("%s is a drive root; a machine install needs a folder", dir)
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	buf := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(p, &buf[0], uint32(len(buf))); err != nil {
		return fmt.Errorf("read the drive of %s: %w", dir, err)
	}
	if windows.GetDriveType(&buf[0]) == windows.DRIVE_REMOTE {
		return fmt.Errorf("%s is on a network drive; a machine install needs a local drive", dir)
	}
	var flags uint32
	if err := windows.GetVolumeInformation(&buf[0], nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return fmt.Errorf("read the drive of %s: %w", dir, err)
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return fmt.Errorf("the drive of %s keeps no access lists (FAT or exFAT); a machine install needs NTFS or ReFS", dir)
	}
	return nil
}

// programFolderInstalled reports whether dir holds this installation: its
// tools folder is a plain folder that a trusted owner owns, or that the
// installer names as installed or upgraded, on a drive that may keep no
// owners.
func programFolderInstalled(dir string, installer bool, ops MachineFolderOps) bool {
	tools := dir + `\tools`
	info, err := os.Lstat(tools)
	if err != nil || !info.IsDir() || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return false
	}
	if installer {
		return true
	}
	h, err := OpenAsItself(tools, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	o, err := programObject(h)
	return err == nil && !o.link && o.folder && ops.Trusted(tools, o.owner)
}

// RepairProgramFolder applies ops' rule to dir and to the package's folders
// in it. In a folder that holds this installation, a cause that stops the
// rule is a warning note and nothing is refused.
func RepairProgramFolder(dir string, installer bool, volume func(string) error, ops MachineFolderOps) ([]string, error) {
	installed := programFolderInstalled(dir, installer, ops)
	notes, err := applyProgramFolderRule(dir, installed, volume, ops)
	if err != nil && installed {
		return append(notes, fmt.Sprintf("warning: %v; the update goes on and %s keeps the access it had", err, dir)), nil
	}
	return notes, err
}

func applyProgramFolderRule(dir string, installed bool, volume func(string) error, ops MachineFolderOps) ([]string, error) {
	if err := volume(dir); err != nil {
		return nil, err
	}
	rule, err := NewProgramRule(ops)
	if err != nil {
		return nil, err
	}
	var notes []string
	if !installed {
		if err := judgeProgramFolder(dir, ops); err != nil {
			return nil, err
		}
		if notes, err = settleProgramParents(dir, rule); err != nil {
			return notes, err
		}
	}
	more, err := settleProgramFolder(dir, rule)
	notes = append(notes, more...)
	if err != nil {
		return notes, err
	}
	for _, name := range programFolderEntries {
		path := dir + `\` + name
		// A folder created here inherits the chosen folder's rule; one that
		// is there already is judged below like everything in it.
		if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return notes, fmt.Errorf("create %s: %w", path, err)
		}
		more, err := closeProgramEntry(path, rule)
		notes = append(notes, more...)
		if err != nil {
			return notes, err
		}
	}
	return notes, nil
}

// programRule is a rule's descriptors: the protected list a folder gets as
// its own, and the inherited lists of folders and files below it, with the
// spelling Windows reads them back in.
type programRule struct {
	ops                 MachineFolderOps
	own, folder, file   *windows.SECURITY_DESCRIPTOR
	OwnDACL, FolderDACL string
	FileDACL            string
}

func NewProgramRule(ops MachineFolderOps) (programRule, error) {
	aces, ok := strings.CutPrefix(ops.Sddl, "D:P")
	if !ok || strings.Count(aces, ";OICI;") != strings.Count(aces, "(") {
		return programRule{}, fmt.Errorf("the program folder's access list %q has an entry that is not inherited by folders and files", ops.Sddl)
	}
	r := programRule{ops: ops}
	var err error
	if r.own, err = windows.SecurityDescriptorFromString("O:" + ops.Owner + ops.Sddl); err != nil {
		return programRule{}, err
	}
	if r.folder, err = windows.SecurityDescriptorFromString("D:AI" + strings.ReplaceAll(aces, ";OICI;", ";OICIID;")); err != nil {
		return programRule{}, err
	}
	if r.file, err = windows.SecurityDescriptorFromString("D:AI" + strings.ReplaceAll(aces, ";OICI;", ";ID;")); err != nil {
		return programRule{}, err
	}
	own, err := windows.SecurityDescriptorFromString(ops.Sddl)
	if err != nil {
		return programRule{}, err
	}
	r.OwnDACL, r.FolderDACL, r.FileDACL = daclText(own), daclText(r.folder), daclText(r.file)
	return r, nil
}

// daclText is the DACL part of sd's text form, without the auto-inherited
// mark, which a list written through a handle does not keep.
func daclText(sd *windows.SECURITY_DESCRIPTOR) string {
	s := sd.String()
	i := strings.Index(s, "D:")
	if i < 0 {
		return ""
	}
	s = s[i:]
	if j := strings.IndexByte(s, '('); j > 0 {
		s = strings.ReplaceAll(s[:j], "AI", "") + s[j:]
	}
	return s
}

// handleDACL is the DACL text of the object h is open on.
func handleDACL(h windows.Handle) (string, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	return daclText(sd), nil
}

// OpenAsItself opens path itself, never a link's target, with access.
func OpenAsItself(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

func missing(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

// programObjectFacts are what a repair reads of one object from a handle on
// the object itself.
type programObjectFacts struct {
	owner             string
	link, folder      bool
	links             uint32
	volume, indexHigh uint32
	indexLow          uint32
}

func programObject(h windows.Handle) (programObjectFacts, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return programObjectFacts{}, err
	}
	owner, err := handleOwner(h)
	return programObjectFacts{owner: owner, link: info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0,
		folder: info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, links: info.NumberOfLinks,
		volume: info.VolumeSerialNumber, indexHigh: info.FileIndexHigh, indexLow: info.FileIndexLow}, err
}

// changeableByOthers names a grantee other than a trusted one that may
// delete, rename, re-list or take over the object h is open on, or delete
// its entries. A drive root cannot be deleted or renamed, so delete alone
// does not count there.
func changeableByOthers(h windows.Handle, path string, root bool, ops MachineFolderOps) (string, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return "", err
	}
	if dacl == nil {
		return "everyone", nil
	}
	var deny uint32 = windows.WRITE_DAC | windows.WRITE_OWNER | 0x40 | windows.GENERIC_ALL
	if !root {
		deny |= windows.DELETE
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return "", err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || uint32(ace.Mask)&deny == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if !ops.Trusted(path, sid) {
			return sid, nil
		}
	}
	return "", nil
}

// settleProgramParents makes every folder above dir one that only a trusted
// account can rename, delete or take over: a missing folder is created with
// the rule, an empty one with another owner is created again, and an
// administrator's folder that others can change gets the rule while it holds
// nothing but the next folder on the way. Anything else refuses.
func settleProgramParents(dir string, rule programRule) ([]string, error) {
	volume := filepath.VolumeName(dir) + `\`
	path := volume
	parts := strings.Split(strings.TrimPrefix(dir, volume), `\`)
	var notes []string
	for i := -1; i < len(parts)-1; i++ {
		next := ""
		if i >= 0 {
			path = filepath.Join(path, parts[i])
		}
		if i+1 < len(parts) {
			next = parts[i+1]
		}
		h, err := OpenAsItself(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
		if i >= 0 && missing(err) {
			if err := createRuleFolder(path, rule); err != nil {
				return notes, err
			}
			notes = append(notes, path+" is created with the program folder's access list")
			continue
		}
		if err != nil {
			return notes, fmt.Errorf("open %s: %w", path, err)
		}
		note, err := settleProgramParent(h, path, next, i < 0, rule)
		if note != "" {
			notes = append(notes, note)
		}
		if err != nil {
			return notes, err
		}
	}
	return notes, nil
}

// settleProgramParent closes h.
func settleProgramParent(h windows.Handle, path, next string, root bool, rule programRule) (string, error) {
	defer func() {
		if h != 0 {
			windows.CloseHandle(h)
		}
	}()
	ops := rule.ops
	o, err := programObject(h)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if o.link || !o.folder {
		return "", fmt.Errorf("%s is not a plain folder; a machine install needs plain folders on the way", path)
	}
	grantee, err := changeableByOthers(h, path, root, ops)
	if err != nil {
		return "", fmt.Errorf("read the access list of %s: %w", path, err)
	}
	if ops.Trusted(path, o.owner) && grantee == "" {
		return "", nil
	}
	if root {
		return "", fmt.Errorf("the drive root %s lets %s change it; a machine install needs a drive only administrators control", path, grantee)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", fmt.Errorf("list %s: %w", path, err)
	}
	if !ops.Trusted(path, o.owner) {
		if len(entries) > 0 {
			return "", fmt.Errorf("%s, on the way to the chosen folder, is %s's and holds files; a machine install needs folders on the way that only administrators control", path, o.owner)
		}
		windows.CloseHandle(h)
		h = 0
		if err := os.Remove(path); err != nil {
			return "", fmt.Errorf("replace %s, which %s made: %w", path, o.owner, err)
		}
		if err := createRuleFolder(path, rule); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s, which %s made and which was empty, is replaced by a new folder", path, o.owner), nil
	}
	for _, e := range entries {
		if !identity.SamePathName(e.Name(), next) {
			return "", fmt.Errorf("%s, on the way to the chosen folder, lets %s change it and holds other files; a machine install needs folders on the way that only administrators control", path, grantee)
		}
	}
	// The folder judged is the one whose list is written.
	w, err := OpenAsItself(path, windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if err != nil {
		return "", fmt.Errorf("open %s to set its access list: %w", path, err)
	}
	defer windows.CloseHandle(w)
	var same windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(w, &same); err != nil || same.VolumeSerialNumber != o.volume || same.FileIndexHigh != o.indexHigh || same.FileIndexLow != o.indexLow {
		return "", fmt.Errorf("%s was replaced while it was judged", path)
	}
	if err := windows.SetKernelObjectSecurity(w, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, rule.own); err != nil {
		return "", fmt.Errorf("set the access list of %s: %w", path, err)
	}
	return fmt.Sprintf("%s, which let %s change it, has the program folder's access list", path, grantee), nil
}

// createRuleFolder creates path owned by the rule's owner with its list.
func createRuleFolder(path string, rule programRule) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: rule.own}
	if err := windows.CreateDirectory(p, sa); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}

// judgeProgramFolder refuses a new install into dir, changing nothing, when
// dir is a link, or is not empty and others can change it or anything in it
// is a link, a file with a second name, or no trusted owner's.
func judgeProgramFolder(dir string, ops MachineFolderOps) error {
	h, err := OpenAsItself(dir, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if missing(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	o, err := programObject(h)
	grantee := ""
	if err == nil {
		grantee, err = changeableByOthers(h, dir, false, ops)
	}
	windows.CloseHandle(h)
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	if o.link || !o.folder {
		return fmt.Errorf("%s is not a plain folder; a machine install needs one", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}
	if len(entries) == 0 {
		return nil
	}
	if !ops.Trusted(dir, o.owner) {
		return fmt.Errorf("%s holds files and %s made it; a machine install needs an empty folder or one an administrator made", dir, o.owner)
	}
	if grantee != "" {
		return fmt.Errorf("%s holds files and lets %s change it; a machine install needs an empty folder or one only administrators control", dir, grantee)
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("list %s: %w", path, err)
		}
		if path == dir {
			return nil
		}
		h, err := OpenAsItself(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
		if err != nil {
			return fmt.Errorf("%s could not be judged: %w", path, err)
		}
		o, err := programObject(h)
		windows.CloseHandle(h)
		if err != nil {
			return fmt.Errorf("%s could not be judged: %w", path, err)
		}
		if o.link || !ops.Trusted(path, o.owner) || !o.folder && o.links > 1 {
			return fmt.Errorf("%s holds %s, which %s made or which has another name; a machine install needs an empty folder or one that holds only an administrator's files", dir, path, o.owner)
		}
		return nil
	})
}

// settleProgramFolder gives dir the rule as its own list. A missing folder is
// created with it, and an empty one is created again. Nothing below dir
// changes here.
func settleProgramFolder(dir string, rule programRule) ([]string, error) {
	ops := rule.ops
	h, err := OpenAsItself(dir, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if missing(err) {
		return nil, createRuleFolder(dir, rule)
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() {
		if h != 0 {
			windows.CloseHandle(h)
		}
	}()
	o, err := programObject(h)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	if o.link || !o.folder {
		return nil, fmt.Errorf("%s is not a plain folder; a machine install needs one", dir)
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		windows.CloseHandle(h)
		h = 0
		if err := os.Remove(dir); err != nil {
			return nil, fmt.Errorf("replace %s, which %s made: %w", dir, o.owner, err)
		}
		return []string{fmt.Sprintf("%s, which %s made and which was empty, is replaced by a new folder", dir, o.owner)}, createRuleFolder(dir, rule)
	}
	if !ops.Trusted(dir, o.owner) {
		return nil, fmt.Errorf("%s holds files and %s made it; a machine install needs an empty folder or one an administrator made", dir, o.owner)
	}
	if dacl, err := handleDACL(h); err == nil && dacl == rule.OwnDACL {
		return nil, nil
	}
	if err := windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, rule.own); err != nil {
		return nil, fmt.Errorf("set the access list of %s: %w", dir, err)
	}
	// The list was set on the object judged; the name must still lead to it.
	again, err := OpenAsItself(dir, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if err != nil {
		return nil, fmt.Errorf("open %s again: %w", dir, err)
	}
	var a windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(again, &a)
	windows.CloseHandle(again)
	if err != nil || a.VolumeSerialNumber != o.volume || a.FileIndexHigh != o.indexHigh || a.FileIndexLow != o.indexLow {
		return nil, fmt.Errorf("%s was replaced while its access list was set", dir)
	}
	return nil, nil
}

// closeProgramEntry gives path and everything below it, top down, the rule
// as inherited entries; an object that has them already is only read. A
// folder is closed before its entries are listed, so only an administrator
// can add to it while they are judged. An object no trusted owner made, a
// link, or a file with a second name is moved aside as itself. A missing
// path is left for the caller to create.
func closeProgramEntry(path string, rule programRule) ([]string, error) {
	ops := rule.ops
	h, err := OpenAsItself(path, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if missing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s could not be judged: %w", path, err)
	}
	o, err := programObject(h)
	if err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("%s could not be judged: %w", path, err)
	}
	if movedAsideName.MatchString(path) {
		windows.CloseHandle(h)
		return closeAside(path, rule)
	}
	if o.link || !ops.Trusted(path, o.owner) || !o.folder && o.links > 1 {
		windows.CloseHandle(h)
		aside := fmt.Sprintf("%s.untrusted-%d", path, ops.Now().UnixNano())
		if err := MoveFile(path, aside, 0); err != nil {
			return nil, fmt.Errorf("%s, which %s made, could not be moved aside: %w", path, o.owner, err)
		}
		notes := []string{fmt.Sprintf("%s, which %s made or which has another name, is moved aside to %s", path, o.owner, aside)}
		if o.link || !o.folder && o.links > 1 {
			return notes, nil
		}
		more, err := closeAside(aside, rule)
		return append(notes, more...), err
	}
	sd, want := rule.file, rule.FileDACL
	if o.folder {
		sd, want = rule.folder, rule.FolderDACL
	}
	if dacl, err := handleDACL(h); err != nil || dacl != want {
		err = windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, sd)
		if err != nil {
			windows.CloseHandle(h)
			return nil, fmt.Errorf("set the access list of %s: %w", path, err)
		}
	}
	windows.CloseHandle(h)
	if !o.folder {
		return nil, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", path, err)
	}
	var notes []string
	for _, e := range entries {
		more, err := closeProgramEntry(path+`\`+e.Name(), rule)
		notes = append(notes, more...)
		if err != nil {
			return notes, err
		}
	}
	return notes, nil
}

// RollbackProgramFolder removes, after a rolled-back install, the package's
// folders, the chosen folder and the folders above it while each is empty,
// a trusted owner's, and has the rule a repair gives it.
func RollbackProgramFolder(dir string, ops MachineFolderOps) ([]string, error) {
	rule, err := NewProgramRule(ops)
	if err != nil {
		return nil, err
	}
	var notes []string
	for _, name := range programFolderEntries {
		if removeRuleFolder(dir+`\`+name, rule.FolderDACL, ops) {
			notes = append(notes, dir+`\`+name+" is removed")
		}
	}
	for path := dir; path != filepath.Dir(path); path = filepath.Dir(path) {
		if !removeRuleFolder(path, rule.OwnDACL, ops) {
			break
		}
		notes = append(notes, path+" is removed")
	}
	return notes, nil
}

// removeRuleFolder removes path when it is an empty plain folder a trusted
// owner owns with the list want.
func removeRuleFolder(path, want string, ops MachineFolderOps) bool {
	h, err := OpenAsItself(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if err != nil {
		return false
	}
	o, err := programObject(h)
	dacl, derr := handleDACL(h)
	windows.CloseHandle(h)
	if err != nil || derr != nil || o.link || !o.folder || !ops.Trusted(path, o.owner) || dacl != want {
		return false
	}
	return os.Remove(path) == nil
}

// closeAside gives an object moved aside in the package's folders an
// administrator owner and the rule as inherited entries, leaving what it
// holds as it is, so no other account writes there afterwards. It is never
// renamed again. A link or a file with a second name gets no access list; it
// stays under its name and a note names it.
func closeAside(path string, rule programRule) ([]string, error) {
	ops := rule.ops
	h, err := OpenAsItself(path, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if err != nil {
		return nil, fmt.Errorf("%s could not be closed: %w", path, err)
	}
	defer windows.CloseHandle(h)
	o, err := programObject(h)
	if err != nil {
		return nil, fmt.Errorf("%s could not be judged: %w", path, err)
	}
	if o.link || !o.folder && o.links > 1 {
		return []string{path + " stays aside with the access it has: it is a link or a file with another name"}, nil
	}
	aces := strings.TrimPrefix(ops.Sddl, "D:P")
	inherited, want := strings.ReplaceAll(aces, ";OICI;", ";ID;"), rule.FileDACL
	if o.folder {
		inherited, want = strings.ReplaceAll(aces, ";OICI;", ";OICIID;"), rule.FolderDACL
	}
	if dacl, err := handleDACL(h); err == nil && dacl == want && ops.Trusted(path, o.owner) {
		return nil, nil
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + ops.Owner + "D:AI" + inherited)
	if err != nil {
		return nil, err
	}
	if err := windows.SetKernelObjectSecurity(h, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, sd); err != nil {
		return nil, fmt.Errorf("close %s: %w", path, err)
	}
	return nil, nil
}
