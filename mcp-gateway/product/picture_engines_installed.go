package product

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
	if provider != "" && !slices.Contains(pictureEngines, provider) || provider == ModelHostMedia {
		return false
	}
	// The model host's picture server ships inside modelhostd, which every
	// core installation carries; its program says nothing about pictures.
	var programs []string
	for _, component := range providerComponents {
		if slices.ContainsFunc(component.Names, func(name string) bool {
			return (provider == "" || name == provider) && name != ModelHostMedia && slices.Contains(pictureEngines, name)
		}) {
			programs = append(programs, component.Program+".exe")
		}
	}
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
	}
	return len(folders) != 0 && len(programs) != 0
}
