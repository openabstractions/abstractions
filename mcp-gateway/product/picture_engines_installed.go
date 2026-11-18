package product

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// PictureEngineMissing reports proved absence in the tools folders of core
// installations recorded by Windows Installer for this account and machine.
// An empty provider asks whether every built-in picture engine is absent.
// With no readable core installation, the result is unknown and returns false.
// The probe reads no settings and gives the program no authority.
func PictureEngineMissing(provider string) bool {
	folders, err := RegisteredToolFolders()
	return err == nil && pictureEngineMissing(folders, provider)
}

func pictureEngineMissing(folders []string, provider string) bool {
	if provider != "" && !isPictureEngine(provider) || provider == ModelHostMedia {
		return false
	}
	// The model host's picture server ships inside modelhostd, which every
	// core installation carries; its program says nothing about pictures.
	asked := func(name string) bool {
		return (provider == "" || name == provider) && isPictureEngine(name)
	}
	var programs []string
	for _, component := range providerComponents {
		if slices.ContainsFunc(component.Names, asked) {
			programs = append(programs, component.Program+".exe")
		}
	}
	// A picture name no core component ships is an engine package's: an
	// installed package root under engines declares it.
	packaged := slices.ContainsFunc(pictureEngineNames(), func(name string) bool {
		return asked(name) && !slices.ContainsFunc(providerComponents, func(c ProviderComponent) bool { return slices.Contains(c.Names, name) })
	})
	for _, folder := range folders {
		if !filepath.IsAbs(folder) {
			return false
		}
		core, err := os.Lstat(filepath.Join(folder, "openabstractions.exe"))
		if err != nil || !core.Mode().IsRegular() {
			return false
		}
		for _, program := range programs {
			if _, err := os.Lstat(filepath.Join(folder, program)); !errors.Is(err, fs.ErrNotExist) {
				return false
			}
		}
		if packaged && !packageRootsAbsent(filepath.Join(folder, "engines"), asked) {
			return false
		}
	}
	return len(folders) != 0 && (len(programs) != 0 || packaged)
}

// packageRootsAbsent reports proved absence of every package root under
// engines whose declaration.json declares a name asked accepts: the folder
// is missing, or each root's declaration is read and declares none of them.
// A folder or declaration that cannot be read proves nothing.
func packageRootsAbsent(engines string, asked func(string) bool) bool {
	entries, err := os.ReadDir(engines)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		f, err := os.Open(filepath.Join(engines, entry.Name(), "declaration.json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false
		}
		raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
		_ = f.Close()
		if err != nil {
			return false
		}
		declaration, err := registration.DecodeRegistrationSpec(raw)
		if err != nil {
			return false
		}
		for _, p := range declaration.Providers {
			if asked(p.Name) {
				return false
			}
		}
	}
	return true
}

// pictureEngineNames are the provider names isPictureEngine accepts.
func pictureEngineNames() []string {
	var names []string
	for name := range declaredEngines() {
		if isPictureEngine(name) {
			names = append(names, name)
		}
		if alias, ok := cutImage(name); ok && isPictureEngine(alias) {
			names = append(names, alias)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
