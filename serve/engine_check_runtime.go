package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/protected"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// engine check runs every case against a runtime of its own (architect
// ruling 48.1): an isolated runtime (ruling 1) it starts as its child with
// --supervised --isolated engine-check-<id> --state-dir <scratch>/runtime
// --engine-check, and whose operator it is, since that runtime's program is
// this command's own. Its rules, declarations and records live in that
// runtime's state folder alone; the person's runtime is never reached.
//
// The scratch folder <tmp>/engine-check/<id>, in OA's own temporary root
// for this account (storage STO-L9), holds the runtime's state
// and modelhostd's. The check holds the exclusive lock <id>.lock beside it
// for as long as it runs. On every exit it closes the runtime's control pipe,
// which stops the runtime and its providers, and removes the folder. A check
// that was killed leaves the folder with its lock free: the runtime stops
// when its control pipe closes (on Windows its job ends with the check), and
// the next check removes every folder whose lock and runtime claim are free.

// engineCheckFlags refuses, before any endpoint is derived, every option an
// engine check runtime does not take (architect ruling 48a.1). It requires
// --isolated and --state-dir, and takes no explicit listener, log file,
// gateway window, XPC namespace or extra operator: each of its endpoints
// derives from its isolated name, its log lies in its state folder, and its
// launcher is its one operator.
func engineCheckFlags(options runtimeFlags) error {
	if !options.engineCheck {
		return nil
	}
	if options.isolated == "" || options.stateDir == "" {
		return fmt.Errorf("runtime: --engine-check is accepted only by an isolated runtime (%s); the installed runtime refuses engine packages by path", isolatedRuntimeUsage)
	}
	var given []string
	for _, item := range endpointFlags(options) {
		if item.value != "" {
			given = append(given, item.flag)
		}
	}
	for _, item := range []struct {
		flag string
		set  bool
	}{
		{"--out", options.out != ""}, {"--gateway", options.gateway != ""}, {"--xpc", options.xpc},
		{"--operator-program", options.operatorProgram != ""}, {"--jobs-root", options.jobRoot != ""},
	} {
		if item.set {
			given = append(given, item.flag)
		}
	}
	if len(given) > 0 {
		return fmt.Errorf("runtime: --engine-check takes no %s; its listeners derive from --isolated and its log lies in --state-dir", strings.Join(given, ", "))
	}
	return nil
}

// engineCheckState admits --engine-check only for an isolated runtime whose
// state folder is a check's scratch folder's runtime folder,
// .../engine-check/<id>/runtime, and none of the folders the installed
// runtime's state may be in, whose isolated name is engine-check- and the
// first ten characters of <id>, and none of whose endpoints is one the
// installed runtime uses (architect ruling 48a.1): that runtime admits its
// launcher as a direct operator (ownProgramPeer), which no state or endpoint
// of the person's may get.
func engineCheckState(options runtimeFlags) error {
	if !options.engineCheck {
		return nil
	}
	if options.isolated == "" || options.stateDir == "" {
		return fmt.Errorf("runtime: --engine-check is accepted only by an isolated runtime (%s); the installed runtime refuses engine packages by path", isolatedRuntimeUsage)
	}
	state := options.stateDir
	scratch := filepath.Dir(state)
	if !filepath.IsAbs(state) || filepath.Clean(state) != state || filepath.Base(state) != "runtime" ||
		!engineCheckScratchID.MatchString(filepath.Base(scratch)) || filepath.Base(filepath.Dir(scratch)) != engineCheckScratchName {
		return fmt.Errorf("runtime: --engine-check needs the runtime folder of an engine check scratch folder, %s/<id>/runtime", engineCheckScratchName)
	}
	if want := engineCheckRuntimeName(filepath.Base(scratch)); options.isolated != want {
		return fmt.Errorf("runtime: --engine-check needs the isolated name %s for the scratch folder %s", want, scratch)
	}
	if err := engineCheckScratchPlace(scratch); err != nil {
		return err
	}
	installed, err := installedRuntimeStates()
	if err != nil {
		return fmt.Errorf("runtime: --engine-check needs the installed runtime's state directory to tell it apart: %w", err)
	}
	if err := distinctStates(options.stateDir, installed); err != nil {
		return err
	}
	return engineCheckEndpoints(options)
}

// engineCheckScratchPlace admits a scratch folder that lies in this
// account's engine check scratch root, in storage's temporary root
// (engineCheckScratchRoot), and that is, with its runtime folder, a folder
// of its own: a link or junction at either could lead to state of the
// person's. A folder not made yet is admitted; the runtime makes it.
func engineCheckScratchPlace(scratch string) error {
	root, err := engineCheckScratchRoot()
	if err != nil {
		return fmt.Errorf("runtime: --engine-check needs engine check's scratch root: %w", err)
	}
	same, err := sameFolder(filepath.Dir(scratch), root)
	if err != nil || !same {
		return fmt.Errorf("runtime: --engine-check needs a scratch folder in %s, not %s (%v)", root, filepath.Dir(scratch), err)
	}
	for _, dir := range []string{scratch, filepath.Join(scratch, "runtime")} {
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("runtime: --engine-check cannot read %s: %w", dir, err)
		}
		if !info.IsDir() || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return fmt.Errorf("runtime: --engine-check needs %s to be a folder of its own, not a link or junction", dir)
		}
	}
	return nil
}

// engineCheckRuntimeName is the isolated name of the runtime a check with
// the scratch folder id starts.
func engineCheckRuntimeName(id string) string {
	return "engine-check-" + id[:10]
}

// engineCheckEndpoints refuses an engine check runtime any of whose
// endpoints is one the installed runtime serves: each listener the installed
// runtime composes, on Unix sockets and named pipes and, on macOS, on its
// XPC names, its retired aliases and the protected-operations endpoint.
// A name that cannot be derived refuses the runtime.
func engineCheckEndpoints(options runtimeFlags) error {
	own, err := runtimeAppEndpoints(options)
	if err != nil {
		return fmt.Errorf("runtime: --engine-check: its endpoints: %w", err)
	}
	installed := runtimeFlags{endpointFor: options.endpointFor, installedEndpointFor: options.installedEndpointFor}
	names, err := runtimeAppEndpoints(installed)
	if err != nil {
		return fmt.Errorf("runtime: --engine-check needs the installed runtime's endpoints to tell them apart: %w", err)
	}
	if runtime.GOOS == "darwin" {
		installed.xpc = true
		xpc, err := runtimeAppEndpoints(installed)
		if err != nil {
			return fmt.Errorf("runtime: --engine-check needs the installed runtime's XPC names to tell them apart: %w", err)
		}
		names = append(names, xpc...)
	}
	for _, alias := range retiredRuntimeAliases() {
		names = append(names, alias.endpoint)
	}
	guarded, err := options.bootstrapEndpoint(protected.EndpointService)
	if err != nil {
		return fmt.Errorf("runtime: --engine-check needs the installed runtime's endpoints to tell them apart: %w", err)
	}
	names = append(names, guarded)
	for _, endpoint := range own {
		for _, name := range names {
			if identity.SamePathName(endpoint, name) {
				return fmt.Errorf("runtime: --engine-check refuses %s, an endpoint the installed runtime uses", endpoint)
			}
		}
	}
	return nil
}

// engineCheckRuntimeWait bounds the start of the check's own runtime and its
// stop once the control pipe is closed.
const engineCheckRuntimeWait = 2 * time.Minute

// engineCheckScratchName is the folder in OA's temporary root that holds
// each check's scratch folder.
const engineCheckScratchName = "engine-check"

// engineCheckScratchRoot makes, owner-only, and returns the folder each
// check's scratch folder lives in: engine-check in OA's temporary root for
// this account, which storage keeps apart from every other account's
// (STO-L9).
func engineCheckScratchRoot() (string, error) {
	platform := layout.Current()
	roots, err := layout.Resolve(platform)
	if err != nil {
		return "", err
	}
	tmp, err := layout.EnsureTmp(roots, platform)
	if err != nil {
		return "", err
	}
	root := filepath.Join(tmp, engineCheckScratchName)
	return root, layout.Ensure(tmp, root)
}

// engineCheckScratchID is the name of one check's scratch folder.
var engineCheckScratchID = regexp.MustCompile(`^[0-9a-f]{20}$`)

// checkRuntimeProcess is the check's own runtime, started as its child.
type checkRuntimeProcess interface {
	pid() int
	// wait returns once the process exited.
	wait() error
	// kill ends the process and every process it started.
	kill() error
}

// checkRuntime is the isolated runtime one check started.
type checkRuntime struct {
	name, endpoint, state, log string
	process                    checkRuntimeProcess
	control                    *os.File
	exited                     chan struct{}
}

// newEngineCheckScratch makes this check's scratch folder and holds its
// lock, after removing the folders of checks that ended without removing
// their own. The release removes nothing; removeEngineCheckScratch does.
func newEngineCheckScratch(ctx context.Context, report func(error)) (string, func(), error) {
	root, err := engineCheckScratchRoot()
	if err != nil {
		return "", nil, err
	}
	sweepEngineCheckScratch(ctx, root, report)
	var id [10]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", nil, err
	}
	dir := filepath.Join(root, hex.EncodeToString(id[:]))
	release, err := claimExclusive(ctx, dir, time.Second)
	if err != nil {
		return "", nil, fmt.Errorf("the scratch folder's lock: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		release()
		return "", nil, err
	}
	return dir, func() {
		release()
		//unchecked: a lock file left behind is removed by the next check's sweep
		_ = os.Remove(dir + ".lock")
	}, nil
}

// sweepEngineCheckScratch removes each scratch folder under root that no
// check holds and no runtime serves: a killed check's. A folder whose lock
// is held belongs to a running check, and one whose runtime still holds its
// instance claim (RUN-R11) is left for a later sweep.
func sweepEngineCheckScratch(ctx context.Context, root string, report func(error)) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".lock")
		if seen[id] || !engineCheckScratchID.MatchString(id) {
			continue
		}
		seen[id] = true
		dir := filepath.Join(root, id)
		release, err := claimExclusive(ctx, dir, 50*time.Millisecond)
		if err != nil {
			continue
		}
		if runtimeServes(ctx, filepath.Join(dir, "runtime")) {
			release()
			continue
		}
		err = removeEngineCheckScratch(dir, 0)
		release()
		if err != nil {
			report(fmt.Errorf("a stopped check's scratch folder %s: %w", dir, err))
			continue
		}
		//unchecked: a lock file left behind is removed by the next sweep
		_ = os.Remove(dir + ".lock")
	}
}

// runtimeServes reports whether a runtime may hold the instance claim of the
// state folder state (RUN-R11): a claim this process cannot take, held or
// unreadable, counts as held.
func runtimeServes(ctx context.Context, state string) bool {
	if _, err := os.Lstat(state); errors.Is(err, os.ErrNotExist) {
		return false
	}
	release, err := claimExclusive(ctx, filepath.Join(state, runtimeClaimName), 50*time.Millisecond)
	if err != nil {
		return true
	}
	release()
	return false
}

// removeEngineCheckScratch gives back the read-only engine trees modelhostd
// installed under dir and removes dir, retrying for up to wait while a
// process that is ending still holds a file.
func removeEngineCheckScratch(dir string, wait time.Duration) error {
	var err error
	for deadline := time.Now().Add(wait); ; time.Sleep(500 * time.Millisecond) {
		err = errors.Join(programfiles.UnlockWithin(dir), os.RemoveAll(dir))
		if err == nil || !time.Now().Before(deadline) {
			return err
		}
	}
}

// startEngineCheckRuntime starts the check's own isolated runtime in scratch
// and waits for its readiness line (READY 1). The runtime's output is kept in
// scratch's runtime.log.
func startEngineCheckRuntime(ctx context.Context, self, scratch string) (*checkRuntime, error) {
	id := filepath.Base(scratch)
	rt := &checkRuntime{name: engineCheckRuntimeName(id), state: filepath.Join(scratch, "runtime"), log: filepath.Join(scratch, "runtime.log"),
		exited: make(chan struct{})}
	if err := layout.Ensure(rt.state, rt.state); err != nil {
		return nil, err
	}
	// The runtime opens no credential store at all (store none, ruling
	// 48a.1), so nothing reaches the account's keyring or Credential Manager.
	args := []string{"--supervised", "--isolated", rt.name, "--state-dir", rt.state, "--engine-check"}
	options, err := parseRuntime(args, io.Discard)
	if err != nil {
		return nil, err
	}
	rt.endpoint = options.endpoint
	log, err := os.OpenFile(rt.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	process, control, output, err := startCheckRuntimeProcess(ctx, self, append([]string{"serve", "runtime"}, args...), log)
	if err != nil {
		return nil, err
	}
	rt.process, rt.control = process, control
	go func() {
		//unchecked: the exit is observed through exited; its status is in runtime.log
		_ = process.wait()
		close(rt.exited)
	}()
	ready := make(chan bool, 1)
	go func() {
		defer output.Close()
		lines := bufio.NewScanner(output)
		for lines.Scan() {
			if strings.TrimSpace(lines.Text()) == "READY 1" {
				ready <- true
				//unchecked: the runtime writes nothing more on standard output
				_, _ = io.Copy(io.Discard, output)
				return
			}
		}
		ready <- false
	}()
	bound, cancel := context.WithTimeout(ctx, engineCheckRuntimeWait)
	defer cancel()
	select {
	case ok := <-ready:
		if ok {
			return rt, nil
		}
		err = errors.New("it ended before it was ready")
	case <-bound.Done():
		err = fmt.Errorf("it was not ready within %s", engineCheckRuntimeWait)
	}
	rt.stop()
	return nil, fmt.Errorf("the isolated runtime %s: %w%s", rt.name, err, logTail(rt.log))
}

// stop closes the runtime's control pipe, which ends it and its providers,
// and ends its process tree when it has not exited in time.
func (rt *checkRuntime) stop() error {
	//unchecked: closing the control pipe is the request; its error has no other meaning
	_ = rt.control.Close()
	select {
	case <-rt.exited:
		return nil
	case <-time.After(engineCheckRuntimeWait):
	}
	err := rt.process.kill()
	select {
	case <-rt.exited:
		return nil
	case <-time.After(30 * time.Second):
		return fmt.Errorf("the isolated runtime %s (pid %d) did not stop: %v", rt.name, rt.process.pid(), err)
	}
}

// logTail is the last lines of the runtime's log, for a reason.
func logTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	return "; its output ends:\n  " + strings.Join(lines, "\n  ")
}

// instance reads the process serving the runtime's endpoint and returns it
// when it is the process this check started.
func (rt *checkRuntime) instance() (identity.Process, error) {
	conn, err := listen.Dial(rt.endpoint)
	if err != nil {
		return identity.Process{}, err
	}
	defer conn.Close()
	b, err := identity.BindServerConn(conn, &identity.Options{SkipCodeSignature: true})
	if err != nil {
		return identity.Process{}, err
	}
	defer b.Close()
	peer, err := b.Peer()
	if err != nil {
		return identity.Process{}, err
	}
	process, err := peer.Process.AtLeast(identity.ProofKernel)
	if err != nil {
		return identity.Process{}, err
	}
	if process.PID != rt.process.pid() {
		return identity.Process{}, fmt.Errorf("pid %d serves %s; the check started pid %d", process.PID, rt.endpoint, rt.process.pid())
	}
	return process, nil
}
