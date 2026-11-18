package oasetup

import (
	"context"
	"errors"
	"fmt"
	clicommand "github.com/openabstractions/abstractions/serve/command"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

func printLine(output io.Writer, line string) error {
	_, err := fmt.Fprintln(output, line)
	return err
}

const serviceUsage = `Usage: openabstractions service <command>

  begin-upgrade --user|--machine <install folder> --related <product codes>
        hold the upgrade exclusion for <install folder> and the folders the
        related products recorded, then close and await their identified OA
        processes; activation from those folders exits 1 until it is released
        (installer, early in the script)
        --incoming <product code> <version> records the predecessor's
        provider features for the incoming MSI's commit action
  begin-upgrade --machine --installed --chain <32 hex characters>
        resolve installed core products and hold their folders for this Burn
        chain before Windows Installer begins; no product writes no record
  begin-removal --user|--machine <install folder>
        hold the same exclusion and close identified OA processes for the
        removing package folder without querying its product registration
  await-release --user|--machine <install folder> <UILevel>
        before Windows Installer checks for files in use on a removal, wait
        up to 20 seconds while a service or critical process outside OA holds
        a file in <install folder>; when one still holds a file, say that a
        restart finishes the removal (a window at UILevel 5) and succeed
  end-upgrade --user|--machine
        release it (installer commit)
        --incoming <product code> binds the predecessor record to the installed runtime
  start --related <product codes>
        release the user exclusion and run each related per-user product's
        own activation from the folder it recorded (installer rollback)
  start --user <install folder> <version>
        release the user exclusion and run the removing package's own
        activation without querying its registration (removal rollback)
  start --machine
        release the machine exclusion and start every stopped per-session
        instance of the host service (installer rollback)
  start-presenter --user|--machine
        dispatch the optional installed native presenter through this account's
        unelevated desktop shell after committed installation; unavailable or
        foreign desktops refuse delivery and retain an installer diagnostic
  upgrade-check
        exit 1 while an upgrade of this program's installation is in progress
  inspect-upgrade --user|--machine <install folder>
        read-only census and stop-right admission in this caller's context;
        close every handle, write no exclusion and stop no process. This
        does not prove SYSTEM-context admission or exclusion write access.
  remove-sandboxes
        take back every application sandbox and box a session of this
        account left in its runtime state (apps/*/sandbox.json and
        boxes/*/*/sandbox.json): the file grants, the ancestors' attribute
        entries and the profile, each list compared with its recorded
        snapshot. A sandbox a session still runs in is left to that session.
        An elevated token is refused with one line; run it as the account
        itself (per-user installer removal)
  remove-sandboxes --all-accounts
        as an administrator, take back the grants of every sandbox each
        account recorded in %ProgramData%\abstraction\sandbox\accounts: every
        entry naming that sandbox's container, on each recorded path and
        below each folder grant. It adds nothing and restores no snapshot.
        A failure names its path and fails the command (per-machine
        installer removal)
  remove-sandboxes --records
        as an administrator, delete %ProgramData%\abstraction\sandbox and
        everything in it, following no link, after a machine removal has
        committed. Each object it cannot delete is named in
        installer-actions.txt. It refuses when %ProgramData%\abstraction is
        a link or is not SYSTEM's or Administrators' (per-machine installer
        commit)
  repair-machine-folder
        as LocalSystem, make %ProgramData%\abstraction a folder that
        Administrators own with read and traverse for Users, as the
        per-machine installer creates it. A folder another account made
        first, or a link or file in its place, is moved aside as itself to
        <name>.untrusted-<time> and a new folder is created. An
        administrator's folder keeps its place and moves aside each child no
        administrator owns; a child that cannot be moved fails the command.
        Nothing is deleted and no link is followed. Each change is named in
        installer-actions.txt (per-machine installer, before the folders are
        created)
  repair-machine-folder --program <folder> --installed <product>
        as LocalSystem, give a program folder the person chose the program
        folder's access list, the folders on the way to it a list only
        administrators can change, and the package's folders in it the list
        as inherited entries. The standard Program Files folder is left as
        it is. A new install refuses a network, FAT or exFAT folder, a drive
        root, a link, a folder on the way that others can change and holds
        other files, and a folder holding what others could change; in a
        folder whose tools folder an administrator owns, or whose tools
        folder exists while <product> is not empty, such a cause is a
        warning, and what no administrator made in the package's folders is
        moved aside (per-machine installer, before the folders are created)
  repair-machine-folder --program-rollback <folder>
        remove the empty folders a rolled-back install created there
        (per-machine installer rollback)
  remove-login --user <prior ToolsFolder>
        remove this account's two exact-owned login Run values after committed
        uninstall; foreign values and other accounts are retained

A failure of an installer command is also appended to installer-actions.txt
beside its scope's exclusion record, because Windows Installer discards the
output of custom actions.
`

type ServiceRequest struct {
	Command   string
	Scope     string
	Folder    string
	Related   string
	Version   string
	Incoming  string
	Chain     string
	Programs  string
	UiLevel   string
	Installed bool
	Records   bool
}

func scopeFlag(flag string) string {
	switch flag {
	case "--user":
		return "user"
	case "--machine":
		return "machine"
	}
	return ""
}

func ServiceArguments(args []string) (ServiceRequest, error) {
	if n := len(args); (n == 4 || n == 5 || n == 6) && args[0] == "start" && args[n-2] == "--programs" {
		if slices.Contains(args[1:n-2], "--programs") {
			return ServiceRequest{}, errors.New("repeated packaged installer rollback arguments")
		}
		if n == 6 && args[1] == "--machine" && args[2] == "--folder" && args[3] != "" {
			return ServiceRequest{Command: "start", Scope: "machine", Folder: args[3], Programs: args[n-1]}, nil
		}
		request, err := ServiceArguments(args[:n-2])
		if err != nil {
			return ServiceRequest{}, errors.New("invalid packaged installer rollback arguments")
		}
		request.Programs = args[n-1]
		return request, nil
	}
	if len(args) == 5 && args[0] == "verify-programs" && scopeFlag(args[1]) != "" && args[2] != "" && args[3] == "--programs" {
		if _, err := ParseUpgradePackagePrograms(args[4]); err != nil {
			return ServiceRequest{}, err
		}
		return ServiceRequest{Command: "verify-programs", Scope: scopeFlag(args[1]), Folder: args[2], Programs: args[4]}, nil
	}
	if len(args) == 5 && args[0] == "start-installed" && args[1] == "--machine" && args[2] != "" && args[3] == "--programs" {
		return ServiceRequest{Command: "start-installed", Scope: "machine", Folder: args[2], Programs: args[4]}, nil
	}
	if len(args) == 6 && args[0] == "start-installed" && args[1] == "--user" && args[2] != "" && args[3] == "--programs" && args[5] == "--require-unelevated" {
		return ServiceRequest{Command: "start-installed", Scope: "user", Folder: args[2], Programs: args[4]}, nil
	}
	if n := len(args); (n == 8 || n == 10) && args[0] == "begin-upgrade" && args[n-3] == "--incoming" &&
		ProductCodePattern.MatchString(args[n-2]) && productVersionPattern.MatchString(args[n-1]) {
		request, err := ServiceArguments(args[:n-3])
		if err == nil && !request.Installed {
			request.Incoming, request.Version = strings.ToUpper(args[n-2]), args[n-1]
			return request, nil
		}
	}
	if len(args) == 5 && args[0] == "begin-upgrade" && args[1] == "--machine" && args[2] == "--installed" && args[3] == "--chain" && validUpgradeChain(args[4]) {
		return ServiceRequest{Command: "begin-upgrade", Scope: "machine", Installed: true, Chain: args[4]}, nil
	}
	if len(args) == 7 && args[0] == "begin-upgrade" && args[5] == "--chain" && (args[6] == "" || validUpgradeChain(args[6])) {
		request, err := ServiceArguments(args[:5])
		request.Chain = args[6]
		return request, err
	}
	if len(args) == 3 && args[0] == "inspect-upgrade" && scopeFlag(args[1]) != "" && args[2] != "" {
		return ServiceRequest{Command: "inspect-upgrade", Scope: scopeFlag(args[1]), Folder: args[2]}, nil
	}
	if len(args) == 4 && args[0] == "start" && args[1] == "--user" && args[2] != "" && args[3] != "" {
		return ServiceRequest{Command: "start", Scope: "user", Folder: args[2], Version: args[3]}, nil
	}
	if len(args) == 3 && args[0] == "remove-login" && args[1] == "--user" && args[2] != "" {
		return ServiceRequest{Command: "remove-login", Scope: "user", Folder: args[2]}, nil
	}
	if len(args) == 2 && args[0] == "start-presenter" && scopeFlag(args[1]) != "" {
		return ServiceRequest{Command: "start-presenter", Scope: scopeFlag(args[1])}, nil
	}
	if len(args) == 4 && args[0] == "await-release" && scopeFlag(args[1]) != "" && args[2] != "" {
		return ServiceRequest{Command: "await-release", Scope: scopeFlag(args[1]), Folder: args[2], UiLevel: args[3]}, nil
	}
	if len(args) == 3 && args[0] == "begin-removal" && scopeFlag(args[1]) != "" && args[2] != "" {
		return ServiceRequest{Command: "begin-removal", Scope: scopeFlag(args[1]), Folder: args[2]}, nil
	}
	if len(args) == 5 && args[0] == "begin-upgrade" && scopeFlag(args[1]) != "" && args[2] != "" && args[3] == "--related" && args[4] != "" {
		return ServiceRequest{Command: "begin-upgrade", Scope: scopeFlag(args[1]), Folder: args[2], Related: args[4]}, nil
	}
	if len(args) == 2 && args[0] == "end-upgrade" && scopeFlag(args[1]) != "" {
		return ServiceRequest{Command: "end-upgrade", Scope: scopeFlag(args[1])}, nil
	}
	if len(args) == 8 && args[0] == "end-upgrade" && scopeFlag(args[1]) != "" && args[2] == "--incoming" &&
		ProductCodePattern.MatchString(args[3]) && args[4] == "--folder" && args[5] != "" && args[6] == "--programs" {
		return ServiceRequest{Command: "end-upgrade", Scope: scopeFlag(args[1]), Incoming: strings.ToUpper(args[3]), Folder: args[5], Programs: args[7]}, nil
	}
	if len(args) == 4 && args[0] == "end-upgrade" && scopeFlag(args[1]) != "" && args[2] == "--incoming" && ProductCodePattern.MatchString(args[3]) {
		return ServiceRequest{Command: "end-upgrade", Scope: scopeFlag(args[1]), Incoming: strings.ToUpper(args[3])}, nil
	}
	if len(args) == 3 && args[0] == "start" && args[1] == "--related" && args[2] != "" {
		return ServiceRequest{Command: "start", Scope: "user", Related: args[2]}, nil
	}
	if len(args) == 2 && args[0] == "start" && args[1] == "--machine" {
		return ServiceRequest{Command: "start", Scope: "machine"}, nil
	}
	if len(args) == 1 && args[0] == clicommand.UpgradeCheck {
		return ServiceRequest{Command: clicommand.UpgradeCheck}, nil
	}
	if len(args) == 1 && args[0] == "remove-sandboxes" {
		return ServiceRequest{Command: "remove-sandboxes", Scope: "user"}, nil
	}
	if len(args) == 2 && args[0] == "remove-sandboxes" && args[1] == "--all-accounts" {
		return ServiceRequest{Command: "remove-sandboxes", Scope: "machine"}, nil
	}
	if len(args) == 2 && args[0] == "remove-sandboxes" && args[1] == "--records" {
		return ServiceRequest{Command: "remove-sandboxes", Scope: "machine", Records: true}, nil
	}
	if len(args) == 1 && args[0] == "repair-machine-folder" {
		return ServiceRequest{Command: "repair-machine-folder", Scope: "machine"}, nil
	}
	if len(args) == 3 && args[0] == "repair-machine-folder" && args[1] == "--program-rollback" && filepath.IsAbs(args[2]) {
		return ServiceRequest{Command: "repair-machine-folder", Scope: "machine", Folder: args[2], Records: true}, nil
	}
	if len(args) == 5 && args[0] == "repair-machine-folder" && args[1] == "--program" && filepath.IsAbs(args[2]) && args[3] == "--installed" {
		return ServiceRequest{Command: "repair-machine-folder", Scope: "machine", Folder: args[2], Installed: args[4] != ""}, nil
	}
	return ServiceRequest{}, errors.New("service begin-upgrade --user|--machine <install folder> --related <product codes>, " +
		"service begin-removal --user|--machine <install folder>, service await-release --user|--machine <install folder> <UILevel>, service end-upgrade --user|--machine, service start --related <product codes> | --user <install folder> <version> | --machine, service upgrade-check, " +
		"service remove-login --user <prior ToolsFolder>, service remove-sandboxes [--all-accounts | --records], or service repair-machine-folder [--program <chosen install folder> --installed <installed or upgraded product> | --program-rollback <chosen install folder>]")
}

// serviceCommandBudget bounds one installer service command: a rollback
// start settles the moved images and then starts the runtime.
const serviceCommandBudget = time.Minute

func ServiceCommand(args []string, output, diagnostics io.Writer) error {
	if ContainsHelp(args) {
		_, err := io.WriteString(output, serviceUsage)
		return err
	}
	if len(args) == 0 {
		return CommandMistake(diagnostics, "service: a command is required", "openabstractions service --help")
	}
	request, err := ServiceArguments(args)
	if err != nil {
		return CommandMistake(diagnostics, "service: "+err.Error(), "openabstractions service --help")
	}
	if request.Command == "inspect-upgrade" {
		return serviceInspectUpgrade(request, output)
	}
	if request.Command == "await-release" {
		return ServiceAwaitRelease(request, output)
	}
	if request.Command == "verify-programs" {
		return serviceVerifyUpgradePrograms(request, output)
	}
	// The installer runs a service command without a deadline of its own.
	// The command owns one budget, and every step below shares it.
	ctx, cancel := context.WithTimeout(context.Background(), serviceCommandBudget)
	defer cancel()
	releaseSettings, err := AccountSettingsGuard(ctx)
	if err != nil {
		recordServiceFailure(request, err)
		return err
	}
	defer releaseSettings()
	switch request.Command {
	case "remove-login":
		err = removeInstalledRuntimeLogon(ctx, request.Folder)
	case "start-presenter":
		err = ActivateInstalledPresenter(ctx, output)
	case "start-installed":
		err = serviceStartInstalled(ctx, request, output)
	case "begin-upgrade", "begin-removal":
		err = serviceBeginExclusion(ctx, request, output)
	case "end-upgrade":
		err = serviceEndUpgrade(ctx, request, output)
	case "start":
		if request.Scope == "machine" {
			err = serviceStartMachine(ctx, request, output)
		} else {
			err = serviceStartUser(ctx, request, output)
		}
	case clicommand.UpgradeCheck:
		err = RefuseDuringUpgrade()
		if err == nil {
			err = printLine(output, "no upgrade of this installation is in progress")
		}
	case "repair-machine-folder":
		if request.Folder != "" {
			err = repairProgramFolderCommand(output, request.Folder, request.Records, request.Installed)
			break
		}
		err = repairMachineFolderCommand(output)
	case "remove-sandboxes":
		if request.Records {
			err = RemoveSandboxRecords(output, windows.GetCurrentProcessToken().IsElevated, sandbox.RemoveMachineRecords, pruneMachineFolder, func(line string) {
				RecordInstallerNote(InstallerActionsPath, "machine", "service remove-sandboxes --records", line, time.Now())
			})
			break
		}
		if request.Scope == "machine" {
			err = RemoveAccountSandboxes(output, windows.GetCurrentProcessToken().IsElevated, sandbox.SweepAccounts)
			break
		}
		var state string
		var providers string
		if state, err = RuntimeStateDir("windows", os.Getenv, os.UserHomeDir); err == nil {
			providers, err = layout.DefaultProviderStateRoot()
		}
		if err == nil {
			err = RemoveLeftoverSandboxes(state, providers, output, windows.GetCurrentProcessToken().IsElevated, sandbox.Remove, sandbox.SweepManifest)
		}
	}
	if err != nil {
		recordServiceFailure(request, err)
		return UpgradeRefusal(err)
	}
	return nil
}

// recordServiceFailure writes an installer command's refusal to the
// installer-actions record. An unelevated run would create
// %ProgramData%\abstraction owned by this account, which every machine
// install then has to take back.
func recordServiceFailure(request ServiceRequest, err error) {
	if command, scope := InstallerAction(request); command != "" && (scope != "machine" || windows.GetCurrentProcessToken().IsElevated()) {
		RecordInstallerFailure(InstallerActionsPath, scope, "service "+command, err, time.Now())
	}
}

// InstallerAction names the commands the MSI runs, with their scope.
func InstallerAction(request ServiceRequest) (command, scope string) {
	switch {
	case request.Command == "remove-login":
		return "remove-login --user", "user"
	case request.Command == "start-presenter" || request.Command == "start-installed":
		return request.Command + " --" + request.Scope, request.Scope
	case request.Command == "begin-upgrade" || request.Command == "begin-removal" || request.Command == "end-upgrade":
		return request.Command + " --" + request.Scope, request.Scope
	case request.Command == "start" && request.Scope == "machine":
		return "start --machine", "machine"
	case request.Command == "start" && request.Folder != "":
		return "start --user", "user"
	case request.Command == "start":
		return "start --related", "user"
	case request.Command == "remove-sandboxes" && request.Records:
		return "remove-sandboxes --records", "machine"
	case request.Command == "remove-sandboxes" && request.Scope == "machine":
		return "remove-sandboxes --all-accounts", "machine"
	case request.Command == "repair-machine-folder" && request.Records:
		return "repair-machine-folder --program-rollback", "machine"
	case request.Command == "repair-machine-folder" && request.Folder != "":
		return "repair-machine-folder --program", "machine"
	case request.Command == "repair-machine-folder":
		return "repair-machine-folder", "machine"
	case request.Command == "remove-sandboxes":
		return "remove-sandboxes", "user"
	}
	return "", ""
}

func serviceBeginExclusion(ctx context.Context, request ServiceRequest, output io.Writer) error {
	scope := request.Scope
	var earlier UpgradeProgramOrigins
	if request.Command == "begin-upgrade" {
		var err error
		earlier, err = CurrentUpgradePredecessorPrograms()
		if err != nil {
			return err
		}
	}
	info := MsiProductInfo
	if scope == "machine" {
		info = msiMachineProductInfo
	}
	folders, predecessors, notes, err := ServiceExclusionFolders(request, info)
	if err != nil {
		return fmt.Errorf("upgrade exclusion stage=folders scope=%s folder=%q: %w", scope, request.Folder, err)
	}
	for _, note := range notes {
		if err := printLine(output, note); err != nil {
			return err
		}
	}
	if len(folders) == 0 {
		if request.Installed {
			recordEarlyUpgradeStop(InstallerActionsPath, "no-related-product", EarlyUpgradeStop{Guard: "unchecked"}, time.Now())
		}
		return printLine(output, "no installed core product; no upgrade exclusion written")
	}
	if request.Command == "begin-upgrade" {
		recordRestorablePrograms(scope, folders)
	}
	holder, err := InstallerIdentity()
	if err != nil {
		return fmt.Errorf("cannot identify the installer that holds the upgrade exclusion: %w", err)
	}
	var tools *os.File
	if !request.Installed && request.Command == "begin-upgrade" {
		var release func()
		tools, release = HoldSameUpgradeTools(request.Folder, predecessors, folders)
		if release != nil {
			defer release()
		}
		if tools != nil && scope == "machine" {
			if err := checkMachineUpgradeTools(tools); err != nil {
				return err
			}
		}
	}
	env := SystemExclusionEnv()
	if request.Command == "begin-removal" {
		// The record only chooses the sentence of a refused start.
		if err := env.WriteRemoval(ctx, scope, holder); err != nil {
			RecordInstallerNote(InstallerActionsPath, scope, "removal record", err.Error(), time.Now())
		}
	}
	report := EarlyUpgradeStop{Folders: len(folders)}
	var admission, held func(UpgradeCensusObservation)
	if request.Installed {
		admission, held = report.Admission.Observe, report.Held.Observe
	}
	if err := HoldAndStopUpgradeAdmission(scope, folders, holder, env, func(ctx context.Context, folders []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := ReadOnlyUpgradeCensus(ctx, folders, SystemUpgradeCensusOps(), admission)
		return errors.Join(err, ctx.Err())
	}, func(ctx context.Context, folders []string) error {
		return StopUpgradeProcesses(ctx, folders, func(folders []string) ([]UpgradeStopProcess, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			report.Scans++
			ops := SystemUpgradeCensusOps()
			ops.Kept = UpgradeKeptRunning(request.Command, request.Installed, tools != nil, earlier)
			return CensusUpgradeProcessesContext(ctx, folders, ops, held)
		})
	}, request.Chain); err != nil {
		return err
	}
	if request.Installed {
		report.Guard, report.HolderPID = EarlyUpgradeGuard(env, scope, folders)
		recordEarlyUpgradeStop(InstallerActionsPath, "held-census-empty", report, time.Now())
	} else if request.Command == "begin-upgrade" {
		if err := stageProviderInstallPredecessor(request, predecessors, holder, env); err != nil {
			RecordInstallerNote(InstallerActionsPath, scope, "provider predecessor", "stage: "+err.Error(), time.Now())
		}
		ReportUpgradeAside(output, scope, "service begin-upgrade --"+scope, MoveUpgradeImagesAsideFor(env, scope, folders, tools, holder, earlier))
		kept := UpgradeKeptRunning(request.Command, request.Installed, tools != nil, earlier)
		if still := UpgradeKeptAfterMove(kept, folders, upgradeFileAtName); len(still) != len(kept) {
			if err := StopUpgradeProcesses(ctx, folders, func(folders []string) ([]UpgradeStopProcess, error) {
				ops := SystemUpgradeCensusOps()
				ops.Kept = still
				return CensusUpgradeProcessesContext(ctx, folders, ops, nil)
			}); err != nil {
				return fmt.Errorf("upgrade exclusion stage=stop-unmoved scope=%s holder_pid=%d folders=%q: %w", scope, holder.PID, folders, err)
			}
		}
	} else if request.Command == "begin-removal" && holder.Created > 0 {
		ReportUpgradeAside(output, scope, "service begin-removal --"+scope, SettleProgramLeftoversForRemoval(ctx, env, scope, folders, holder))
	}
	return printLine(output, fmt.Sprintf("%s upgrade exclusion held by %s (pid %d) for %s", scope, holder.Image, holder.PID, strings.Join(folders, "; ")))
}

// A real removal receives its own folder from MSI before files are removed.
// Its registration can be unavailable inside the removal transaction. Upgrades
// still require every related product registration to agree with discovery.
func ServiceExclusionFolders(request ServiceRequest, info ProductInfoFunc) ([]string, []RelatedProduct, []string, error) {
	if request.Installed {
		folders, notes, err := InstalledCoreFolders(info, InstalledCoreProducts, func() (string, error) {
			folder, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
			if err != nil {
				return "", err
			}
			return filepath.Join(folder, "OpenAbstractions"), nil
		})
		return folders, nil, notes, err
	}
	if request.Command == "begin-removal" {
		folders, notes, err := UpgradeFolders(request.Folder, nil)
		return folders, nil, notes, err
	}
	products, err := RelatedProducts(request.Related, info)
	if err != nil {
		return nil, nil, nil, err
	}
	folders, notes, err := UpgradeFolders(request.Folder, products)
	return folders, products, notes, err
}

func serviceEndUpgrade(ctx context.Context, request ServiceRequest, output io.Writer) (err error) {
	if request.Incoming == "" {
		if err := retireRemovedProviderPredecessors(request.Scope); err != nil {
			RecordInstallerNote(InstallerActionsPath, request.Scope, "provider predecessor", "removal: "+err.Error(), time.Now())
		}
		notes, releaseNotes, err := settleInstallerUpgrade(request.Scope, false)
		ReportUpgradeAside(output, request.Scope, "service end-upgrade --"+request.Scope, notes)
		if err != nil {
			return err
		}
		return PrintUpgradeRelease(output, request.Scope, releaseNotes)
	}
	if request.Folder == "" {
		return errors.New("the installed core folder proof is missing from the MSI commit")
	}
	programs, err := ParseUpgradePackagePrograms(request.Programs)
	if err != nil {
		return err
	}
	earlier, err := CurrentUpgradePredecessorPrograms()
	if err != nil {
		return err
	}
	holder, err := InstallerIdentity()
	if err != nil {
		return errors.New("the installer occurrence committing the upgrade could not be verified")
	}
	_, release, err := holdVerifiedInstalledUpgradePrograms(request.Folder, request.Scope, programs, earlier)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	if err := commitProviderInstallPredecessor(request.Scope, request.Incoming); err != nil {
		RecordInstallerNote(InstallerActionsPath, request.Scope, "provider predecessor", "commit: "+err.Error(), time.Now())
	}
	checkFolder := func(record *UpgradeExclusion) error {
		_, err := upgradeRollbackFolders(request, record)
		return err
	}
	checkFiles := func(*UpgradeExclusion) error {
		verified, err := VerifyInstalledUpgradePrograms(request.Folder, request.Scope, programs, earlier)
		if err != nil {
			return err
		}
		for _, name := range UpgradeProcessNames {
			if digest, present := verified[name]; present {
				RecordInstallerNote(InstallerActionsPath, request.Scope, "service end-upgrade", name+" "+digest, time.Now())
			}
		}
		return nil
	}
	notes, releaseNotes, err := SettleUpgradeAsideBeforeRelease(ctx, SystemExclusionEnv(), request.Scope, false, holder, true, checkFolder, checkFiles)
	ReportUpgradeAside(output, request.Scope, "service end-upgrade --"+request.Scope, notes)
	if err != nil {
		return err
	}
	if request.Scope == "machine" {
		// A committed upgrade has no earlier host commands to restore.
		if err := RemovePreviousHostCommands(); err != nil {
			RecordInstallerNote(InstallerActionsPath, request.Scope, "service end-upgrade", "kept host commands: "+err.Error(), time.Now())
		}
	}
	return PrintUpgradeRelease(output, request.Scope, releaseNotes)
}

// Only a real removal releases without an incoming product.
func retireRemovedProviderPredecessors(scope string) error {
	holder, err := InstallerIdentity()
	if err != nil {
		return err
	}
	return RetireProviderInstallPredecessors(scope, holder, SystemExclusionEnv())
}

func PrintUpgradeRelease(output io.Writer, scope string, notes []string) error {
	if len(notes) > 0 {
		return printPresenterStatus(output, strings.Join(notes, "\n"))
	}
	return printPresenterStatus(output, scope+" upgrade exclusion released")
}

func settleInstallerUpgrade(scope string, rollback bool) (notes, releaseNotes []string, err error) {
	holder, err := InstallerIdentity()
	if err != nil {
		return nil, nil, fmt.Errorf("cannot identify the installer settling the upgrade exclusion: %w", err)
	}
	return SettleUpgradeAsideOperation(SystemExclusionEnv(), scope, rollback, holder, true)
}
