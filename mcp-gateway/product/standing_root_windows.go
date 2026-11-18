package product

// rootInstallFolders is unused on Windows, where InstallFolders reads the
// ProgramFiles known folder.
func rootInstallFolders() []string { return nil }
