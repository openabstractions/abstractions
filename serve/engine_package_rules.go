package main

import (
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// enginePackageByPathReason is the typed reason a runtime refuses an engine
// package served by path with: a Declare reads forbidden with it, and a
// declaration that reached the state folder another way reads refused with it
// and is never launched (architect ruling 48.4). Only the isolated runtime
// openabstractions engine check starts, with --engine-check, serves one,
// until the kit box and the "Developer engines" switch land (46.4, 46.5).
const enginePackageByPathReason = "engine-package:by-path"

// servePackageCommand is the model host's command that serves one engine
// package from a folder (modelhost MODELHOST-P1).
const servePackageCommand = "serve-package"

// servesPackageByPath reports a native provider declaration whose program is
// started to serve an engine package from a folder: its first argument is
// serve-package, whatever the program file is called, since a renamed copy of
// the model host still runs the folder's program.
func (d providerDeclaration) servesPackageByPath() bool {
	return !d.remote() && !d.host() && len(d.Arguments) > 0 && d.Arguments[0] == servePackageCommand
}

// enginePackageManifest is the file that makes a folder an engine package's
// (provider kit KIT-PK1).
const enginePackageManifest = "oa-engine.json"

// byPathPackage reports whether d is an engine package's declaration
// (architect rulings 48.4 and 48a.2): a serve-package declaration, or one
// whose program lies in a folder holding an oa-engine.json, however it
// launches. When the program is a shared interpreter on identity's reviewed
// list (identity.ScriptHostProgram), each absolute path among its arguments
// that lies in such a folder makes it the package's too, on a best-effort
// basis: an interpreter can reach a package's program in ways no argument
// shows. A remote runtime and a host have no program and are none. No
// package is admitted before stage E2 (Catalog admission, the kit box and
// the "Developer engines" switch), so every such declaration is refused on a
// runtime other than engine check's. A program whose folders cannot be read
// without opening a share or a device, or that this account may not read,
// counts as a package's, and the error says why: the refusal is a security
// boundary.
func (d providerDeclaration) byPathPackage() (bool, error) {
	if d.remote() || d.host() {
		return false, nil
	}
	if d.servesPackageByPath() {
		return true, nil
	}
	if in, err := inEnginePackage(d.Program); in || err != nil {
		return true, err
	}
	if !identity.ScriptHostProgram(d.Program, identity.Code{}) {
		return false, nil
	}
	for _, a := range d.Arguments {
		if _, value, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "-") {
			a = value
		}
		if in, err := inEnginePackage(a); in && err == nil {
			return true, nil
		}
	}
	return false, nil
}

// inEnginePackage reports whether path, or one of its parents, holds an
// oa-engine.json, read on the path as written and on the path the file
// system resolves it to (resolvePath: junctions, symbolic links and 8.3
// names followed), so a link that leads into a package folder is that
// package's. A relative path is none. A path on a share, a mapped drive or a
// device (identity.LocalPath), as written or resolved, is never opened here
// and reads as a package's with an error, since its folders cannot be read
// without opening it; so does a folder this account may not read.
func inEnginePackage(path string) (bool, error) {
	if path == "" || !filepath.IsAbs(path) {
		return false, nil
	}
	path = filepath.Clean(path)
	if err := localPath(path); err != nil {
		return true, fmt.Errorf("%s is not on a local drive: %w", path, err)
	}
	if in, err := enginePackageAbove(path); in || err != nil {
		return true, err
	}
	real, err := resolvePath(path)
	if errors.Is(err, fs.ErrPermission) {
		return true, fmt.Errorf("resolving %s: %w", path, err)
	}
	if err != nil {
		// A name the file system cannot resolve names no file it launches.
		return false, nil
	}
	real = filepath.Clean(real)
	if real == path {
		return false, nil
	}
	if err := localPath(real); err != nil {
		return true, fmt.Errorf("%s resolves to %s, which is not on a local drive: %w", path, real, err)
	}
	return enginePackageAbove(real)
}

// enginePackageAbove reports whether path or one of its parents, up to the
// volume's root, holds an oa-engine.json; the first that does is the
// package's root. The file's presence decides, whatever it holds. A folder
// this account may not read counts as a package's, with the error; any other
// error, such as a name the file system refuses, reads as no manifest there.
func enginePackageAbove(path string) (bool, error) {
	for dir := path; ; {
		_, err := os.Lstat(filepath.Join(dir, enginePackageManifest))
		if err == nil {
			return true, nil
		}
		if errors.Is(err, fs.ErrPermission) {
			return true, fmt.Errorf("reading %s: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false, nil
		}
		dir = parent
	}
}

// packageFolder is the folder a serve-package declaration names with
// --package, read as modelhostd's flag parser reads it: every serve-package
// flag takes a value, inline after "=" or as the next argument, and parsing
// stops at "--" or the first argument that is no flag. It is "" when the
// arguments name no folder, name --package more than once (the parser keeps
// the last), or hold anything the parser refuses, so the folder admitted
// here is the folder the model host serves. A declaration with no --package
// names its program's folder, which a package root's own provider serves.
func (d providerDeclaration) packageFolder() string {
	if !d.servesPackageByPath() {
		return ""
	}
	args := d.Arguments[1:]
	folder, seen := "", 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 != len(args) {
				return ""
			}
			break
		}
		if len(a) < 2 || a[0] != '-' {
			// modelhostd serve-package takes no positional argument.
			return ""
		}
		name := strings.TrimPrefix(a[1:], "-")
		if name == "" || name[0] == '-' || name[0] == '=' {
			return ""
		}
		name, value, inline := strings.Cut(name, "=")
		if !inline {
			if i+1 >= len(args) {
				return ""
			}
			i++
			value = args[i]
		}
		if name == "package" {
			folder, seen = value, seen+1
		}
	}
	if seen == 0 && d.Program != "" {
		return filepath.Dir(filepath.Clean(d.Program))
	}
	if seen != 1 {
		return ""
	}
	return folder
}

// enginePackageResource is the resource a package's launch leases, by the
// device its manifest declares (RES-L9): memory for a cpu engine, npu:0 for
// an npu engine and card:0 for a gpu engine. It matches modelhostd's choice
// for serve-package.
func enginePackageResource(m *engine.EngineManifest) string {
	if m == nil || m.Resources == nil {
		return modelhost.DefaultResource
	}
	switch m.Resources.Device {
	case engine.ProcessorCPU:
		return resourceMemory
	case engine.ProcessorNpu:
		return resourceNPU0
	}
	return modelhost.DefaultResource
}

// resourceNPU0 is the first NPU, in card:<n>'s form (ruling 47.23).
const resourceNPU0 = "npu:0"

// enginePackageHolds are the resources beyond a declared card:<n> that a
// serve-package declaration's own program holds, on the terms card:<n> has
// (facade CONTRACT.md FAC-R3, architect ruling 48.1): the package's manifest
// declares device cpu, and its program holds memory, which a launch leases at
// the manifest's estimate; it declares npu, and its program holds npu:0. A
// gpu package names its card in the declaration. A package by path holds
// only on a runtime that serves packages by path. A manifest that cannot be
// read gives none and says why.
func (p *runtimeProviders) enginePackageHolds(d providerDeclaration) []string {
	if held, own := p.ownPackageHolds(d); own {
		return held
	}
	if !d.servesPackageByPath() || d.Program == "" {
		return nil
	}
	dir := d.packageFolder()
	if dir == "" {
		return nil
	}
	if !p.packagesByPath {
		return nil
	}
	m, err := modelhost.ReadEnginePackage(dir)
	if err != nil {
		if p.report != nil {
			p.report(fmt.Errorf("provider %s: its engine package holds nothing: %w", d.Name, err))
		}
		return nil
	}
	resource := enginePackageResource(m)
	if resource == modelhost.DefaultResource {
		return nil
	}
	return []string{resource}
}

// ownPackageHolds is the resource an installed package root's own program
// holds, by the device its root's oa-engine.json declares, as the installed
// model host holds for a package it serves. own is false unless d's program
// lies directly in an installed package root, that root's declaration.json
// names it and d, and its image has standing (packageStanding); a line
// holds only when it carries the words the root's declaration gives
// (ownRootLine).
func (p *runtimeProviders) ownPackageHolds(d providerDeclaration) (held []string, own bool) {
	if d.Program == "" || d.remote() || d.host() || !p.packageStanding(d.Program, d.Name) {
		return nil, false
	}
	pkg, ok := p.installedPackageOf(d.Program)
	if !ok || !identity.SamePathName(filepath.Clean(pkg.PackageRoot), filepath.Dir(filepath.Clean(d.Program))) {
		return nil, false
	}
	if !p.ownRootLine(d) {
		return nil, true
	}
	m, err := modelhost.ReadEnginePackage(pkg.PackageRoot)
	if err != nil {
		if p.report != nil {
			p.report(fmt.Errorf("provider %s: its engine package holds nothing: %w", d.Name, err))
		}
		return nil, true
	}
	if resource := enginePackageResource(m); resource != modelhost.DefaultResource {
		return []string{resource}, true
	}
	return nil, true
}

// ownRootLine reports a declaration whose line is its installed package
// root's own: its program lies directly in that root, the root's
// declaration.json names it for d's provider, the arguments name no
// --package in any spelling, and the program has standing
// (installedPackageProvider, image check included). A serve-package line
// carries exactly the root's words. Any other line carries the root's words
// beside the serve flags hosting writes (sameServeWords).
func (p *runtimeProviders) ownRootLine(d providerDeclaration) bool {
	for _, a := range d.Arguments {
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && name == "package" {
			return false
		}
	}
	if !p.installedPackageProvider(d) {
		return false
	}
	for _, f := range p.installedDeclarations(nil) {
		if f.PackageRoot == "" || f.Declaration.Name != d.Name || !product.SameProgram(f.Declaration.Program, d.Program) ||
			!identity.SamePathName(filepath.Clean(f.PackageRoot), filepath.Dir(filepath.Clean(d.Program))) {
			continue
		}
		if slices.Equal(f.Declaration.Arguments, d.Arguments) || !d.servesPackageByPath() && sameServeWords(f.Declaration.Arguments, d.Arguments, d.Endpoint) {
			return true
		}
	}
	return false
}

// hostingWrites are the serve flags the runtime and the person's hosting
// write on a package's own line: the runtime program, the key wrap, idle,
// embeddings, the engine's own words such as its context size, settings and
// the hosted models. Every other flag names a program, a source folder, an
// endpoint, a state folder or a device, and equals the declaration's.
var hostingWrites = map[string]bool{
	argRuntimeProgram: true, argKeyWrap: true, argIdle: true, argEmbed: true, argEngineArg: true,
	argConfig: true, argModel: true, argModelContent: true,
}

// sameServeWords reports a line that starts with the declaration's word and
// gives its words, beside the flags hostingWrites names. --endpoint equals
// the declaration's value, or d's endpoint where the declaration gives
// {endpoint}.
func sameServeWords(declared, line []string, endpoint string) bool {
	if len(declared) == 0 || len(line) == 0 || declared[0] != line[0] {
		return false
	}
	fixed := func(args []string) ([]string, []string) {
		var flags []string
		rest := walkServeLine(args, serveFlags, argEmbed, func(name, value string, _ bool) {
			if hostingWrites[name] {
				return
			}
			if name == argEndpoint && value == providerEndpointToken {
				value = endpoint
			}
			flags = append(flags, name+"="+value)
		})
		slices.Sort(flags)
		return flags, rest
	}
	declaredFlags, declaredRest := fixed(declared)
	lineFlags, lineRest := fixed(line)
	return slices.Equal(declaredFlags, lineFlags) && slices.Equal(declaredRest, lineRest)
}

// declaredEnginePackages is each declared program that serves an engine
// package with the resources its package holds (enginePackageHolds).
func (p *runtimeProviders) declaredEnginePackages() map[string][]string {
	out := map[string][]string{}
	for _, s := range p.sorted() {
		d := s.file.Declaration
		if held := p.enginePackageHolds(d); len(held) > 0 {
			out[d.Program] = append(slices.Clone(out[d.Program]), held...)
		}
	}
	return out
}

// writeEnginePackageHoldRules writes abstraction.resource/hold on the
// resource each engine package's manifest declares, for the program that
// serves it, with why "provider add" (FAC-R3). A declaration's resources name
// no memory or npu kind, so the package's manifest names them.
func writeEnginePackageHoldRules(operator *inferenceOperator, providers *runtimeProviders) func() {
	return writeRules(operator, providers.declaredEnginePackages, operator.permitMemoryRules)
}
