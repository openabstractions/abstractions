package main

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

// `openabstractions service …` are the commands Burn and Windows Installer run
// around an upgrade. Burn's early package and the MSI Binary table carry the
// same incoming openabstractions.exe.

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
  remove-login --user <prior ToolsFolder>
        remove this account's two exact-owned login Run values after committed
        uninstall; foreign values and other accounts are retained

A failure of an installer command is also appended to installer-actions.txt
beside its scope's exclusion record, because Windows Installer discards the
output of custom actions.
`

type serviceRequest struct {
	command   string
	scope     string
	folder    string
	related   string
	version   string
	incoming  string
	chain     string
	programs  string
	uiLevel   string
	installed bool
	records   bool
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

func serviceArguments(args []string) (serviceRequest, error) {
	if n := len(args); (n == 4 || n == 5 || n == 6) && args[0] == "start" && args[n-2] == "--programs" {
		if slices.Contains(args[1:n-2], "--programs") {
			return serviceRequest{}, errors.New("repeated packaged installer rollback arguments")
		}
		if n == 6 && args[1] == "--machine" && args[2] == "--folder" && args[3] != "" {
			return serviceRequest{command: "start", scope: "machine", folder: args[3], programs: args[n-1]}, nil
		}
		request, err := serviceArguments(args[:n-2])
		if err != nil {
			return serviceRequest{}, errors.New("invalid packaged installer rollback arguments")
		}
		request.programs = args[n-1]
		return request, nil
	}
	if len(args) == 5 && args[0] == "verify-programs" && scopeFlag(args[1]) != "" && args[2] != "" && args[3] == "--programs" {
		if _, err := parseUpgradePackagePrograms(args[4]); err != nil {
			return serviceRequest{}, err
		}
		return serviceRequest{command: "verify-programs", scope: scopeFlag(args[1]), folder: args[2], programs: args[4]}, nil
	}
	if len(args) == 5 && args[0] == "start-installed" && args[1] == "--machine" && args[2] != "" && args[3] == "--programs" {
		return serviceRequest{command: "start-installed", scope: "machine", folder: args[2], programs: args[4]}, nil
	}
	if len(args) == 6 && args[0] == "start-installed" && args[1] == "--user" && args[2] != "" && args[3] == "--programs" && args[5] == "--require-unelevated" {
		return serviceRequest{command: "start-installed", scope: "user", folder: args[2], programs: args[4]}, nil
	}
	if n := len(args); (n == 8 || n == 10) && args[0] == "begin-upgrade" && args[n-3] == "--incoming" &&
		productCodePattern.MatchString(args[n-2]) && productVersionPattern.MatchString(args[n-1]) {
		request, err := serviceArguments(args[:n-3])
		if err == nil && !request.installed {
			request.incoming, request.version = strings.ToUpper(args[n-2]), args[n-1]
			return request, nil
		}
	}
	if len(args) == 5 && args[0] == "begin-upgrade" && args[1] == "--machine" && args[2] == "--installed" && args[3] == "--chain" && validUpgradeChain(args[4]) {
		return serviceRequest{command: "begin-upgrade", scope: "machine", installed: true, chain: args[4]}, nil
	}
	if len(args) == 7 && args[0] == "begin-upgrade" && args[5] == "--chain" && (args[6] == "" || validUpgradeChain(args[6])) {
		request, err := serviceArguments(args[:5])
		request.chain = args[6]
		return request, err
	}
	if len(args) == 3 && args[0] == "inspect-upgrade" && scopeFlag(args[1]) != "" && args[2] != "" {
		return serviceRequest{command: "inspect-upgrade", scope: scopeFlag(args[1]), folder: args[2]}, nil
	}
	if len(args) == 4 && args[0] == "start" && args[1] == "--user" && args[2] != "" && args[3] != "" {
		return serviceRequest{command: "start", scope: "user", folder: args[2], version: args[3]}, nil
	}
	if len(args) == 3 && args[0] == "remove-login" && args[1] == "--user" && args[2] != "" {
		return serviceRequest{command: "remove-login", scope: "user", folder: args[2]}, nil
	}
	if len(args) == 2 && args[0] == "start-presenter" && scopeFlag(args[1]) != "" {
		return serviceRequest{command: "start-presenter", scope: scopeFlag(args[1])}, nil
	}
	if len(args) == 4 && args[0] == "await-release" && scopeFlag(args[1]) != "" && args[2] != "" {
		return serviceRequest{command: "await-release", scope: scopeFlag(args[1]), folder: args[2], uiLevel: args[3]}, nil
	}
	if len(args) == 3 && args[0] == "begin-removal" && scopeFlag(args[1]) != "" && args[2] != "" {
		return serviceRequest{command: "begin-removal", scope: scopeFlag(args[1]), folder: args[2]}, nil
	}
	if len(args) == 5 && args[0] == "begin-upgrade" && scopeFlag(args[1]) != "" && args[2] != "" && args[3] == "--related" && args[4] != "" {
		return serviceRequest{command: "begin-upgrade", scope: scopeFlag(args[1]), folder: args[2], related: args[4]}, nil
	}
	if len(args) == 2 && args[0] == "end-upgrade" && scopeFlag(args[1]) != "" {
		return serviceRequest{command: "end-upgrade", scope: scopeFlag(args[1])}, nil
	}
	if len(args) == 8 && args[0] == "end-upgrade" && scopeFlag(args[1]) != "" && args[2] == "--incoming" &&
		productCodePattern.MatchString(args[3]) && args[4] == "--folder" && args[5] != "" && args[6] == "--programs" {
		return serviceRequest{command: "end-upgrade", scope: scopeFlag(args[1]), incoming: strings.ToUpper(args[3]), folder: args[5], programs: args[7]}, nil
	}
	if len(args) == 4 && args[0] == "end-upgrade" && scopeFlag(args[1]) != "" && args[2] == "--incoming" && productCodePattern.MatchString(args[3]) {
		return serviceRequest{command: "end-upgrade", scope: scopeFlag(args[1]), incoming: strings.ToUpper(args[3])}, nil
	}
	if len(args) == 3 && args[0] == "start" && args[1] == "--related" && args[2] != "" {
		return serviceRequest{command: "start", scope: "user", related: args[2]}, nil
	}
	if len(args) == 2 && args[0] == "start" && args[1] == "--machine" {
		return serviceRequest{command: "start", scope: "machine"}, nil
	}
	if len(args) == 1 && args[0] == clicommand.UpgradeCheck {
		return serviceRequest{command: clicommand.UpgradeCheck}, nil
	}
	if len(args) == 1 && args[0] == "remove-sandboxes" {
		return serviceRequest{command: "remove-sandboxes", scope: "user"}, nil
	}
	if len(args) == 2 && args[0] == "remove-sandboxes" && args[1] == "--all-accounts" {
		return serviceRequest{command: "remove-sandboxes", scope: "machine"}, nil
	}
	if len(args) == 2 && args[0] == "remove-sandboxes" && args[1] == "--records" {
		return serviceRequest{command: "remove-sandboxes", scope: "machine", records: true}, nil
	}
	if len(args) == 1 && args[0] == "repair-machine-folder" {
		return serviceRequest{command: "repair-machine-folder", scope: "machine"}, nil
	}
	return serviceRequest{}, errors.New("service begin-upgrade --user|--machine <install folder> --related <product codes>, " +
		"service begin-removal --user|--machine <install folder>, service await-release --user|--machine <install folder> <UILevel>, service end-upgrade --user|--machine, service start --related <product codes> | --user <install folder> <version> | --machine, service upgrade-check, " +
		"service remove-login --user <prior ToolsFolder>, service remove-sandboxes [--all-accounts | --records], or service repair-machine-folder")
}

// serviceCommandBudget bounds one installer service command: a rollback
// start settles the moved images and then starts the runtime.
const serviceCommandBudget = time.Minute

func serviceCommand(args []string, output, diagnostics io.Writer) error {
	if containsHelp(args) {
		_, err := io.WriteString(output, serviceUsage)
		return err
	}
	if len(args) == 0 {
		return commandMistake(diagnostics, "service: a command is required", "openabstractions service --help")
	}
	request, err := serviceArguments(args)
	if err != nil {
		return commandMistake(diagnostics, "service: "+err.Error(), "openabstractions service --help")
	}
	if request.command == "inspect-upgrade" {
		return serviceInspectUpgrade(request, output)
	}
	if request.command == "await-release" {
		return serviceAwaitRelease(request, output)
	}
	if request.command == "verify-programs" {
		return serviceVerifyUpgradePrograms(request, output)
	}
	releaseSettings, err := runtimeSettingsGuard(context.Background(), runtimeFlags{})
	if err != nil {
		return err
	}
	defer releaseSettings()
	// The installer runs a service command without a deadline of its own.
	// The command owns one budget, and every step below shares it.
	ctx, cancel := context.WithTimeout(context.Background(), serviceCommandBudget)
	defer cancel()
	switch request.command {
	case "remove-login":
		err = removeInstalledRuntimeLogon(ctx, request.folder)
	case "start-presenter":
		err = activateInstalledPresenter(ctx, output)
	case "start-installed":
		err = serviceStartInstalled(ctx, request, output)
	case "begin-upgrade", "begin-removal":
		err = serviceBeginExclusion(request, output)
	case "end-upgrade":
		err = serviceEndUpgrade(ctx, request, output)
	case "start":
		if request.scope == "machine" {
			err = serviceStartMachine(ctx, request, output)
		} else {
			err = serviceStartUser(ctx, request, output)
		}
	case clicommand.UpgradeCheck:
		err = refuseDuringUpgrade()
		if err == nil {
			err = printLine(output, "no upgrade of this installation is in progress")
		}
	case "repair-machine-folder":
		err = repairMachineFolderCommand(output)
	case "remove-sandboxes":
		if request.records {
			err = removeSandboxRecords(output, windows.GetCurrentProcessToken().IsElevated, sandbox.RemoveMachineRecords, pruneMachineFolder, func(line string) {
				recordInstallerNote(installerActionsPath, "machine", "service remove-sandboxes --records", line, time.Now())
			})
			break
		}
		if request.scope == "machine" {
			err = removeAccountSandboxes(output, windows.GetCurrentProcessToken().IsElevated, sandbox.SweepAccounts)
			break
		}
		var state string
		var providers string
		if state, err = runtimeStateDir("windows", os.Getenv, os.UserHomeDir); err == nil {
			providers, err = layout.DefaultProviderStateRoot()
		}
		if err == nil {
			err = removeLeftoverSandboxes(state, providers, output, windows.GetCurrentProcessToken().IsElevated, sandbox.Remove, sandbox.SweepManifest)
		}
	}
	if err != nil {
		// An unelevated run would create %ProgramData%\abstraction owned by
		// this account, which every machine install then has to take back.
		if command, scope := installerAction(request); command != "" && (scope != "machine" || windows.GetCurrentProcessToken().IsElevated()) {
			recordInstallerFailure(installerActionsPath, scope, "service "+command, err, time.Now())
		}
		return upgradeRefusal(err)
	}
	return nil
}

// installerAction names the commands the MSI runs, with their scope.
func installerAction(request serviceRequest) (command, scope string) {
	switch {
	case request.command == "remove-login":
		return "remove-login --user", "user"
	case request.command == "start-presenter" || request.command == "start-installed":
		return request.command + " --" + request.scope, request.scope
	case request.command == "begin-upgrade" || request.command == "begin-removal" || request.command == "end-upgrade":
		return request.command + " --" + request.scope, request.scope
	case request.command == "start" && request.scope == "machine":
		return "start --machine", "machine"
	case request.command == "start" && request.folder != "":
		return "start --user", "user"
	case request.command == "start":
		return "start --related", "user"
	case request.command == "remove-sandboxes" && request.records:
		return "remove-sandboxes --records", "machine"
	case request.command == "remove-sandboxes" && request.scope == "machine":
		return "remove-sandboxes --all-accounts", "machine"
	case request.command == "repair-machine-folder":
		return "repair-machine-folder", "machine"
	case request.command == "remove-sandboxes":
		return "remove-sandboxes", "user"
	}
	return "", ""
}

func serviceBeginExclusion(request serviceRequest, output io.Writer) error {
	scope := request.scope
	var earlier upgradeProgramOrigins
	if request.command == "begin-upgrade" {
		var err error
		earlier, err = currentUpgradePredecessorPrograms()
		if err != nil {
			return err
		}
	}
	info := msiProductInfo
	if scope == "machine" {
		info = msiMachineProductInfo
	}
	folders, predecessors, notes, err := serviceExclusionFolders(request, info)
	if err != nil {
		return fmt.Errorf("upgrade exclusion stage=folders scope=%s folder=%q: %w", scope, request.folder, err)
	}
	for _, note := range notes {
		if err := printLine(output, note); err != nil {
			return err
		}
	}
	if len(folders) == 0 {
		if request.installed {
			recordEarlyUpgradeStop(installerActionsPath, "no-related-product", earlyUpgradeStop{guard: "unchecked"}, time.Now())
		}
		return printLine(output, "no installed core product; no upgrade exclusion written")
	}
	if request.command == "begin-upgrade" {
		recordRestorablePrograms(scope, folders)
	}
	holder, err := installerIdentity()
	if err != nil {
		return fmt.Errorf("cannot identify the installer that holds the upgrade exclusion: %w", err)
	}
	var tools *os.File
	if !request.installed && request.command == "begin-upgrade" {
		var release func()
		tools, release = holdSameUpgradeTools(request.folder, predecessors, folders)
		if release != nil {
			defer release()
		}
		if tools != nil && scope == "machine" {
			if err := checkMachineUpgradeTools(tools); err != nil {
				return err
			}
		}
	}
	env := systemExclusionEnv()
	report := earlyUpgradeStop{folders: len(folders)}
	var admission, held func(upgradeCensusObservation)
	if request.installed {
		admission, held = report.admission.observe, report.held.observe
	}
	if err := holdAndStopUpgradeAdmission(scope, folders, holder, env, func(ctx context.Context, folders []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := readOnlyUpgradeCensus(ctx, folders, systemUpgradeCensusOps(), admission)
		return errors.Join(err, ctx.Err())
	}, func(ctx context.Context, folders []string) error {
		return stopUpgradeProcesses(ctx, folders, func(folders []string) ([]upgradeStopProcess, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			report.scans++
			return censusUpgradeProcessesContext(ctx, folders, systemUpgradeCensusOps(), held)
		})
	}, request.chain); err != nil {
		return err
	}
	if request.installed {
		report.guard, report.holderPID = earlyUpgradeGuard(env, scope, folders)
		recordEarlyUpgradeStop(installerActionsPath, "held-census-empty", report, time.Now())
	} else if request.command == "begin-upgrade" {
		if err := stageProviderInstallPredecessor(request, predecessors, holder, env); err != nil {
			recordInstallerNote(installerActionsPath, scope, "provider predecessor", "stage: "+err.Error(), time.Now())
		}
		reportUpgradeAside(output, scope, "service begin-upgrade --"+scope, moveUpgradeImagesAsideFor(env, scope, folders, tools, holder, earlier))
	}
	return printLine(output, fmt.Sprintf("%s upgrade exclusion held by %s (pid %d) for %s", scope, holder.Image, holder.PID, strings.Join(folders, "; ")))
}

// A real removal receives its own folder from MSI before files are removed.
// Its registration can be unavailable inside the removal transaction. Upgrades
// still require every related product registration to agree with discovery.
func serviceExclusionFolders(request serviceRequest, info productInfoFunc) ([]string, []relatedProduct, []string, error) {
	if request.installed {
		folders, notes, err := installedCoreFolders(info, installedCoreProducts, func() (string, error) {
			folder, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
			if err != nil {
				return "", err
			}
			return filepath.Join(folder, "OpenAbstractions"), nil
		})
		return folders, nil, notes, err
	}
	if request.command == "begin-removal" {
		folders, notes, err := upgradeFolders(request.folder, nil)
		return folders, nil, notes, err
	}
	products, err := relatedProducts(request.related, info)
	if err != nil {
		return nil, nil, nil, err
	}
	folders, notes, err := upgradeFolders(request.folder, products)
	return folders, products, notes, err
}

func serviceEndUpgrade(ctx context.Context, request serviceRequest, output io.Writer) (err error) {
	if request.incoming == "" {
		if err := retireRemovedProviderPredecessors(request.scope); err != nil {
			recordInstallerNote(installerActionsPath, request.scope, "provider predecessor", "removal: "+err.Error(), time.Now())
		}
		notes, releaseNotes, err := settleInstallerUpgrade(request.scope, false)
		reportUpgradeAside(output, request.scope, "service end-upgrade --"+request.scope, notes)
		if err != nil {
			return err
		}
		return printUpgradeRelease(output, request.scope, releaseNotes)
	}
	if request.folder == "" {
		return errors.New("the installed core folder proof is missing from the MSI commit")
	}
	programs, err := parseUpgradePackagePrograms(request.programs)
	if err != nil {
		return err
	}
	earlier, err := currentUpgradePredecessorPrograms()
	if err != nil {
		return err
	}
	holder, err := installerIdentity()
	if err != nil {
		return errors.New("the installer occurrence committing the upgrade could not be verified")
	}
	_, release, err := holdVerifiedInstalledUpgradePrograms(request.folder, request.scope, programs, earlier)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	if err := commitProviderInstallPredecessor(request.scope, request.incoming); err != nil {
		recordInstallerNote(installerActionsPath, request.scope, "provider predecessor", "commit: "+err.Error(), time.Now())
	}
	checkFolder := func(record *upgradeExclusion) error {
		_, err := upgradeRollbackFolders(request, record)
		return err
	}
	checkFiles := func(*upgradeExclusion) error {
		verified, err := verifyInstalledUpgradePrograms(request.folder, request.scope, programs, earlier)
		if err != nil {
			return err
		}
		for _, name := range upgradeProcessNames {
			if digest, present := verified[name]; present {
				recordInstallerNote(installerActionsPath, request.scope, "service end-upgrade", name+" "+digest, time.Now())
			}
		}
		return nil
	}
	notes, releaseNotes, err := settleUpgradeAsideBeforeRelease(ctx, systemExclusionEnv(), request.scope, false, holder, true, checkFolder, checkFiles)
	reportUpgradeAside(output, request.scope, "service end-upgrade --"+request.scope, notes)
	if err != nil {
		return err
	}
	return printUpgradeRelease(output, request.scope, releaseNotes)
}

// Only a real removal releases without an incoming product.
func retireRemovedProviderPredecessors(scope string) error {
	holder, err := installerIdentity()
	if err != nil {
		return err
	}
	return retireProviderInstallPredecessors(scope, holder, systemExclusionEnv())
}

func printUpgradeRelease(output io.Writer, scope string, notes []string) error {
	if len(notes) > 0 {
		return printPresenterStatus(output, strings.Join(notes, "\n"))
	}
	return printPresenterStatus(output, scope+" upgrade exclusion released")
}

func settleInstallerUpgrade(scope string, rollback bool) (notes, releaseNotes []string, err error) {
	holder, err := installerIdentity()
	if err != nil {
		return nil, nil, fmt.Errorf("cannot identify the installer settling the upgrade exclusion: %w", err)
	}
	return settleUpgradeAsideOperation(systemExclusionEnv(), scope, rollback, holder, true)
}
