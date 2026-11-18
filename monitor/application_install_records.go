package main

// applicationRequestRecords are the facts an uninstaller's removal is checked
// against (uninstallerProgram): the folder Setup installs an app into and the
// program Setup's install record gives it.
type applicationRequestRecords struct {
	// appFolder and setupProgram are Setup's facts for an app: the folder
	// the package installs name into and the program Setup's install record
	// gives it; nil reads setupAppFolder and Journal.RecordedProgram.
	appFolder    func(name string) string
	setupProgram func(name string) string
}

// installedRecords is installedApplicationRecords; TestMain keeps tests away
// from this account's records.
var installedRecords = installedApplicationRecords
