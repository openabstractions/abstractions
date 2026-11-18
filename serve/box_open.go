package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

const boxOpenUsage = `Usage: openabstractions box open <app> --workspace DIR [--program EXE] [--read-execute DIR]... [--guest FILE] [options] [-- ARGS...]

Start an app whose kept declaration carries a box in that box, for the
workspace: a Windows AppContainer for this app and this folder,
box:<app>/<workspace>. The app may change files in the workspace with no
question, since you started it there. It reads nothing else of yours until
you or it ask for more. The box has no network; OA's services still need
their rights. The app's own launcher names its settings in the guest file.

  <app>                 the application's name, as its kept declaration has it
  --workspace DIR       existing absolute local folder; your home folder and
                        a drive root are refused
  --program EXE         the program the declaration names for the box; when
                        given it must be that program
  --read-execute DIR    one more folder the app runs from, such as its
                        plugin package; it may not hold the workspace
  --guest FILE          the app's own guest data, a JSON object:
                          folders  folders to make under the box's home
                          env      variables to set in the box, by name
                          seed     files to copy into the box's home, each
                                   {"to": "<home-relative path>",
                                    "from": "<absolute file>",
                                    "template": "json"}
                        Values may name the box's home and the runtime's own
                        values: {box.home}, {box.subject}, {box.launch},
                        {oa.launcher}, {oa.account}, {oa.runtime.endpoint},
                        {oa.runtime.program}, {oa.runtime.account} and
                        {oa.box_chats.endpoint}. The
                        runtime fills them; a template seed gets them as JSON
                        string text.
  --new-window          open this command in a desktop console
  --state-dir DIR       explicit runtime state; requires --endpoint and
                        --runtime-program
  --endpoint EP         the selected runtime's resolver endpoint
  --runtime-program P   verified executable of that same-account runtime
  ARGS                  passed to the program

The app asks you for one more folder with the Asks question
box.folder.change; after your Allow it uses the folder at once and keeps it
until you remove it with 'openabstractions box remove <app> <folder>
--workspace <workspace>'. When the app ends, every folder's access list is
restored.
`

// boxOpenOptions are one `box open` command's settings.
type boxOpenOptions struct {
	app, workspace, program, guest  string
	state, endpoint, runtimeProgram string
	readExecute                     repeated
	newWindow                       bool
	args                            []string
}

// boxOpenCommand is `openabstractions box open <app>`: any app whose kept
// declaration carries a box starts in it, with the guest data its own
// launcher names (ruling 2026-12-05 batch 2, item 7(b)).
func boxOpenCommand(args []string, output, diagnostics io.Writer) error {
	var programArgs []string
	for i, a := range args {
		if a == "--" {
			args, programArgs = args[:i], args[i+1:]
			break
		}
	}
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, boxOpenUsage)
		return err
	}
	if len(args) == 0 || args[0] == "" || args[0][0] == '-' {
		return oasetup.CommandMistake(diagnostics, "box open needs an application name", "openabstractions box open --help")
	}
	options := boxOpenOptions{app: args[0], args: programArgs}
	flags := flag.NewFlagSet("box open", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.StringVar(&options.workspace, "workspace", "", "absolute local workspace folder")
	flags.StringVar(&options.program, "program", "", "the declared box program")
	flags.Var(&options.readExecute, "read-execute", "folder the app runs from")
	flags.StringVar(&options.guest, "guest", "", "the app's guest data")
	flags.BoolVar(&options.newWindow, "new-window", false, "desktop console")
	flags.StringVar(&options.state, "state-dir", "", "selected runtime state")
	flags.StringVar(&options.endpoint, "endpoint", "", "runtime resolver")
	flags.StringVar(&options.runtimeProgram, "runtime-program", "", "runtime executable for native proof")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return oasetup.CommandMistake(diagnostics, "box open takes one application; pass program arguments after --", "openabstractions box open --help")
	}
	if !identity.ValidBoxApp(options.app) {
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("%q is not an application name: lower-case letters, digits and hyphens", options.app), "openabstractions box open --help")
	}
	if !filepath.IsAbs(options.workspace) || identity.LocalPath(options.workspace) != nil {
		return errors.New("box open: --workspace requires an existing absolute local folder")
	}
	if options.program != "" && !filepath.IsAbs(options.program) {
		return errors.New("box open: --program requires an absolute path")
	}
	for _, dir := range options.readExecute {
		if !filepath.IsAbs(dir) || identity.LocalPath(dir) != nil {
			return fmt.Errorf("box open: --read-execute %s requires an existing absolute local folder", dir)
		}
	}
	if options.state != "" && (!filepath.IsAbs(options.state) || options.endpoint == "" || options.runtimeProgram == "") {
		return errors.New("box open: explicit state requires --endpoint and --runtime-program")
	}
	if (options.endpoint == "") != (options.runtimeProgram == "") {
		return errors.New("box open: explicit endpoint and runtime program must be supplied together")
	}
	var guest boxGuest
	var launchFiles, seeds []string
	if options.guest != "" {
		launchFiles = []string{options.guest}
		if !filepath.IsAbs(options.guest) {
			return errors.New("box open: --guest requires an absolute file")
		}
		var err error
		if guest, err = readBoxGuest(context.Background(), options.guest); err != nil {
			return fmt.Errorf("box open: %w", err)
		}
		for _, seed := range guest.Seed {
			seeds = append(seeds, seed.From)
		}
	}
	relaunch := []string{"box", "open", options.app, "--workspace", options.workspace}
	for _, pair := range [][2]string{{"--program", options.program}, {"--guest", options.guest}, {"--state-dir", options.state},
		{"--endpoint", options.endpoint}, {"--runtime-program", options.runtimeProgram}} {
		if pair[1] != "" {
			relaunch = append(relaunch, pair[0], pair[1])
		}
	}
	for _, dir := range options.readExecute {
		relaunch = append(relaunch, "--read-execute", dir)
	}
	if len(programArgs) > 0 {
		relaunch = append(append(relaunch, "--"), programArgs...)
	}
	return startBoxLaunch(boxLaunch{app: options.app, workspace: options.workspace, program: options.program,
		args: programArgs, readExecute: options.readExecute, state: options.state, endpoint: options.endpoint,
		runtimeProgram: options.runtimeProgram, newWindow: options.newWindow, relaunch: relaunch,
		guest: guest.apply, launchFiles: launchFiles, seeds: seeds}, output, diagnostics)
}

// boxValues are the runtime's own values for one box launch. The app's
// guest data names where they go; nothing the app gives sets them.
type boxValues struct {
	// Home is the box's home folder, Subject its rights subject and Launch
	// this launch's random identity.
	Home, Subject, Launch string
	// Launcher is OA's own program that started the box, and Account the
	// person's account it runs as.
	Launcher, Account string
	// RuntimeEndpoint, RuntimeProgram and RuntimeAccount are the selected
	// runtime the box's app reaches.
	RuntimeEndpoint, RuntimeProgram, RuntimeAccount string
	// BoxChats is the runtime's box chats listener
	// (abstraction.facade/box-chats@1).
	BoxChats string
}

// replacer fills the guest data's value names, with escape applied to each
// value.
func (v boxValues) replacer(escape func(string) string) *strings.Replacer {
	pairs := []string{"{box.home}", v.Home, "{box.subject}", v.Subject, "{box.launch}", v.Launch,
		"{oa.launcher}", v.Launcher, "{oa.account}", v.Account, "{oa.runtime.endpoint}", v.RuntimeEndpoint,
		"{oa.runtime.program}", v.RuntimeProgram, "{oa.runtime.account}", v.RuntimeAccount,
		"{oa.box_chats.endpoint}", v.BoxChats}
	for i := 1; i < len(pairs); i += 2 {
		pairs[i] = escape(pairs[i])
	}
	return strings.NewReplacer(pairs...)
}

// jsonStringText is value as the text between a JSON string's quotes.
func jsonStringText(value string) string {
	raw, _ := json.Marshal(value)
	return string(raw[1 : len(raw)-1])
}

// boxGuest is an app's own guest data, which its launcher names with
// --guest: the folders it uses under the box's home, its environment
// variables and the files it copies in. The runtime's values arrive through
// the value names alone (boxValues).
type boxGuest struct {
	Folders []string          `json:"folders,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Seed    []boxSeed         `json:"seed,omitempty"`
}

// boxSeed is one file copied into the box's home.
type boxSeed struct {
	To       string `json:"to"`
	From     string `json:"from"`
	Template string `json:"template,omitempty"`
}

// Bounds of the guest data.
const (
	boxGuestLimit     = 64 << 10
	boxGuestFolders   = 32
	boxGuestVariables = 64
	boxGuestSeeds     = 64
	boxGuestSeedLimit = 1 << 20
	boxGuestValue     = 4096
)

var boxGuestName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// readBoxGuest reads and checks the guest data file.
func readBoxGuest(ctx context.Context, path string) (boxGuest, error) {
	raw, err := readBoxGuestFile(ctx, path, boxGuestLimit)
	if err != nil {
		return boxGuest{}, fmt.Errorf("the guest data %s: %w", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var guest boxGuest
	if err := decoder.Decode(&guest); err != nil || decoder.More() {
		return boxGuest{}, fmt.Errorf("the guest data %s is not one guest object: %v", path, err)
	}
	if err := guest.check(); err != nil {
		return boxGuest{}, fmt.Errorf("the guest data %s: %w", path, err)
	}
	return guest, nil
}

// check refuses guest data the runtime would not apply: a folder or seed
// outside the box's home, a variable the box itself sets, an unbounded value.
func (g boxGuest) check() error {
	if len(g.Folders) > boxGuestFolders || len(g.Env) > boxGuestVariables || len(g.Seed) > boxGuestSeeds {
		return errors.New("too many folders, variables or seeds")
	}
	for _, folder := range g.Folders {
		if !boxHomeRelative(folder) {
			return fmt.Errorf("folder %q is not a path inside the box's home", folder)
		}
	}
	owned := map[string]bool{}
	for _, kv := range boxOwnEnvironment() {
		name, _, _ := strings.Cut(kv, "=")
		owned[strings.ToUpper(name)] = true
	}
	for name, value := range g.Env {
		if !boxGuestName.MatchString(name) {
			return fmt.Errorf("variable %q is not a variable name", name)
		}
		if owned[strings.ToUpper(name)] {
			return fmt.Errorf("variable %s is the box's own", name)
		}
		if len(value) > boxGuestValue || strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("variable %s has an unbounded or multi-line value", name)
		}
	}
	for _, seed := range g.Seed {
		if !boxHomeRelative(seed.To) {
			return fmt.Errorf("seed %q is not a path inside the box's home", seed.To)
		}
		if !filepath.IsAbs(seed.From) || identity.LocalPath(seed.From) != nil {
			return fmt.Errorf("seed %s: %q is not an absolute local file", seed.To, seed.From)
		}
		if seed.Template != "" && seed.Template != "json" {
			return fmt.Errorf("seed %s: template %q is not json", seed.To, seed.Template)
		}
	}
	return nil
}

// boxOwnEnvironment is the environment the box sets from the launcher's
// own: the guest data sets none of these.
func boxOwnEnvironment() []string {
	return box.Environment(os.Environ(), filepath.Join(os.TempDir(), "box-home"))
}

// boxHomeRelative reports whether path names a place inside a box's home.
func boxHomeRelative(path string) bool {
	return path != "" && len(path) <= 1024 && filepath.IsLocal(filepath.FromSlash(path)) && !strings.ContainsAny(path, "\x00:")
}

// apply makes the guest's folders, copies its seeds into home and returns
// the box's environment over base, with the runtime's values filled in.
func (g boxGuest) apply(ctx context.Context, base []string, values boxValues) ([]string, error) {
	plain, quoted := values.replacer(func(s string) string { return s }), values.replacer(jsonStringText)
	for _, folder := range g.Folders {
		if err := os.MkdirAll(filepath.Join(values.Home, filepath.FromSlash(folder)), 0o700); err != nil {
			return nil, err
		}
	}
	for _, seed := range g.Seed {
		raw, err := readBoxGuestFile(ctx, seed.From, boxGuestSeedLimit)
		if err != nil {
			return nil, fmt.Errorf("seed %s: %w", seed.To, err)
		}
		if seed.Template == "json" {
			raw = []byte(quoted.Replace(string(raw)))
		}
		to := filepath.Join(values.Home, filepath.FromSlash(seed.To))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return nil, err
		}
		if err := cas.ChangeLimitContext(ctx, to, 2*boxGuestSeedLimit, func([]byte) ([]byte, error) { return raw, nil }); err != nil {
			return nil, fmt.Errorf("seed %s: %w", seed.To, err)
		}
	}
	env := box.Environment(base, values.Home)
	for name, value := range g.Env {
		env = append(env, name+"="+plain.Replace(value))
	}
	return env, nil
}

// readBoxGuestFile reads one regular file of at most limit bytes, refusing
// links.
func readBoxGuestFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return nil, err
	}
	defer held.Close()
	info, err := held.File().Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(held.File(), limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return raw, nil
}

// rejectBoxAuthorityOverlap refuses a folder that is, holds or lies in a
// folder the box runs from or the app's installation, by file identity.
func rejectBoxAuthorityOverlap(title, folder string, authority []string) error {
	for _, path := range authority {
		same, err := identity.SameFile(path, folder)
		if err != nil {
			return err
		}
		inside, err := identity.Within(path, folder)
		if err != nil {
			return err
		}
		stat, err := os.Stat(path)
		if err != nil {
			return err
		}
		if stat.IsDir() {
			below, err := identity.Within(folder, path)
			if err != nil {
				return err
			}
			inside = inside || below
		}
		if same || inside {
			return fmt.Errorf("%s cannot edit this folder: it overlaps its verified installation or a folder it runs from; choose a separate project folder", title)
		}
	}
	return nil
}

// boxSearchPath is env with first placed ahead of the account's PATH: the
// program's install folder resolves its helpers before any folder the
// account put on its search path, and the account's tools stay reachable
// after it.
func boxSearchPath(env []string, first []string) []string {
	if len(first) == 0 {
		return env
	}
	out := make([]string, 0, len(env)+1)
	found := false
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.EqualFold(name, "PATH") {
			out = append(out, kv)
			continue
		}
		found = true
		dirs := slices.Clone(first)
		if value != "" {
			dirs = append(dirs, value)
		}
		out = append(out, name+"="+strings.Join(dirs, string(filepath.ListSeparator)))
	}
	if !found {
		out = append(out, "PATH="+strings.Join(first, string(filepath.ListSeparator)))
	}
	return out
}
